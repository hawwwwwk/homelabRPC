package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock so expiry and rate-limit windows
// can be tested without sleeping.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestManager(password string) (*Manager, *fakeClock) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	m := New(password)
	m.now = clock.Now
	return m, clock
}

// req builds a request from a given ip, optionally carrying the session
// cookie captured from an earlier response.
func req(method, target, ip string, cookie *http.Cookie) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = ip + ":54321"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return r
}

// login performs a successful session mint and returns the session cookie
// from the response, so later requests can present it.
func login(t *testing.T, m *Manager) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	m.NewSession(rec, req(http.MethodPost, "/login", "192.0.2.10", nil))
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName {
			return c
		}
	}
	t.Fatal("login did not set a session cookie")
	return nil
}

func TestDisabledManagerLetsEverythingThrough(t *testing.T) {
	m, _ := newTestManager("")
	if m.Enabled() {
		t.Error("empty password should disable auth")
	}
	if m.Login("anything") {
		t.Error("disabled manager must not accept any password")
	}
	called := false
	h := m.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	h.ServeHTTP(httptest.NewRecorder(), req(http.MethodGet, "/api/status", "192.0.2.10", nil))
	if !called {
		t.Error("disabled manager blocked a request")
	}
}

func TestLoginConstantTimePath(t *testing.T) {
	m, _ := newTestManager("correct horse")
	if !m.Login("correct horse") {
		t.Error("correct password rejected")
	}
	for _, wrong := range []string{"", "Correct horse", "correct hors", "correct horsee", "correct horse "} {
		if m.Login(wrong) {
			t.Errorf("wrong password %q accepted", wrong)
		}
	}
}

func TestSessionLifecycle(t *testing.T) {
	m, clock := newTestManager("pw")
	cookie := login(t, m)

	sess, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie))
	if !ok {
		t.Fatal("session cookie not accepted")
	}
	if sess.CSRF == "" {
		t.Error("session has no csrf token")
	}

	// sliding: touching the session near the end keeps it alive
	clock.Advance(SessionTTL - time.Hour)
	if _, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Fatal("sliding session expired early")
	}
	clock.Advance(SessionTTL - time.Hour)
	if _, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Error("session should still be alive after sliding once more")
	}

	// untouched sessions die after the ttl: no Session call in between, or
	// the expiry would slide forward like above
	m2, clock2 := newTestManager("pw")
	cookie2 := login(t, m2)
	clock2.Advance(SessionTTL + time.Second)
	if _, ok := m2.Session(req(http.MethodGet, "/", "192.0.2.10", cookie2)); ok {
		t.Error("session survived past its ttl")
	}
}

func TestSessionCookieFlags(t *testing.T) {
	m, _ := newTestManager("pw")
	rec := httptest.NewRecorder()
	m.NewSession(rec, req(http.MethodPost, "/login", "192.0.2.10", nil))
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookie count = %d, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != CookieName {
		t.Errorf("cookie name = %q", c.Name)
	}
	if !c.HttpOnly {
		t.Error("session cookie is not httponly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("sameSite = %v, want lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Errorf("path = %q, want /", c.Path)
	}
	if c.MaxAge != int(SessionTTL.Seconds()) {
		t.Errorf("maxAge = %d, want %d", c.MaxAge, int(SessionTTL.Seconds()))
	}
	if c.Secure {
		t.Error("cookie marked secure on a plain http request")
	}

	// behind an https reverse proxy the same cookie must be secure
	rec2 := httptest.NewRecorder()
	r := req(http.MethodPost, "/login", "192.0.2.10", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	m.NewSession(rec2, r)
	if !rec2.Result().Cookies()[0].Secure {
		t.Error("cookie not marked secure behind an https proxy")
	}
}

func TestLogoutDropsSession(t *testing.T) {
	m, _ := newTestManager("pw")
	cookie := login(t, m)
	if _, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Fatal("setup: session missing")
	}

	rec := httptest.NewRecorder()
	m.Logout(rec, req(http.MethodPost, "/logout", "192.0.2.10", cookie))
	if _, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); ok {
		t.Error("session survived logout")
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("logout did not clear the cookie")
	}
}

