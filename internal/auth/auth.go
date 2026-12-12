// Package auth implements the optional single-admin dashboard login: a
// password checked in constant time, server-side sessions carried by an
// httponly cookie, per-session csrf tokens and a small per-ip login rate
// limiter. everything lives in memory: sessions die with the process, which
// is fine for a single-admin homelab dashboard and keeps the image free of
// any database.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// CookieName carries the session token.
	CookieName = "homelabrpc_session"
	// SessionTTL is how long a session lives. it slides forward on every
	// authenticated request, so an active browser stays signed in while an
	// idle one is dropped after a week.
	SessionTTL = 7 * 24 * time.Hour
	// loginWindow is the sliding window of the brute-force limiter and
	// maxFailedLogins how many wrong passwords it tolerates inside it.
	loginWindow     = 10 * time.Minute
	maxFailedLogins = 5
	// maxLoginBuckets caps the limiter map so a spray of forged forwarded
	// addresses cannot grow it without bound. past the cap the whole map is
	// reset, which only ever loosens the limiter, never the session check.
	maxLoginBuckets = 4096
)

const (
	// csrfHeader carries the per-session token on fetch calls, csrfField on
	// plain html form posts.
	csrfHeader = "X-CSRF-Token"
	csrfField  = "csrf_token"
)

// Session is one logged-in dashboard session.
type Session struct {
	// CSRF is the per-session token mutating requests must present.
	CSRF string
	// ExpiresAt slides forward on every authenticated request.
	ExpiresAt time.Time
}

type loginBucket struct {
	fails     int
	windowEnd time.Time
}

// Manager holds the password hash, the live sessions and the login rate
// limiter. a zero-value manager is not usable; build one with New.
type Manager struct {
	enabled  bool
	password [sha256.Size]byte // sha256 of the configured password

	mu       sync.Mutex
	sessions map[string]Session
	logins   map[string]loginBucket

	// now is swappable in tests.
	now func() time.Time
}

// New builds a manager for the given password. an empty password disables
// auth entirely: Enabled reports false and Require lets everything through.
func New(password string) *Manager {
	m := &Manager{
		sessions: map[string]Session{},
		logins:   map[string]loginBucket{},
		now:      time.Now,
	}
	if password != "" {
		m.enabled = true
		m.password = sha256.Sum256([]byte(password))
	}
	return m
}

// Enabled reports whether the dashboard requires a login.
func (m *Manager) Enabled() bool { return m.enabled }

// Login verifies a candidate password. both sides are hashed before the
// constant-time compare, so neither the password length nor the match
// position leaks through timing.
func (m *Manager) Login(password string) bool {
	if !m.enabled {
		return false
	}
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], m.password[:]) == 1
}

// NewSession creates a session and sets the session cookie. the token is 32
// random bytes; the raw value only ever travels in the cookie, the server
// keeps the same string as the map key.
func (m *Manager) NewSession(w http.ResponseWriter, r *http.Request) {
	var tokenRaw, csrfRaw [32]byte
	// crypto/rand only fails if the os entropy source is broken, in which
	// case there is no safe way to mint a session anyway.
	if _, err := rand.Read(tokenRaw[:]); err != nil {
		panic("auth: crypto/rand unavailable: " + err.Error())
	}
	if _, err := rand.Read(csrfRaw[:]); err != nil {
		panic("auth: crypto/rand unavailable: " + err.Error())
	}
	token := base64.RawURLEncoding.EncodeToString(tokenRaw[:])
	now := m.now()
	m.mu.Lock()
	m.pruneLocked(now)
	m.sessions[token] = Session{
		CSRF:      base64.RawURLEncoding.EncodeToString(csrfRaw[:]),
		ExpiresAt: now.Add(SessionTTL),
	}
	m.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsTLS(r),
		Expires:  now.Add(SessionTTL),
		MaxAge:   int(SessionTTL.Seconds()),
	})
}

