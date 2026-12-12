package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/hawwwwwk/homelabRPC/internal/auth"
	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

// newAuthServer builds a server wired the way main does, with the given
// dashboard password ("" = auth disabled). oauth and gateway are real but
// unlinked, so status rendering works without any network access.
func newAuthServer(t *testing.T, password string) *Server {
	t.Helper()
	cfg := &config.Config{DashboardPassword: password}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := tokens.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	oauth := discord.NewOAuth(cfg, store, slog.Default())
	gw := discord.NewGateway(oauth, "client-id", false, slog.Default())
	return New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
}

// postLogin runs the login form and returns the session cookie.
func postLogin(t *testing.T, h http.Handler, password string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"password": {password}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			return c
		}
	}
	t.Fatal("login response carried no session cookie")
	return nil
}

// TestAuthDisabledRoutesStayOpen guards the backward-compatible mode: with no
// password configured every existing route answers exactly as before.
func TestAuthDisabledRoutesStayOpen(t *testing.T) {
	srv := newAuthServer(t, "")
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("index status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "homelabRPC") {
		t.Error("index page did not render")
	}
	if strings.Contains(rec.Body.String(), `action="/logout"`) {
		t.Error("sign out button rendered while auth is disabled")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("api status = %d, want 200", rec.Code)
	}

	// the login page has nothing to offer when auth is off
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Errorf("login page status = %d location = %q, want redirect to /", rec.Code, rec.Header().Get("Location"))
	}
}

// TestAuthEnabledBlocksUnauthenticated walks every protected route and makes
// sure none of them answers without a session. page requests redirect to the
// login form, api and mutating requests get a plain 401.
func TestAuthEnabledBlocksUnauthenticated(t *testing.T) {
	srv := newAuthServer(t, "open-sesame")
	h := srv.Handler()
	tests := []struct {
		method, target string
		want           int
	}{
		{http.MethodGet, "/", http.StatusFound},
		{http.MethodGet, "/auth/discord", http.StatusFound},
		{http.MethodGet, "/auth/discord/device/status", http.StatusFound},
		{http.MethodGet, "/auth/discord/device/qr", http.StatusFound},
		{http.MethodGet, "/api/status", http.StatusUnauthorized},
		{http.MethodGet, "/api/config", http.StatusUnauthorized},
		{http.MethodGet, "/api/art-preview/poster", http.StatusUnauthorized},
		{http.MethodGet, "/api/plex/signin/status", http.StatusUnauthorized},
		{http.MethodPost, "/api/settings", http.StatusUnauthorized},
		{http.MethodPost, "/api/config", http.StatusUnauthorized},
		{http.MethodPost, "/api/plex/signin", http.StatusUnauthorized},
		{http.MethodPost, "/api/plex/signin/select", http.StatusUnauthorized},
		{http.MethodPost, "/api/plex/signout", http.StatusUnauthorized},
		{http.MethodPost, "/auth/discord/device", http.StatusUnauthorized},
		{http.MethodPost, "/auth/discord/device/cancel", http.StatusUnauthorized},
		{http.MethodPost, "/auth/logout", http.StatusUnauthorized},
	}
	for _, tc := range tests {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil))
		if rec.Code != tc.want {
			t.Errorf("%s %s status = %d, want %d", tc.method, tc.target, rec.Code, tc.want)
			continue
		}
		if tc.want == http.StatusFound && rec.Header().Get("Location") != "/login" {
			t.Errorf("%s %s redirected to %q, want /login", tc.method, tc.target, rec.Header().Get("Location"))
		}
	}
}

