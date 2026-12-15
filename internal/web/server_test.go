package web

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

// TestHandleArtPadsToSquare serves a wide image and checks that the endpoint
// returns a 1024x1024 transparent png with the image fitted inside.
func TestHandleArtPadsToSquare(t *testing.T) {
	var src bytes.Buffer
	wide := image.NewRGBA(image.Rect(0, 0, 200, 50))
	for x := range 200 {
		for y := range 50 {
			wide.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	if err := png.Encode(&src, wide); err != nil {
		t.Fatal(err)
	}

	jelly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/deadbeef/Images":
			json.NewEncoder(w).Encode([]map[string]string{
				{"ImageType": "Primary", "ImageTag": "poster-tag"},
			})
		case "/Items/deadbeef/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			w.Write(src.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer jelly.Close()

	cfg := &config.Config{JellyfinURL: jelly.URL, JellyfinAPIKey: "test-key"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	req := httptest.NewRequest("GET", "/art/deadbeef?tag=poster-tag", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode padded png: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 1024 || b.Dy() != 1024 {
		t.Errorf("padded bounds = %dx%d, want 1024x1024", b.Dx(), b.Dy())
	}
	// corners must be transparent padding, image content must be centered
	if c := img.At(0, 0); color.NRGBAModel.Convert(c).(color.NRGBA).A != 0 {
		t.Errorf("corner alpha != 0 (want transparent padding)")
	}
	if c := img.At(512, 512); color.NRGBAModel.Convert(c).(color.NRGBA).A != 255 {
		t.Errorf("center alpha != 255 (want image content)")
	}
}

func TestHandleArtRejectsBadIDs(t *testing.T) {
	cfg := &config.Config{JellyfinURL: "http://127.0.0.1:1", JellyfinAPIKey: "test-key"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	for _, id := range []string{"abc!", "%2e%2e", "not-an-uuid", "abcdef00-1234567890abcdef00000000000000000000000000000000000000000000000000"} {
		req := httptest.NewRequest("GET", "/art/"+id, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("id %q: status = %d, want 404", id, rec.Code)
		}
	}
}

// previewJelly serves the fixed sample series used for artwork previews.
func previewJelly(t *testing.T) *httptest.Server {
	t.Helper()
	jelly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/a401166244eb55a0f2b156956e6df66d/Images":
			json.NewEncoder(w).Encode([]map[string]string{
				{"ImageType": "Primary", "ImageTag": "poster-tag"},
				{"ImageType": "Banner", "ImageTag": "banner-tag"},
			})
		case "/Items/a401166244eb55a0f2b156956e6df66d/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("preview-png"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(jelly.Close)
	return jelly
}

func TestHandleArtPreview(t *testing.T) {
	cfg := &config.Config{JellyfinURL: previewJelly(t).URL, JellyfinAPIKey: "test-key"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/art-preview/poster", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc == "" {
		t.Error("cache-control header missing")
	}
	if rec.Body.String() != "preview-png" {
		t.Errorf("body = %q, want preview-png", rec.Body.String())
	}
}

func TestHandleArtPreviewRejectsUnknownPreference(t *testing.T) {
	cfg := &config.Config{JellyfinURL: "http://127.0.0.1:1", JellyfinAPIKey: "test-key"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/art-preview/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestDotStateStartupGrace(t *testing.T) {
	if got := dotState(true, false, time.Hour); got != "ok" {
		t.Errorf("connected = %q, want ok", got)
	}
	if got := dotState(false, true, time.Hour); got != "idle" {
		t.Errorf("intentionally disconnected = %q, want idle", got)
	}
	if got := dotState(false, true, time.Second); got != "idle" {
		t.Errorf("idle during grace = %q, want idle", got)
	}
	if got := dotState(false, false, time.Second); got != "warn" {
		t.Errorf("fresh boot = %q, want warn", got)
	}
	if got := dotState(false, false, startupGrace+time.Second); got != "bad" {
		t.Errorf("stale boot = %q, want bad", got)
	}
}

func TestDiscordLoginAttemptIsSingleUse(t *testing.T) {
	cfg := &config.Config{DiscordClientID: "app-id", DiscordRedirectURI: config.DefaultRedirectURI(":8097")}
	oauth := discord.NewOAuth(cfg, nil, slog.Default())
	handler := New(cfg, oauth, nil, nil, nil, nil, slog.Default()).Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/discord", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login status = %d, want 302", rec.Code)
	}
	response := rec.Result()
	defer response.Body.Close()
	location, err := response.Location()
	if err != nil {
		t.Fatal(err)
	}
	q := location.Query()
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "oauth_state" || cookies[0].Value == "" || q.Get("state") != cookies[0].Value {
		t.Fatal("login did not set the matching state cookie")
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatal("login did not send a PKCE challenge")
	}

	callback := "/auth/discord/callback?error=access_denied&state=" + url.QueryEscape(q.Get("state"))
	sendCallback := func(cookie *http.Cookie) string {
		req := httptest.NewRequest(http.MethodGet, callback, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("callback status = %d, want 400", rec.Code)
		}
		return rec.Body.String()
	}
	if body := sendCallback(&http.Cookie{Name: "oauth_state", Value: "different-state"}); !strings.Contains(body, "bad or missing state") {
		t.Errorf("mismatched callback: %q", body)
	}
	if body := sendCallback(cookies[0]); !strings.Contains(body, "access_denied") {
		t.Errorf("first valid callback: %q", body)
	}
	if body := sendCallback(cookies[0]); !strings.Contains(body, "bad or missing state") {
		t.Errorf("replayed callback: %q", body)
	}
}

func TestHandleConfigGetNeverSendsSecrets(t *testing.T) {
	cfg := &config.Config{
		DiscordClientSecret: "super-secret",
		JellyfinURL:         "http://jellyfin.example",
		JellyfinAPIKey:      "jelly-secret",
		ActivityName:        "Jellyfin",
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "super-secret") || strings.Contains(rec.Body.String(), "jelly-secret") {
		t.Errorf("secret value leaked in response: %s", rec.Body.String())
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.JellyfinAPIKey {
		t.Errorf("jellyfinApiKeySet = %v, want true", v.JellyfinAPIKey)
	}
	if v.ActivityName != "Jellyfin" {
		t.Errorf("activityName = %q, want Jellyfin", v.ActivityName)
	}
}

func TestHandleConfigGetServesDefaults(t *testing.T) {
	cfg := &config.Config{ListenAddr: ":8097"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Defaults.ActivityName != config.DefaultActivityName {
		t.Errorf("defaults.activityName = %q, want %q", v.Defaults.ActivityName, config.DefaultActivityName)
	}
	if v.Defaults.DiscordScopes != config.DefaultScopes {
		t.Errorf("defaults.discordScopes = %q, want %q", v.Defaults.DiscordScopes, config.DefaultScopes)
	}
	if v.Defaults.PollIntervalSeconds != config.DefaultPollIntervalSeconds {
		t.Errorf("defaults.pollIntervalSeconds = %d, want %d", v.Defaults.PollIntervalSeconds, config.DefaultPollIntervalSeconds)
	}
	if v.Defaults.DiscordRedirectURI != config.DefaultRedirectURI(":8097") {
		t.Errorf("defaults.discordRedirectUri = %q, want %q", v.Defaults.DiscordRedirectURI, config.DefaultRedirectURI(":8097"))
	}
}

// TestHandleConfigPostMerge checks that saving merges into stored settings and
// that blank fields leave existing overrides untouched.
func TestHandleConfigPostMerge(t *testing.T) {
	cfg := &config.Config{ActivityName: "Jellyfin"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// start with an existing override that the request won't mention
	start := prefs.Get()
	start.General.JellyfinURL = "http://old.example"
	if err := prefs.Set(start); err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 1)
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	srv.OnRestart(func() { restarted <- struct{}{} })

	body := `{"activityName":"Anime","jellyfinUrl":"http://new.example","jellyfinApiKey":""}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	got := prefs.Get().General
	if got.ActivityName != "Anime" {
		t.Errorf("activityName = %q, want Anime", got.ActivityName)
	}
	if got.JellyfinURL != "http://new.example" {
		t.Errorf("jellyfinUrl = %q, want http://new.example", got.JellyfinURL)
	}
	if got.JellyfinAPIKey != "" {
		t.Errorf("apiKey override = %q, want empty (blank keeps current)", got.JellyfinAPIKey)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Error("restart callback not fired after save")
	}
}

// TestHandleConfigPostBlankClears checks that blank activity name and username
// clear their stored overrides, since blank is a valid value for both (no
// global override / no user filter).
func TestHandleConfigPostBlankClears(t *testing.T) {
	cfg := &config.Config{ActivityName: "Jellyfin"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := prefs.Get()
	start.General.ActivityName = "poop"
	start.General.JellyfinUsername = "ethan"
	if err := prefs.Set(start); err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 1)
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	srv.OnRestart(func() { restarted <- struct{}{} })

	body := `{"activityName":"","jellyfinUsername":""}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got := prefs.Get().General
	if got.ActivityName != "" {
		t.Errorf("activityName = %q, want empty (blank clears)", got.ActivityName)
	}
	if got.JellyfinUsername != "" {
		t.Errorf("jellyfinUsername = %q, want empty (blank clears)", got.JellyfinUsername)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Error("restart callback not fired after save")
	}
}

// TestHandleConfigArtRelayRoundTrip checks the art relay backend is served to
// the ui (with its default) and merges into stored settings on save, rejecting
// anything the config validator does not know.
func TestHandleConfigArtRelayRoundTrip(t *testing.T) {
	cfg := &config.Config{ArtRelay: "litterbox"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restarted := make(chan struct{}, 1)
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	srv.OnRestart(func() { restarted <- struct{}{} })

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.ArtRelay != "litterbox" {
		t.Errorf("artRelay = %q, want litterbox", v.ArtRelay)
	}
	if v.Defaults.ArtRelay != config.DefaultArtRelay {
		t.Errorf("defaults.artRelay = %q, want %q", v.Defaults.ArtRelay, config.DefaultArtRelay)
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(`{"artRelay":"off"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got := prefs.Get().General
	if got.ArtRelay == nil || *got.ArtRelay != "off" {
		t.Errorf("stored art_relay = %v, want \"off\"", got.ArtRelay)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Error("restart callback not fired after save")
	}

	// an unknown backend is refused and leaves settings untouched
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(`{"artRelay":"catbox"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for an unknown backend", rec.Code)
	}
	got = prefs.Get().General
	if got.ArtRelay == nil || *got.ArtRelay != "off" {
		t.Errorf("stored art_relay = %v, want \"off\" (invalid save must not touch it)", got.ArtRelay)
	}
}

// TestHandleSettingsSavesNamesLive checks that per-source name overrides are
// persisted and applied to the running config, that a name-only save leaves
// the stored artwork preference alone, and that blank names keep the current.
func TestHandleSettingsSavesNamesLive(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL:           "http://127.0.0.1:1",
		JellyfinAPIKey:        "test-key",
		JellyfinWatchingName:  "Jellyfin",
		JellyfinListeningName: "Jellyfin",
	}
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
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	body := `{"artPreference":"banner","jellyfinWatchingName":"Anime"}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if cfg.JellyfinWatchingName != "Anime" {
		t.Errorf("live watching name = %q, want Anime", cfg.JellyfinWatchingName)
	}
	got := prefs.Get()
	if got.ArtPreference != "banner" || got.General.JellyfinWatchingName != "Anime" {
		t.Errorf("stored = %+v, want banner + Anime", got)
	}

	// name-only save: art pref must survive, unmentioned names stay put
	body = `{"jellyfinListeningName":"Tunes"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got = prefs.Get()
	if got.ArtPreference != "banner" {
		t.Errorf("artPreference = %q, want banner (untouched)", got.ArtPreference)
	}
	if cfg.JellyfinListeningName != "Tunes" {
		t.Errorf("live listening name = %q, want Tunes", cfg.JellyfinListeningName)
	}
	if cfg.JellyfinWatchingName != "Anime" {
		t.Errorf("watching name = %q, want untouched Anime", cfg.JellyfinWatchingName)
	}
}

// TestHandleSettingsPresenceTogglesLive checks that the presence toggles are
// persisted and applied to the running config, including an explicit false,
// and that omitting them leaves the current values alone.
func TestHandleSettingsPresenceTogglesLive(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL:    "http://127.0.0.1:1",
		JellyfinAPIKey: "test-key",
		ShowProgress:   true,
		ShowPaused:     true,
	}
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
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	// turn both off
	body := `{"showProgress":false,"showPaused":false}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	showProgress, showPaused := cfg.Presence()
	if showProgress || showPaused {
		t.Errorf("live toggles = %v/%v, want false/false", showProgress, showPaused)
	}
	got := prefs.Get()
	if got.General.ShowProgress == nil || *got.General.ShowProgress {
		t.Errorf("stored showProgress = %v, want pointer to false", got.General.ShowProgress)
	}
	if got.General.ShowPaused == nil || *got.General.ShowPaused {
		t.Errorf("stored showPaused = %v, want pointer to false", got.General.ShowPaused)
	}

	// name-only save: toggles must survive untouched
	body = `{"jellyfinWatchingName":"Anime"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	showProgress, showPaused = cfg.Presence()
	if showProgress || showPaused {
		t.Errorf("live toggles = %v/%v, want still false/false", showProgress, showPaused)
	}
}

// TestHandleSettingsMasterSwitchLive checks that the master switch is
// persisted and applied to the running config, that flipping it off clears
// the presence right away, and that saves not mentioning it leave it alone.
func TestHandleSettingsMasterSwitchLive(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL:    "http://127.0.0.1:1",
		JellyfinAPIKey: "test-key",
		MasterEnabled:  true,
	}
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
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	// seed an activity: flipping the switch off has to clear it
	gw.SetActivity(&discord.Activity{Details: "something is playing"})

	// flip off
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"enabled":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if cfg.Enabled() {
		t.Error("live master switch = true, want false")
	}
	if gw.CurrentActivity() != nil {
		t.Error("presence survived the switch flip, want cleared")
	}
	var d viewData
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Enabled {
		t.Error("status enabled = true, want false")
	}
	got := prefs.Get()
	if got.General.Enabled == nil || *got.General.Enabled {
		t.Errorf("stored enabled = %v, want pointer to false", got.General.Enabled)
	}

	// a save that doesn't mention the switch leaves it alone
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"jellyfinWatchingName":"Anime"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if cfg.Enabled() {
		t.Error("unrelated save flipped the master switch, want still false")
	}
	got = prefs.Get()
	if got.General.Enabled == nil || *got.General.Enabled {
		t.Errorf("stored enabled = %v, want untouched pointer to false", got.General.Enabled)
	}

	// flip back on
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"enabled":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !cfg.Enabled() {
		t.Error("live master switch = false, want true")
	}
	got = prefs.Get()
	if got.General.Enabled == nil || !*got.General.Enabled {
		t.Errorf("stored enabled = %v, want pointer to true", got.General.Enabled)
	}
}

// TestHandleSettingsListenHoverLive checks that the listening hover preference
// is persisted, applied to the running config, validated, and left alone by
// saves that don't mention it.
func TestHandleSettingsListenHoverLive(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL:    "http://127.0.0.1:1",
		JellyfinAPIKey: "test-key",
		ListenHover:    "off",
	}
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
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	body := `{"listenHover":"album"}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := cfg.ListenHoverMode(); got != "album" {
		t.Errorf("live hover mode = %q, want album", got)
	}
	got := prefs.Get()
	if got.General.ListenHover == nil || *got.General.ListenHover != "album" {
		t.Errorf("stored listenHover = %v, want pointer to album", got.General.ListenHover)
	}

	// an unrelated save leaves the preference alone
	body = `{"jellyfinWatchingName":"Anime"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := cfg.ListenHoverMode(); got != "album" {
		t.Errorf("live hover mode = %q, want still album", got)
	}

	// unknown modes are rejected and change nothing
	body = `{"listenHover":"nope"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for an unknown mode", rec.Code)
	}
	if got := cfg.ListenHoverMode(); got != "album" {
		t.Errorf("live hover mode = %q, want untouched album after the rejected save", got)
	}
}

// TestHandleSettingsPresenceStatusLive checks that the presence status picker
// is persisted, applied to the running config, validated, and left alone by
// saves that don't mention it.
func TestHandleSettingsPresenceStatusLive(t *testing.T) {
	cfg := &config.Config{}
	cfg.SetPresenceStatus("online")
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
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	body := `{"presenceStatus":"dnd"}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := cfg.PresenceStatus(); got != "dnd" {
		t.Errorf("live presence status = %q, want dnd", got)
	}
	got := prefs.Get()
	if got.General.PresenceStatus == nil || *got.General.PresenceStatus != "dnd" {
		t.Errorf("stored presenceStatus = %v, want pointer to dnd", got.General.PresenceStatus)
	}

	// an unrelated save leaves the status alone
	body = `{"jellyfinWatchingName":"Anime"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := cfg.PresenceStatus(); got != "dnd" {
		t.Errorf("live presence status = %q, want still dnd", got)
	}

	// unknown statuses are rejected and change nothing
	body = `{"presenceStatus":"offline"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for an unknown status", rec.Code)
	}
	if got := cfg.PresenceStatus(); got != "dnd" {
		t.Errorf("live presence status = %q, want untouched dnd after the rejected save", got)
	}
}

func TestSaveSettingsUpdatesPlaybackPreviewBeforeNextPoll(t *testing.T) {
	var sessions atomic.Int32
	jellyfin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			sessions.Add(1)
			_, _ = w.Write([]byte(`[{
				"Id":"player","PlayState":{"IsPaused":true},"NowPlayingItem":{
					"Id":"track","Type":"Audio","Name":"Track","Album":"Album",
					"Artists":["Artist"],"ArtistItems":[{"Id":"artist"}]
				}
			}]`))
		case "/Items/artist/Images/Primary":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jellyfin.Close()
	cfg := &config.Config{
		JellyfinURL: jellyfin.URL, JellyfinListeningName: "Jellyfin",
		ShowPaused: true, ShowProgress: true, ListenArt: "album",
		MasterEnabled: true,
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := tokens.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.Default()
	oauth := discord.NewOAuth(cfg, store, log)
	gw := discord.NewGateway(oauth, "client-id", false, log)
	gw.SetActivity(&discord.Activity{Name: "old presence", Details: "old title"})
	jelly := sources.NewJellyfin(cfg, log)
	if _, err := jelly.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	handler := New(cfg, oauth, gw, jelly, sources.NewPlex(cfg, log), prefs, log).Handler()
	save := func(body string) *activityPreview {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("save status = %d: %s", rec.Code, rec.Body)
		}
		var status viewData
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		return status.Activity
	}

	a := save(`{"jellyfinListeningName":"Music","listenDetailsFormat":"{artists}: {title}","listenStateFormat":"{artists}","listenArt":"artist","listenHover":"album","showProgress":false}`)
	if a == nil || a.Heading != "Listening to Music" || a.Details != "Artist: Track (paused)" ||
		a.State != "Artist" || a.CoverText != "Album" || a.Timestamps != nil ||
		a.CoverURL != jellyfin.URL+"/Items/artist/Images/Primary?maxWidth=512" {
		t.Errorf("preview after save = %+v", a)
	}
	if a := save(`{"showPaused":false}`); a != nil {
		t.Errorf("hidden paused activity = %+v, want no preview", a)
	}
	if got := sessions.Load(); got != 1 {
		t.Errorf("Jellyfin session requests = %d, want only the initial poll", got)
	}
}

// TestGeneralSettingsApply mirrors Load's url trimming and skips empty fields.
func TestGeneralSettingsApply(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL:  "http://env.example/",
		ActivityName: "Jellyfin",
		ShowProgress: true,
		ShowPaused:   true,
	}
	g := settings.GeneralSettings{
		JellyfinURL: "http://ui.example/",
		ShowPaused:  ptr(false),
		ListenHover: ptr("title"),
	}
	g.Apply(cfg)
	if cfg.JellyfinURL != "http://ui.example" {
		t.Errorf("jellyfinURL = %q, want trailing slash trimmed", cfg.JellyfinURL)
	}
	if cfg.ActivityName != "Jellyfin" {
		t.Errorf("activityName = %q, want untouched Jellyfin", cfg.ActivityName)
	}
	if !cfg.ShowProgress {
		t.Errorf("showProgress = %v, want untouched true (nil setting)", cfg.ShowProgress)
	}
	if cfg.ShowPaused {
		t.Errorf("showPaused = %v, want false from stored setting", cfg.ShowPaused)
	}
	if cfg.ListenHover != "title" {
		t.Errorf("listenHover = %q, want title from stored setting", cfg.ListenHover)
	}
}

func ptr[T any](v T) *T { return &v }

// plexServer serves the two endpoints the plex art endpoint needs: the
// metadata xml pointing at a thumb, and the thumb itself.
func plexServer(t *testing.T, thumb []byte) *httptest.Server {
	t.Helper()
	plex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/library/metadata/42":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<MediaContainer><Video thumb="/library/arts/42.png"/></MediaContainer>`))
		case "/library/arts/42.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(thumb)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(plex.Close)
	return plex
}

func TestHandlePlexArtFetchesPaddedPng(t *testing.T) {
	var src bytes.Buffer
	wide := image.NewRGBA(image.Rect(0, 0, 200, 50))
	for x := range 200 {
		for y := range 50 {
			wide.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	if err := png.Encode(&src, wide); err != nil {
		t.Fatal(err)
	}
	plex := plexServer(t, src.Bytes())

	cfg := &config.Config{PlexURL: plex.URL, PlexToken: "test-token"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/art/plex/42", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
	img, _, err := image.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode padded png: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 1024 || b.Dy() != 1024 {
		t.Errorf("padded bounds = %dx%d, want 1024x1024", b.Dx(), b.Dy())
	}
	if c := img.At(0, 0); color.NRGBAModel.Convert(c).(color.NRGBA).A != 0 {
		t.Errorf("corner alpha != 0 (want transparent padding)")
	}
}

func TestHandlePlexArtRejectsBadIDs(t *testing.T) {
	cfg := &config.Config{PlexURL: "http://127.0.0.1:1", PlexToken: "test-token"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	for _, id := range []string{"abc!", "%2e%2e", "1/2/3", "12345678901234567890123456789012345678901234567890123456789012345"} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/art/plex/"+id, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("id %q: status = %d, want 404", id, rec.Code)
		}
	}
}

// TestHandleConfigGetPlex checks that the plex url is served, the plex token
// is only ever reported as set, and the token value never leaks.
func TestHandleConfigGetPlex(t *testing.T) {
	cfg := &config.Config{
		PlexURL:   "http://plex.example",
		PlexToken: "plex-secret",
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "plex-secret") {
		t.Errorf("plex token leaked in response: %s", rec.Body.String())
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.PlexToken {
		t.Errorf("plexTokenSet = %v, want true", v.PlexToken)
	}
	if v.PlexURL != "http://plex.example" {
		t.Errorf("plexUrl = %q, want http://plex.example", v.PlexURL)
	}
}

// TestHandleConfigPostPlexMerge checks that plex fields merge like the others:
// url/token set on save, blank token keeps the stored one, blank username
// clears the filter.
func TestHandleConfigPostPlexMerge(t *testing.T) {
	cfg := &config.Config{}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := prefs.Get()
	start.General.PlexToken = "old-token"
	start.General.PlexUsername = "ethan"
	if err := prefs.Set(start); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	body := `{"plexUrl":"http://plex.new","plexToken":"","plexUsername":""}`
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got := prefs.Get().General
	if got.PlexURL != "http://plex.new" {
		t.Errorf("plexUrl = %q, want http://plex.new", got.PlexURL)
	}
	if got.PlexToken != "old-token" {
		t.Errorf("plexToken = %q, want old-token (blank keeps current)", got.PlexToken)
	}
	if got.PlexUsername != "" {
		t.Errorf("plexUsername = %q, want empty (blank clears)", got.PlexUsername)
	}
}

// TestHandleConfigPlexMultiURL covers the comma-separated server list: get
// joins every configured url, post splits it back into the list.
func TestHandleConfigPlexMultiURL(t *testing.T) {
	cfg := &config.Config{
		PlexURL:   "http://a.example",
		PlexURLs:  []string{"http://a.example", "http://b.example"},
		PlexToken: "plex-secret",
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.PlexURL != "http://a.example, http://b.example" {
		t.Errorf("plexUrl = %q, want the joined server list", v.PlexURL)
	}

	body := `{"plexUrl":"http://c.example, http://d.example"}`
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/config", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	got := prefs.Get().General
	if len(got.PlexURLs) != 2 || got.PlexURLs[0] != "http://c.example" || got.PlexURLs[1] != "http://d.example" {
		t.Errorf("plexUrls = %v, want [http://c.example http://d.example]", got.PlexURLs)
	}
	if got.PlexURL != "http://c.example" {
		t.Errorf("plexUrl = %q, want the first entry", got.PlexURL)
	}
}

// TestStatusPreviewUsesPlex checks the status endpoint previews plex playback
// with the plex watching name when jellyfin has nothing playing.
func TestStatusPreviewUsesPlex(t *testing.T) {
	plex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<MediaContainer size="1">
			<Video ratingKey="42" type="movie" title="Big Buck Bunny" duration="60000" viewOffset="15000" year="2008" thumb="/library/arts/42.png">
				<User title="ethan"/>
				<Player state="playing"/>
			</Video>
		</MediaContainer>`))
	}))
	defer plex.Close()

	cfg := &config.Config{
		PlexURL:            plex.URL,
		PlexToken:          "test-token",
		PlexWatchingName:   "Plex",
		ShowProgress:       true,
		ShowPaused:         true,
		WatchDetailsFormat: "",
		MasterEnabled:      true,
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := tokens.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.Default()
	oauth := discord.NewOAuth(cfg, store, log)
	gw := discord.NewGateway(oauth, "client-id", false, log)
	src := sources.NewPlex(cfg, log)
	if _, err := src.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, oauth, gw, sources.NewJellyfin(cfg, log), src, prefs, log)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var d viewData
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Activity == nil {
		t.Fatal("no activity preview, want the plex movie")
	}
	if d.Activity.Heading != "Watching Plex" {
		t.Errorf("heading = %q, want Watching Plex", d.Activity.Heading)
	}
	if d.Activity.Details != "Big Buck Bunny" {
		t.Errorf("details = %q, want Big Buck Bunny", d.Activity.Details)
	}
	if d.Activity.CoverURL == "" {
		t.Error("cover url missing, want the plex artwork url")
	}
}

// TestPlaybackPrioritySettingsSave checks the reorderable priority list: a
// valid order hot-applies and persists, invalid orders are rejected without
// touching the running config, and an omitted field keeps the current order.
func TestPlaybackPrioritySettingsSave(t *testing.T) {
	cfg := &config.Config{
		JellyfinURL: "http://jellyfin.example", JellyfinAPIKey: "key",
		PlaybackPriority: config.DefaultPlaybackPriority(),
	}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := tokens.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.Default()
	oauth := discord.NewOAuth(cfg, store, log)
	gw := discord.NewGateway(oauth, "client-id", false, log)
	jelly := sources.NewJellyfin(cfg, log)
	srv := New(cfg, oauth, gw, jelly, sources.NewPlex(cfg, log), prefs, log)

	order := []string{"plex_watch", "jellyfin_watch", "plex_listen", "jellyfin_listen"}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings",
		strings.NewReader(`{"playbackPriority":["plex_watch","jellyfin_watch","plex_listen","jellyfin_listen"]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if got := cfg.PlaybackPriorityList(); !slices.Equal(got, order) {
		t.Errorf("cfg priority = %v, want %v", got, order)
	}
	if stored := prefs.Get().General.PlaybackPriority; !slices.Equal(stored, order) {
		t.Errorf("stored priority = %v, want %v", stored, order)
	}

	for _, body := range []string{
		`{"playbackPriority":["jellyfin_watch"]}`,
		`{"playbackPriority":["jellyfin_watch","jellyfin_listen","plex_watch","plex_watch"]}`,
		`{"playbackPriority":["jellyfin_watch","jellyfin_listen","plex_watch","sonarr"]}`,
	} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("save %s: status = %d, want 400", body, rec.Code)
		}
	}
	if got := cfg.PlaybackPriorityList(); !slices.Equal(got, order) {
		t.Errorf("cfg priority = %v after rejected saves, want %v", got, order)
	}

	// an omitted field keeps the current order
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"showProgress":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if got := cfg.PlaybackPriorityList(); !slices.Equal(got, order) {
		t.Errorf("cfg priority = %v after unrelated save, want %v", got, order)
	}
}

// TestHandleConfigGetServesPlaybackPriority checks the general settings view
// ships the current order plus the shipped default for the reset path.
func TestHandleConfigGetServesPlaybackPriority(t *testing.T) {
	cfg := &config.Config{ListenAddr: ":8097"}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v configView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.PlaybackPriority, config.DefaultPlaybackPriority()) {
		t.Errorf("playbackPriority = %v, want the shipped default", v.PlaybackPriority)
	}
	if !slices.Equal(v.Defaults.PlaybackPriority, config.DefaultPlaybackPriority()) {
		t.Errorf("defaults.playbackPriority = %v, want the shipped default", v.Defaults.PlaybackPriority)
	}
}

// TestStatusJellyfinMultiUser checks the flag behind the "please fix" aside:
// it is set when the jellyfin server lists more than one user and no username
// is pinned, and stays clear once a username is pinned or the server has a
// single user.
func TestStatusJellyfinMultiUser(t *testing.T) {
	statusFor := func(t *testing.T, cfg *config.Config, usersJSON string) (viewData, int) {
		t.Helper()
		var userCalls int
		jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sessions":
				w.Write([]byte("[]"))
			case "/Users":
				userCalls++
				w.Write([]byte(usersJSON))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(jf.Close)
		cfg.JellyfinURL = jf.URL
		cfg.JellyfinAPIKey = "key"
		prefs, err := settings.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		store, err := tokens.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		log := slog.Default()
		oauth := discord.NewOAuth(cfg, store, log)
		gw := discord.NewGateway(oauth, "client-id", false, log)
		jelly := sources.NewJellyfin(cfg, log)
		// one poll marks jellyfin healthy, which the flag depends on
		if _, err := jelly.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		srv := New(cfg, oauth, gw, jelly, sources.NewPlex(cfg, log), prefs, log)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var d viewData
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		return d, userCalls
	}

	// two users listed, none pinned: the fix item shows
	d, calls := statusFor(t, &config.Config{}, `[{"Name":"ethan"},{"Name":"mom"}]`)
	if !d.JellyfinMultiUser {
		t.Error("jellyfinMultiUser = false, want true when two users are listed")
	}
	if calls != 1 {
		t.Errorf("user fetches = %d, want 1", calls)
	}

	// pinning a username resolves the issue even with two users still
	// listed, and the user list is not fetched at all
	d, calls = statusFor(t, &config.Config{JellyfinUsername: "ethan"}, `[{"Name":"ethan"},{"Name":"mom"}]`)
	if d.JellyfinMultiUser {
		t.Error("jellyfinMultiUser = true after pinning a username, want false")
	}
	if calls != 0 {
		t.Errorf("user fetches = %d, want 0 when a username is pinned", calls)
	}

	// a single-user server never triggers it
	d, _ = statusFor(t, &config.Config{}, `[{"Name":"ethan"}]`)
	if d.JellyfinMultiUser {
		t.Error("jellyfinMultiUser = true for a single-user server, want false")
	}
}

// TestIndexFixCards checks which "please fix" cards the index page renders
// for different setup states. The cards are computed inside the template, so
// this also catches template errors on the first render.
func TestIndexFixCards(t *testing.T) {
	// renderFor builds a server for cfg, optionally with a linked discord
	// account and a jellyfin poll, and returns the rendered index page
	renderFor := func(t *testing.T, cfg *config.Config, linked, poll bool) string {
		t.Helper()
		prefs, err := settings.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		store, err := tokens.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if linked {
			err = store.Set(&tokens.StoredToken{
				AccessToken: "tok",
				User:        tokens.User{ID: "1234", Username: "ethxn", GlobalName: "ethxn"},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		log := slog.Default()
		oauth := discord.NewOAuth(cfg, store, log)
		gw := discord.NewGateway(oauth, "client-id", false, log)
		jelly := sources.NewJellyfin(cfg, log)
		if poll {
			if _, err := jelly.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		srv := New(cfg, oauth, gw, jelly, sources.NewPlex(cfg, log), prefs, log)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		return rec.Body.String()
	}

	// hidden reports whether the element with the given id was rendered with
	// the hidden attribute
	hidden := func(body, id string) bool {
		return strings.Contains(body, `id="`+id+`" hidden`)
	}

	// fresh install: nothing linked and nothing configured, so only the
	// link and server cards show
	body := renderFor(t, &config.Config{}, false, false)
	if hidden(body, "fix-discord") || hidden(body, "fix-connect-server") {
		t.Error("fresh install should show the discord and server cards")
	}
	if !hidden(body, "fix-jf-api-key") || !hidden(body, "fix-test-presence") || !hidden(body, "fix-jf-users") {
		t.Error("fresh install should hide the api key, test and users cards")
	}
	if hidden(body, "fixes-aside") {
		t.Error("fresh install should show the aside")
	}
	// the device sign in is the primary path, the pkce redirect stays as a
	// fallback under it
	if !strings.Contains(body, `id="device-start"`) || !strings.Contains(body, `id="device-fallback-details"`) {
		t.Error("fresh install should offer the device sign in with the pkce fallback")
	}

	// linked but still no server: the discord card clears and the aside
	// stays for the server card
	body = renderFor(t, &config.Config{}, true, false)
	if !hidden(body, "fix-discord") {
		t.Error("linking should hide the discord card")
	}
	if hidden(body, "fix-connect-server") || hidden(body, "fixes-aside") {
		t.Error("linked with no server should keep the server card and the aside")
	}
	if strings.Contains(body, `id="device-start"`) {
		t.Error("linked install should not offer the device sign in")
	}
	if !hidden(body, "fix-test-presence") {
		t.Error("the test card needs a configured server, want it hidden")
	}

	// jellyfin url without an api key: the api key card takes over from the
	// server card
	cfg := &config.Config{JellyfinURL: "http://jellyfin.invalid", JellyfinUsername: "ethxn", MasterEnabled: true}
	body = renderFor(t, cfg, true, false)
	if !hidden(body, "fix-connect-server") {
		t.Error("a configured url should hide the server card")
	}
	if hidden(body, "fix-jf-api-key") {
		t.Error("a url without an api key should show the api key card")
	}
	if !hidden(body, "fix-test-presence") {
		t.Error("an api key is required before the test card shows")
	}

	// fully set up and linked with nothing playing: the test card is the
	// only one left
	cfg.JellyfinAPIKey = "key"
	body = renderFor(t, cfg, true, false)
	if !hidden(body, "fix-jf-api-key") {
		t.Error("a set api key should hide the api key card")
	}
	if hidden(body, "fix-test-presence") {
		t.Error("a linked setup with nothing playing should show the test card")
	}

	// multi-user jellyfin with nothing playing: the username card takes
	// priority and the test card waits, since "everything is set up" would
	// be a lie while the username is still unpinned
	muJf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			_, _ = w.Write([]byte("[]"))
		case "/Users":
			_, _ = w.Write([]byte(`[{"Name":"ethxn"},{"Name":"mom"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(muJf.Close)
	muCfg := &config.Config{JellyfinURL: muJf.URL, JellyfinAPIKey: "key", MasterEnabled: true}
	body = renderFor(t, muCfg, true, true)
	if hidden(body, "fix-jf-users") {
		t.Error("a multi-user server should show the username card")
	}
	if !hidden(body, "fix-test-presence") {
		t.Error("the test card should wait while the username card is open")
	}
	if hidden(body, "fixes-aside") {
		t.Error("the aside should stay for the username card")
	}

	// pinning the username clears the users card and the test card becomes
	// the only one left
	muCfg.JellyfinUsername = "ethxn"
	body = renderFor(t, muCfg, true, true)
	if !hidden(body, "fix-jf-users") {
		t.Error("pinning the username should hide the users card")
	}
	if hidden(body, "fix-test-presence") {
		t.Error("with everything else resolved the test card should show")
	}

	// everything resolved: something is playing, so no cards are left and
	// the aside leaves the layout
	playing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			_, _ = w.Write([]byte(`[{
				"Id":"player","UserName":"ethxn","PlayState":{"IsPaused":false},"NowPlayingItem":{
					"Id":"track","Type":"Audio","Name":"Track","Album":"Album",
					"Artists":["Artist"],"ArtistItems":[{"Id":"artist"}]
				}
			}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(playing.Close)
	cfg.JellyfinURL = playing.URL
	body = renderFor(t, cfg, true, true)
	if !hidden(body, "fix-test-presence") || !hidden(body, "fixes-aside") {
		t.Error("playing activity should clear the test card and the aside")
	}
}