// Session returns the session behind the request cookie and slides its
// expiry forward. it reports false for missing, unknown or expired cookies.
func (m *Manager) Session(r *http.Request) (Session, bool) {
	if !m.enabled {
		return Session{}, false
	}
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		return Session{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[cookie.Value]
	if !ok || !now.Before(sess.ExpiresAt) {
		delete(m.sessions, cookie.Value)
		return Session{}, false
	}
	sess.ExpiresAt = now.Add(SessionTTL)
	m.sessions[cookie.Value] = sess
	return sess, true
}

// Logout drops the session behind the request cookie and clears the cookie.
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(CookieName); err == nil {
		m.mu.Lock()
		delete(m.sessions, cookie.Value)
		m.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsTLS(r),
	})
}

// AllowLogin reports whether the request's ip may attempt a login right now.
func (m *Manager) AllowLogin(r *http.Request) bool {
	ip := ClientIP(r)
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	b, ok := m.logins[ip]
	if !ok || !now.Before(b.windowEnd) {
		return true
	}
	return b.fails < maxFailedLogins
}

// NoteFailedLogin records one failed login attempt for the request's ip.
func (m *Manager) NoteFailedLogin(r *http.Request) {
	ip := ClientIP(r)
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.logins[ip]
	if !now.Before(b.windowEnd) {
		b = loginBucket{windowEnd: now.Add(loginWindow)}
	}
	b.fails++
	if len(m.logins) >= maxLoginBuckets {
		m.logins = map[string]loginBucket{}
	}
	m.logins[ip] = b
}

// ClearLoginAttempts resets the failed-login counter for the request's ip.
// called after a successful login so someone who knows the password is never
// locked out by their own earlier fat fingers.
func (m *Manager) ClearLoginAttempts(r *http.Request) {
	m.mu.Lock()
	delete(m.logins, ClientIP(r))
	m.mu.Unlock()
}

// pruneLocked drops expired sessions and rate-limit buckets. callers hold m.
func (m *Manager) pruneLocked(now time.Time) {
	for tok, sess := range m.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(m.sessions, tok)
		}
	}
	for ip, b := range m.logins {
		if !now.Before(b.windowEnd) {
			delete(m.logins, ip)
		}
	}
}

// Require wraps a handler with the session check. when auth is disabled it is
// a passthrough. unauthenticated page requests redirect to /login, api and
// mutating requests get a plain 401 so fetch calls can react instead of
// following a redirect. authenticated mutating requests must also present the
// session's csrf token (header or form field).
func (m *Manager) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !m.enabled {
			next(w, r)
			return
		}
		sess, ok := m.Session(r)
		if !ok {
			if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if isMutating(r.Method) && !m.csrfOK(r, sess) {
			http.Error(w, "csrf token missing or wrong", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// csrfOK checks the request's csrf token against the session's in constant
// time. fetch calls carry it as the X-CSRF-Token header; plain html forms
// carry it as a csrf_token field. the form body is only consumed here, none
// of the protected handlers read a urlencoded body themselves.
func (m *Manager) csrfOK(r *http.Request, sess Session) bool {
	if tok := r.Header.Get(csrfHeader); tok != "" {
		return subtle.ConstantTimeCompare([]byte(tok), []byte(sess.CSRF)) == 1
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		return false
	}
	if err := r.ParseForm(); err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(r.PostFormValue(csrfField)), []byte(sess.CSRF)) == 1
}

// ClientIP extracts the client address the login rate limiter keys on: the
// first X-Forwarded-For entry when running behind a reverse proxy, otherwise
// the connection address. a directly exposed server can be reached with a
// forged X-Forwarded-For header to spread attempts across buckets, so put it
// behind a proxy that sets the header, or accept the tradeoff.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.Index(xff, ","); i >= 0 {
			xff = xff[:i]
		}
		if ip := strings.TrimSpace(xff); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// requestIsTLS reports whether the request arrived over tls, either directly
// or through a reverse proxy that forwards X-Forwarded-Proto: https. the
// session cookie is marked secure only then, so plain-http lan deployments
// keep working.
func requestIsTLS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