func TestRequireRedirectsPagesAndRejectsAPI(t *testing.T) {
	m, _ := newTestManager("pw")
	h := m.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// unauthenticated page request: redirect to the login page
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req(http.MethodGet, "/", "192.0.2.10", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("page status = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/login" {
		t.Errorf("redirect location = %q, want /login", loc)
	}

	// unauthenticated api request: plain 401 so fetch callers can react
	for _, target := range []string{"/api/status", "/api/config"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req(http.MethodGet, target, "192.0.2.10", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s status = %d, want 401", target, rec.Code)
		}
	}

	// unauthenticated mutating request: 401 as well
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req(http.MethodPost, "/api/settings", "192.0.2.10", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("post status = %d, want 401", rec.Code)
	}

	// authenticated: through
	cookie := login(t, m)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req(http.MethodGet, "/", "192.0.2.10", cookie))
	if rec.Code != http.StatusOK {
		t.Errorf("authenticated page status = %d, want 200", rec.Code)
	}
}

func TestRequireCSRF(t *testing.T) {
	m, _ := newTestManager("pw")
	cookie := login(t, m)
	sess, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie))
	if !ok {
		t.Fatal("setup: no session")
	}

	h := m.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// mutating request without a token: rejected
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req(http.MethodPost, "/api/settings", "192.0.2.10", cookie))
	if rec.Code != http.StatusForbidden {
		t.Errorf("no csrf status = %d, want 403", rec.Code)
	}

	// wrong token: rejected
	rec = httptest.NewRecorder()
	r := req(http.MethodPost, "/api/settings", "192.0.2.10", cookie)
	r.Header.Set(csrfHeader, "not-the-token")
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Errorf("wrong csrf status = %d, want 403", rec.Code)
	}

	// header token: through
	rec = httptest.NewRecorder()
	r = req(http.MethodPost, "/api/settings", "192.0.2.10", cookie)
	r.Header.Set(csrfHeader, sess.CSRF)
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("header csrf status = %d, want 200", rec.Code)
	}

	// form field token: through (plain html forms cannot set headers)
	rec = httptest.NewRecorder()
	form := url.Values{csrfField: {sess.CSRF}}
	r = httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(form.Encode()))
	r.RemoteAddr = "192.0.2.10:54321"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("form csrf status = %d, want 200", rec.Code)
	}

	// safe methods skip the csrf check entirely
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req(http.MethodGet, "/api/status", "192.0.2.10", cookie))
	if rec.Code != http.StatusOK {
		t.Errorf("get without csrf status = %d, want 200", rec.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	m, clock := newTestManager("pw")
	for i := range maxFailedLogins {
		if !m.AllowLogin(req(http.MethodPost, "/login", "192.0.2.20", nil)) {
			t.Fatalf("attempt %d blocked too early", i+1)
		}
		m.NoteFailedLogin(req(http.MethodPost, "/login", "192.0.2.20", nil))
	}
	if m.AllowLogin(req(http.MethodPost, "/login", "192.0.2.20", nil)) {
		t.Error("limiter did not trip after the allowed failures")
	}
	// other ips keep their own budget
	if !m.AllowLogin(req(http.MethodPost, "/login", "192.0.2.21", nil)) {
		t.Error("rate limit leaked across ips")
	}
	// the window sliding past resets the budget
	clock.Advance(loginWindow + time.Second)
	if !m.AllowLogin(req(http.MethodPost, "/login", "192.0.2.20", nil)) {
		t.Error("limiter did not reset after the window passed")
	}
	// a success clears the counter for that ip
	for i := range maxFailedLogins - 1 {
		m.NoteFailedLogin(req(http.MethodPost, "/login", "192.0.2.20", nil))
		_ = i
	}
	m.ClearLoginAttempts(req(http.MethodPost, "/login", "192.0.2.20", nil))
	if !m.AllowLogin(req(http.MethodPost, "/login", "192.0.2.20", nil)) {
		t.Error("clearing attempts did not reset the limiter")
	}
}

func TestClientIP(t *testing.T) {
	r := req(http.MethodGet, "/", "192.0.2.30", nil)
	if got := ClientIP(r); got != "192.0.2.30" {
		t.Errorf("ClientIP = %q, want the connection address", got)
	}
	r.Header.Set("X-Forwarded-For", "203.0.113.7, 198.51.100.1")
	if got := ClientIP(r); got != "203.0.113.7" {
		t.Errorf("ClientIP = %q, want the first forwarded entry", got)
	}
	r2 := req(http.MethodGet, "/", "192.0.2.30", nil)
	r2.Header.Set("X-Forwarded-For", "  ")
	if got := ClientIP(r2); got != "192.0.2.30" {
		t.Errorf("ClientIP = %q, want the connection address when the header is blank", got)
	}
}

// newPersistedManager builds a disk-backed manager sharing the given clock,
// standing in for a process restart against the same data dir.
func newPersistedManager(t *testing.T, password, dir string, clock *fakeClock) *Manager {
	t.Helper()
	m, err := NewWithFile(password, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.now = clock.Now
	return m
}

func TestSessionsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}

	m := newPersistedManager(t, "pw", dir, clock)
	cookie := login(t, m)
	first, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie))
	if !ok {
		t.Fatal("session cookie not accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, sessionsFile)); err != nil {
		t.Fatalf("sessions file not written: %v", err)
	}

	// a restart against the same dir keeps the session, csrf included
	m2 := newPersistedManager(t, "pw", dir, clock)
	sess, ok := m2.Session(req(http.MethodGet, "/", "192.0.2.10", cookie))
	if !ok {
		t.Fatal("session did not survive the restart")
	}
	if sess.CSRF != first.CSRF {
		t.Errorf("csrf after restart = %q, want %q", sess.CSRF, first.CSRF)
	}

	// one hour before the original expiry the session slides forward; a day
	// past that expiry a fresh manager must still accept it, which only
	// works if the slid expiry made it to disk
	clock.Advance(SessionTTL - time.Hour)
	if _, ok := m2.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Fatal("session expired an hour early")
	}
	clock.Advance(25 * time.Hour)
	m3 := newPersistedManager(t, "pw", dir, clock)
	if _, ok := m3.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Error("slid session did not survive the restart")
	}

	// signing out sticks across restarts too
	m3.Logout(httptest.NewRecorder(), req(http.MethodPost, "/logout", "192.0.2.10", cookie))
	m4 := newPersistedManager(t, "pw", dir, clock)
	if _, ok := m4.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); ok {
		t.Error("logged out session survived the restart")
	}
}

