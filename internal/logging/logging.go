// Package logging provides the application logger and helpers to keep secrets
// out of log output.
package logging

import (
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
)

// tokenLike matches anything that looks like a GitHub token so it can never be
// written to disk, even if it slips into an error string from a subprocess.
var tokenLike = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}`)

var (
	mu      sync.RWMutex
	secrets []string
)

// RegisterSecret marks a value as sensitive. Every later log line has it
// replaced with a placeholder.
func RegisterSecret(s string) {
	if len(s) < 6 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for _, existing := range secrets {
		if existing == s {
			return
		}
	}
	secrets = append(secrets, s)
}

// ClearSecrets drops all registered secrets. Used when the configuration is
// replaced so stale tokens do not pile up.
func ClearSecrets() {
	mu.Lock()
	defer mu.Unlock()
	secrets = nil
}

// Redact removes registered secrets and anything token-shaped from s.
func Redact(s string) string {
	mu.RLock()
	current := make([]string, len(secrets))
	copy(current, secrets)
	mu.RUnlock()

	for _, secret := range current {
		s = strings.ReplaceAll(s, secret, "***")
	}
	// Credentials embedded in a clone URL: https://user:token@host/...
	s = credentialsInURL.ReplaceAllString(s, "://***@")
	return tokenLike.ReplaceAllString(s, "***")
}

var credentialsInURL = regexp.MustCompile(`://[^/@\s]+:[^/@\s]+@`)

// redactWriter strips secrets from everything written through it.
type redactWriter struct{ w io.Writer }

func (r redactWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(r.w, Redact(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Logger is the shared application logger.
type Logger struct {
	*log.Logger
	ring *Ring
}

// New builds a logger that writes to out and keeps the last lines in memory so
// the web UI can show them without reading the file back.
func New(out io.Writer, ring *Ring) *Logger {
	w := io.MultiWriter(redactWriter{out}, ring)
	return &Logger{Logger: log.New(w, "", log.LstdFlags), ring: ring}
}

// Infof logs an informational message.
func (l *Logger) Infof(format string, args ...any) {
	l.Printf("INFO  "+format, args...)
}

// Warnf logs a warning.
func (l *Logger) Warnf(format string, args ...any) {
	l.Printf("WARN  "+format, args...)
}

// Errorf logs an error.
func (l *Logger) Errorf(format string, args ...any) {
	l.Printf("ERROR "+format, args...)
}

// Lines returns the buffered log lines, oldest first.
func (l *Logger) Lines() []string { return l.ring.Lines() }

// Ring is a fixed-size in-memory buffer of the most recent log lines.
type Ring struct {
	mu   sync.Mutex
	buf  []string
	max  int
	part strings.Builder
}

// NewRing creates a ring holding at most max lines.
func NewRing(max int) *Ring { return &Ring{max: max} }

func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.part.WriteString(Redact(string(p)))
	text := r.part.String()
	for {
		idx := strings.IndexByte(text, '\n')
		if idx < 0 {
			break
		}
		r.push(text[:idx])
		text = text[idx+1:]
	}
	r.part.Reset()
	r.part.WriteString(text)
	return len(p), nil
}

func (r *Ring) push(line string) {
	r.buf = append(r.buf, line)
	if len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
}

// Lines returns a copy of the buffered lines.
func (r *Ring) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.buf))
	copy(out, r.buf)
	return out
}

// Discard is a logger that throws everything away, for tests.
func Discard() *Logger { return New(io.Discard, NewRing(1)) }

// OpenFile opens the log file for appending, creating parent directories.
func OpenFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	return f, nil
}
