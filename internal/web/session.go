package web

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	sessionCookie = "ghb_session"
	sessionTTL    = 12 * time.Hour
	csrfHeader    = "X-CSRF-Token"
)

type session struct {
	csrf    string
	expires time.Time
}

// sessions is an in-memory session table. Sessions do not survive a restart of
// the service, which is the right trade for a tool that is used a few minutes
// at a time.
type sessions struct {
	mu   sync.Mutex
	byID map[string]session
}

func newSessions() *sessions {
	return &sessions{byID: make(map[string]session)}
}

// create issues a new session and returns its id and CSRF token.
func (s *sessions) create() (id, csrf string, err error) {
	if id, err = randomToken(); err != nil {
		return "", "", err
	}
	if csrf, err = randomToken(); err != nil {
		return "", "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(time.Now())
	s.byID[id] = session{csrf: csrf, expires: time.Now().Add(sessionTTL)}
	return id, csrf, nil
}

// lookup returns the session for id if it exists and has not expired.
func (s *sessions) lookup(id string) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.byID[id]
	if !ok {
		return session{}, false
	}
	if time.Now().After(sess.expires) {
		delete(s.byID, id)
		return session{}, false
	}
	return sess, true
}

func (s *sessions) destroy(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byID, id)
}

// destroyAll invalidates every session, used when the password changes.
func (s *sessions) destroyAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID = make(map[string]session)
}

func (s *sessions) prune(now time.Time) {
	for id, sess := range s.byID {
		if now.After(sess.expires) {
			delete(s.byID, id)
		}
	}
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
		// Secure is deliberately not set: the service speaks plain HTTP on the
		// LAN port, and a Secure cookie would simply never be sent back.
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// loginLimiter slows down password guessing without locking anyone out
// permanently.
type loginLimiter struct {
	mu       sync.Mutex
	failures int
	until    time.Time
}

// allow reports whether a login attempt may proceed right now.
func (l *loginLimiter) allow(now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Before(l.until) {
		return false, l.until.Sub(now).Round(time.Second)
	}
	return true, 0
}

// fail records a wrong password and applies a growing delay from the fifth
// attempt onwards.
func (l *loginLimiter) fail(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures++
	if l.failures < 5 {
		return
	}
	wait := time.Duration(l.failures-4) * 5 * time.Second
	if wait > 5*time.Minute {
		wait = 5 * time.Minute
	}
	l.until = now.Add(wait)
}

func (l *loginLimiter) succeed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures = 0
	l.until = time.Time{}
}