func TestSessionFilePinnedToPassword(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}

	m := newPersistedManager(t, "pw", dir, clock)
	cookie := login(t, m)

	// rotating the password drops every session minted under the old one
	m2 := newPersistedManager(t, "new pw", dir, clock)
	if _, ok := m2.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); ok {
		t.Error("session survived a password change")
	}
	// the old password still accepts it: the rotation only cleared the
	// sessions loaded under the mismatching hash, not the file
	m3 := newPersistedManager(t, "pw", dir, clock)
	if _, ok := m3.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Error("session rejected under the unchanged password")
	}
}

func TestCorruptSessionFileStartsFresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sessionsFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	m := newPersistedManager(t, "pw", dir, clock)
	if !m.Enabled() {
		t.Error("corrupt session file disabled auth")
	}
	cookie := login(t, m)
	if _, ok := m.Session(req(http.MethodGet, "/", "192.0.2.10", cookie)); !ok {
		t.Error("fresh session rejected after a corrupt file")
	}
}

func TestNewWithFileInMemoryFallbacks(t *testing.T) {
	// no password or no dir: nothing to persist, nothing to protect
	for _, tc := range []struct{ password, dir string }{
		{"", t.TempDir()},
		{"pw", ""},
	} {
		m, err := NewWithFile(tc.password, tc.dir)
		if err != nil {
			t.Fatalf("NewWithFile(%q, %q) error: %v", tc.password, tc.dir, err)
		}
		if m.sessPath != "" {
			t.Errorf("NewWithFile(%q, %q) should stay in memory", tc.password, tc.dir)
		}
	}
}
