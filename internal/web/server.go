// Package web serves the configuration and monitoring interface.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/backup"
	"github.com/marvingerstner/synology-github-backup/internal/config"
	"github.com/marvingerstner/synology-github-backup/internal/logging"
	"github.com/marvingerstner/synology-github-backup/internal/scheduler"
)

//go:embed assets
var assetsFS embed.FS

// Server holds everything the HTTP handlers need.
type Server struct {
	cfg       *config.Store
	state     *backup.StateStore
	runner    *backup.Runner
	scheduler *scheduler.Scheduler
	log       *logging.Logger
	logPath   string

	sessions *sessions
	limiter  loginLimiter
	static   http.Handler
	// index is the SPA shell, held in memory so it can be served for "/" and
	// for any unknown path without going through the file server's
	// index.html-to-directory redirect.
	index    []byte
	indexMod time.Time
	assets   fs.FS
}

// New builds the HTTP handler tree.
func New(
	cfg *config.Store,
	state *backup.StateStore,
	runner *backup.Runner,
	sched *scheduler.Scheduler,
	log *logging.Logger,
	logPath string,
) (*Server, error) {
	sub, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		return nil, err
	}
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return nil, fmt.Errorf("read embedded index.html: %w", err)
	}
	return &Server{
		cfg:       cfg,
		state:     state,
		runner:    runner,
		scheduler: sched,
		log:       log,
		logPath:   logPath,
		sessions:  newSessions(),
		static:    http.FileServer(http.FS(sub)),
		index:     index,
		indexMod:  buildTime(),
		assets:    sub,
	}, nil
}

// Handler returns the configured router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Public: needed to decide between the setup, login and app screens.
	mux.HandleFunc("POST /api/session/login", s.handleLogin)
	mux.HandleFunc("POST /api/session/setup", s.handleSetup)
	mux.HandleFunc("GET /api/session", s.handleSession)

	// Authenticated.
	mux.Handle("POST /api/session/logout", s.auth(s.handleLogout))
	mux.Handle("GET /api/config", s.auth(s.handleGetConfig))
	mux.Handle("PUT /api/config", s.auth(s.handlePutConfig))
	mux.Handle("POST /api/config/password", s.auth(s.handleChangePassword))
	mux.Handle("POST /api/config/check-directory", s.auth(s.handleCheckDirectory))
	mux.Handle("POST /api/config/test-mail", s.auth(s.handleTestMail))
	mux.Handle("GET /api/repositories", s.auth(s.handleRepositories))
	mux.Handle("PUT /api/repositories/selected", s.auth(s.handleSelectRepositories))
	mux.Handle("GET /api/status", s.auth(s.handleStatus))
	mux.Handle("GET /api/history", s.auth(s.handleHistory))
	mux.Handle("POST /api/run", s.auth(s.handleRun))
	mux.Handle("POST /api/run/cancel", s.auth(s.handleCancel))
	mux.Handle("GET /api/log", s.auth(s.handleLog))
	mux.Handle("GET /api/log/download", s.auth(s.handleLogDownload))

	mux.HandleFunc("/", s.handleStatic)

	return securityHeaders(mux)
}

// handleStatic serves the single-page app. Real asset paths go to the file
// server; everything else gets the shell, so a reload on any screen works.
//
// index.html is written out directly rather than delegated: http.FileServer
// answers a request for index.html with a redirect to its directory, which for
// the root path is a redirect back to itself.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name != "" && name != "." && name != "index.html" {
		if info, err := fs.Stat(s.assets, name); err == nil && !info.IsDir() {
			s.static.ServeHTTP(w, r)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", s.indexMod, bytes.NewReader(s.index))
}

// buildTime gives every embedded asset a stable modification time so
// conditional requests work. The binary's own timestamp is the closest thing
// to a build date available at runtime.
func buildTime() time.Time {
	exe, err := os.Executable()
	if err != nil {
		return time.Now()
	}
	info, err := os.Stat(exe)
	if err != nil {
		return time.Now()
	}
	return info.ModTime()
}

// securityHeaders applies a strict CSP. Everything the page needs is served
// from the binary itself, so no external origin is allowed at all.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self'; "+
				"script-src 'self'; connect-src 'self'; form-action 'self'; "+
				"frame-ancestors 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// auth wraps a handler so it only runs for a valid session, and enforces the
// CSRF token on anything that changes state.
func (s *Server) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "not signed in")
			return
		}
		sess, ok := s.sessions.lookup(cookie.Value)
		if !ok {
			clearSessionCookie(w)
			writeError(w, http.StatusUnauthorized, "session expired")
			return
		}
		if r.Method != http.MethodGet && r.Header.Get(csrfHeader) != sess.csrf {
			writeError(w, http.StatusForbidden, "invalid CSRF token")
			return
		}
		// A signed-in request is the one trustworthy source for the address
		// this interface is reached at.
		s.rememberOrigin(r)
		next(w, r)
	})
}

// Serve runs the HTTP server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		// No write timeout: a run trigger returns immediately, but log
		// downloads on a slow client should not be cut off.
		IdleTimeout: 120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.log.Infof("web interface listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// The response is already committed; nothing useful is left to do.
		return
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": logging.Redact(msg)})
}

// writeCodedError adds a stable code the interface can translate. The message
// still travels alongside it as the fallback and as technical detail.
func writeCodedError(w http.ResponseWriter, status int, code, msg string) {
	body := map[string]string{"error": logging.Redact(msg)}
	if code != "" {
		body["code"] = code
	}
	writeJSON(w, status, body)
}

func readJSON(r *http.Request, into any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}
