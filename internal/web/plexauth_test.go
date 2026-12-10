package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/plexauth"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

// fakePlexAuth is an in-memory plexAuthClient so the sign-in handlers can be
// tested without touching plex.tv. set authorized to make PollPin hand back a
// token.
type fakePlexAuth struct {
	pinID      int
	pinCode    string
	authToken  string
	authorized bool
	user       *plexauth.User
	resources  []plexauth.Resource
	pollCount  int
}

func (f *fakePlexAuth) CreatePin(ctx context.Context) (*plexauth.Pin, error) {
	return &plexauth.Pin{ID: f.pinID, Code: f.pinCode, Link: "https://app.plex.tv/auth#?clientID=x&code=" + f.pinCode}, nil
}

func (f *fakePlexAuth) PollPin(ctx context.Context, id int) (*plexauth.Pin, error) {
	f.pollCount++
	// the real client rebuilds the link on every poll, so model that here too
	link := "https://app.plex.tv/auth#?clientID=x&code=" + f.pinCode
	if !f.authorized {
		return &plexauth.Pin{ID: id, Code: f.pinCode, Link: link}, nil
	}
	return &plexauth.Pin{ID: id, Code: f.pinCode, AuthToken: f.authToken, Link: link}, nil
}

func (f *fakePlexAuth) FetchUser(ctx context.Context, token string) (*plexauth.User, error) {
	if f.user == nil {
		return &plexauth.User{Username: "ethan", Email: "e@example.com"}, nil
	}
	return f.user, nil
}

func (f *fakePlexAuth) FetchResources(ctx context.Context, token string) ([]plexauth.Resource, error) {
	return f.resources, nil
}

// newPlexTestServer builds a web server wired to a fake plex auth client and a
// restart channel.
func newPlexTestServer(t *testing.T, fake *fakePlexAuth) (*Server, *settings.Store, <-chan struct{}) {
	t.Helper()
	cfg := &config.Config{}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	if fake != nil {
		srv.SetPlexAuth(fake)
	}
	restarted := make(chan struct{}, 4)
	srv.OnRestart(func() { restarted <- struct{}{} })
	return srv, prefs, restarted
}

func TestPlexSigninUnavailableWithoutClient(t *testing.T) {
	srv, _, _ := newPlexTestServer(t, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/plex/signin", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d; want 503 when no plex client is wired", rec.Code)
	}
}

func TestPlexSigninStartReturnsCodeAndLink(t *testing.T) {
	fake := &fakePlexAuth{pinID: 7, pinCode: "ABCD-1234"}
	srv, _, _ := newPlexTestServer(t, fake)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/plex/signin", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", rec.Code)
	}
	var v map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v["code"] != "ABCD-1234" {
		t.Errorf("code = %q; want ABCD-1234", v["code"])
	}
	if !strings.Contains(v["link"], "code=ABCD-1234") {
		t.Errorf("link = %q; want it to carry the code", v["link"])
	}
}

func TestPlexSigninStatusPendingThenAuthorized(t *testing.T) {
	fake := &fakePlexAuth{
		pinID: 7, pinCode: "ABCD-1234", authToken: "tok",
		resources: []plexauth.Resource{
			{Name: "Home", ClientIdentifier: "home-1", Owned: true, AccessToken: "srv",
				Provides: []string{"server"},
				Connections: []plexauth.Connection{{URI: "http://10.0.0.5:32400", Local: true}}},
		},
	}
	srv, _, _ := newPlexTestServer(t, fake)
	h := srv.Handler()

	// start the flow
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/plex/signin", nil))

	// first poll: still pending
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/plex/signin/status", nil))
	var v plexSigninStatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != "pending" {
		t.Errorf("state = %q; want pending", v.State)
	}
	// every pending poll must carry the link, or the ui's open button dies
	// after the first poll
	if !strings.Contains(v.Link, "code=ABCD-1234") {
		t.Errorf("link = %q; want it to carry the code on pending polls", v.Link)
	}

	// authorize the fake, poll again: now authorized with the server listed
	fake.authorized = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/plex/signin/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != "authorized" {
		t.Fatalf("state = %q; want authorized", v.State)
	}
	if v.User == nil || v.User.Name != "ethan" {
		t.Errorf("user = %+v; want ethan", v.User)
	}
	if len(v.Servers) != 1 || v.Servers[0].ID != "home-1" || v.Servers[0].URI != "http://10.0.0.5:32400" {
		t.Errorf("servers = %+v; want the home server", v.Servers)
	}

	// a third poll returns the cached authorized state without re-resolving
	polls := fake.pollCount
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/plex/signin/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != "authorized" {
		t.Errorf("state = %q; want cached authorized", v.State)
	}
	if fake.pollCount != polls {
		t.Errorf("poll count = %d; want it unchanged (%d) once cached", fake.pollCount, polls)
	}
}

func TestPlexSigninSelectWritesSettingsAndRestarts(t *testing.T) {
	fake := &fakePlexAuth{
		pinID: 7, pinCode: "ABCD-1234", authToken: "acct-tok", authorized: true,
		resources: []plexauth.Resource{
			{Name: "Home", ClientIdentifier: "home-1", Owned: true, AccessToken: "srv-tok",
				Provides: []string{"server"},
				Connections: []plexauth.Connection{{URI: "http://10.0.0.5:32400/", Local: true}}},
		},
	}
	srv, prefs, restarted := newPlexTestServer(t, fake)
	h := srv.Handler()

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/plex/signin", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/plex/signin/status", nil))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/plex/signin/select", strings.NewReader(`{"server":"home-1"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", rec.Code)
	}

	got := prefs.Get().General
	if got.PlexURL != "http://10.0.0.5:32400" {
		t.Errorf("plexUrl = %q; want http://10.0.0.5:32400 (trailing slash trimmed)", got.PlexURL)
	}
	if got.PlexToken != "srv-tok" {
		t.Errorf("plexToken = %q; want the server's own accessToken", got.PlexToken)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Error("restart callback not fired after select")
	}
}

func TestPlexSigninSelectWithoutSignInFails(t *testing.T) {
	fake := &fakePlexAuth{pinID: 7, pinCode: "ABCD-1234"}
	srv, _, _ := newPlexTestServer(t, fake)

	// select before starting / authorizing sign in
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/plex/signin/select", strings.NewReader(`{"server":"home-1"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400 when not signed in", rec.Code)
	}
}

func TestPlexSignoutClearsSettingsAndRestarts(t *testing.T) {
	cfg := &config.Config{}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := prefs.Get()
	start.General.PlexURL = "http://plex.example"
	start.General.PlexToken = "tok"
	if err := prefs.Set(start); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	restarted := make(chan struct{}, 1)
	srv.OnRestart(func() { restarted <- struct{}{} })

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/plex/signout", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", rec.Code)
	}
	got := prefs.Get().General
	if got.PlexURL != "" || got.PlexToken != "" {
		t.Errorf("plex settings = %q/%q; want both cleared", got.PlexURL, got.PlexToken)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Error("restart callback not fired after sign out")
	}
}