// TestAuthPublicAllowlist pins the routes that must stay reachable without a
// session: the login page and its stylesheet, the artwork endpoints discord
// fetches for the presence card, the discord oauth callback and the logout
// itself.
func TestAuthPublicAllowlist(t *testing.T) {
	srv := newAuthServer(t, "open-sesame")
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("login page status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `action="/login"`) || !strings.Contains(body, `type="password"`) {
		t.Error("login page did not render the password form")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/7.css", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("stylesheet status = %d, want 200", rec.Code)
	}

	// artwork: unconfigured sources make these fail downstream, but the
	// point is that auth never intercepts them
	for _, target := range []string{"/art/abc123", "/art/plex/12345"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden ||
			(rec.Code == http.StatusFound && rec.Header().Get("Location") == "/login") {
			t.Errorf("%s was blocked by auth: %d", target, rec.Code)
		}
	}

	// the oauth callback answers with its own bad-state error, not a login
	// redirect: discord lands here without any session cookie
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/discord/callback", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", rec.Code)
	}

	// logout is public so a stale cookie can always be cleared
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/logout", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Errorf("logout status = %d location = %q, want redirect to /login", rec.Code, rec.Header().Get("Location"))
	}
}

// TestLoginFlow walks the whole happy path: wrong password, right password,
// authenticated page and api access, csrf enforcement and sign out.
func TestLoginFlow(t *testing.T) {
	srv := newAuthServer(t, "open-sesame")
	h := srv.Handler()

	// wrong password: the form comes back with an error
	rec := postLogin(t, h, "hunter2")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "wrong password") {
		t.Error("wrong password did not render an error message")
	}

	// right password: session cookie and a redirect to the dashboard
	rec = postLogin(t, h, "open-sesame")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("login status = %d location = %q, want redirect to /", rec.Code, rec.Header().Get("Location"))
	}
	cookie := sessionCookie(t, rec)
	if !cookie.HttpOnly {
		t.Error("session cookie is not httponly")
	}

	// the dashboard now renders, carrying the csrf token for fetch calls
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated index status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `action="/logout"`) {
		t.Error("sign out button missing from the dashboard")
	}
	sessReq := httptest.NewRequest(http.MethodGet, "/", nil)
	sessReq.AddCookie(cookie)
	sess, ok := srv.auth.Session(sessReq)
	if !ok {
		t.Fatal("server does not recognise the session cookie")
	}
	if !strings.Contains(rec.Body.String(), sess.CSRF) {
		t.Error("csrf token missing from the dashboard page")
	}

	// api access with the session
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("authenticated api status = %d, want 200", rec.Code)
	}
	// the csrf token never leaks into an api response
	if strings.Contains(rec.Body.String(), sess.CSRF) {
		t.Error("csrf token leaked into /api/status")
	}

	// already signed in: the login page steps aside
	req = httptest.NewRequest(http.MethodGet, "/login", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Errorf("login page while signed in = %d %q, want redirect to /", rec.Code, rec.Header().Get("Location"))
	}

	// mutating without the csrf token: rejected even with a valid session
	req = httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"artPreference":"poster"}`))
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("post without csrf status = %d, want 403", rec.Code)
	}

	// mutating with the header token: through
	req = httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"artPreference":"poster"}`))
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", sess.CSRF)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("post with header csrf status = %d, want 200", rec.Code)
	}

	// plain html forms carry the token as a field instead
	form := url.Values{"csrf_token": {sess.CSRF}}
	req = httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Errorf("unlink form with csrf status = %d, want 302", rec.Code)
	}

	// sign out drops the session
	req = httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout status = %d location = %q, want redirect to /login", rec.Code, rec.Header().Get("Location"))
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Errorf("stale cookie after logout = %d %q, want redirect to /login", rec.Code, rec.Header().Get("Location"))
	}
}

// TestLoginRateLimit checks that repeated wrong guesses trip the limiter and
// that the correct password cannot slip through while it is tripped.
func TestLoginRateLimit(t *testing.T) {
	srv := newAuthServer(t, "open-sesame")
	h := srv.Handler()
	for range 5 {
		if rec := postLogin(t, h, "wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("early attempt status = %d, want 401", rec.Code)
		}
	}
	if rec := postLogin(t, h, "wrong"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("sixth attempt status = %d, want 429", rec.Code)
	}
	// even the right password is held off until the window passes
	if rec := postLogin(t, h, "open-sesame"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("correct password while limited status = %d, want 429", rec.Code)
	}
}
