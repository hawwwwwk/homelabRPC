package sources

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/artrelay"
	"github.com/hawwwwwk/homelabRPC/internal/config"
)

// newTestPlex builds a source with the art relay disabled. tests that exercise
// relaying build their own with a fake host.
func newTestPlex(cfg *config.Config) *PlexSource {
	s := NewPlex(cfg, slog.Default())
	s.relay = nil
	return s
}

// plexXML builds a minimal /status/sessions response for the timing tests.
func plexXML(viewOffset int64, state string) string {
	return `<MediaContainer size="1"><Video ratingKey="ep" type="episode" title="The Pilot" duration="8520000" viewOffset="` +
		strconv.FormatInt(viewOffset, 10) + `"><Player state="` + state + `"/></Video></MediaContainer>`
}

func TestPlexPollPlaybackTiming(t *testing.T) {
	samples := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(<-samples))
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	feed := func(t *testing.T, xml string) *NowPlaying {
		t.Helper()
		samples <- xml
		np, err := source.Poll(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return np
	}

	// playing: start re-anchored to (poll time - 60s)
	samples <- plexXML(60_000, "playing")
	t0 := time.Now()
	np, err := source.Poll(t.Context())
	t1 := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	if np == nil {
		t.Fatal("expected a now playing item")
	}
	firstStart := np.Start
	if firstStart.IsZero() || firstStart.Before(t0.Add(-60*time.Second)) || firstStart.After(t1.Add(-60*time.Second)) {
		t.Errorf("start = %v, want within [%v, %v]", firstStart, t0.Add(-60*time.Second), t1.Add(-60*time.Second))
	}
	if np.Duration != 8520*time.Second || np.Paused || np.Source != "plex" {
		t.Errorf("got duration=%v paused=%t source=%q, want 2h22m false plex", np.Duration, np.Paused, np.Source)
	}

	// same position a moment later: the timer must not move
	if np = feed(t, plexXML(60_000, "playing")); !np.Start.Equal(firstStart) {
		t.Errorf("start = %v, want unchanged %v", np.Start, firstStart)
	}

	// paused: the timer drops entirely
	if np = feed(t, plexXML(60_000, "paused")); !np.Start.IsZero() || !np.Paused {
		t.Errorf("paused poll: start=%v paused=%t, want zero start, paused", np.Start, np.Paused)
	}

	// resumed after the pause: re-anchored to (poll time - 61s)
	samples <- plexXML(61_000, "playing")
	t0 = time.Now()
	np, err = source.Poll(t.Context())
	t1 = time.Now()
	if err != nil {
		t.Fatal(err)
	}
	if np.Start.IsZero() || np.Start.Before(t0.Add(-61*time.Second)) || np.Start.After(t1.Add(-61*time.Second)) {
		t.Errorf("resumed start = %v, want within [%v, %v]", np.Start, t0.Add(-61*time.Second), t1.Add(-61*time.Second))
	}

	// a 60s seek jumps the anchor past the 2s reporting-lag threshold
	if np = feed(t, plexXML(121_000, "playing")); np.Start.IsZero() {
		t.Error("seeked start is zero, want re-anchored")
	}
}

const episodeXML = `<MediaContainer size="1">
  <Video ratingKey="12" type="episode" title="The Pilot" grandparentTitle="Some Show"
         grandparentRatingKey="10" grandparentThumb="/library/series/10/poster.jpg"
         parentIndex="1" index="2" year="2024" duration="1320000" viewOffset="60000"
         thumb="/library/episode/12/thumb.jpg">
    <User id="1" title="iris"/>
    <Player state="playing"/>
  </Video>
</MediaContainer>`

func TestPlexPollEpisodeMapping(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(episodeXML))
	}))
	defer server.Close()
	source := newTestPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"})

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil {
		t.Fatal("expected a now playing item")
	}
	if np.Source != "plex" || np.ItemID != "12" || np.MediaType != "Episode" {
		t.Errorf("got source=%q id=%q type=%q, want plex 12 Episode", np.Source, np.ItemID, np.MediaType)
	}
	if np.Title != "Some Show" {
		t.Errorf("title = %q, want the series name", np.Title)
	}
	if np.State != "S1E2 | The Pilot" {
		t.Errorf("state = %q, want S1E2 | The Pilot", np.State)
	}
	if np.Season != 1 || np.EpisodeNum != 2 || np.EpisodeName != "The Pilot" || np.Year != 2024 {
		t.Errorf("got season=%d ep=%d name=%q year=%d, want 1 2 The Pilot 2024", np.Season, np.EpisodeNum, np.EpisodeName, np.Year)
	}
	// the series name must not leak into the music template fields
	if np.Artists != "" || np.Album != "" {
		t.Errorf("got artists=%q album=%q, want empty on episodes", np.Artists, np.Album)
	}
	if np.Duration != 22*time.Minute {
		t.Errorf("duration = %v, want 22m", np.Duration)
	}
}

func TestPlexPollTrackMapping(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<MediaContainer size="1">
  <Track ratingKey="77" type="track" title="Some Track" grandparentTitle="Artist Name"
         parentTitle="Album Name" index="3" duration="210000" viewOffset="1000">
    <User title="iris"/>
    <Player state="playing"/>
  </Track>
</MediaContainer>`))
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil {
		t.Fatal("expected a now playing item")
	}
	if np.MediaType != "Audio" || np.Title != "Some Track" {
		t.Errorf("got type=%q title=%q, want Audio Some Track", np.MediaType, np.Title)
	}
	if np.Artists != "Artist Name" || np.Album != "Album Name" {
		t.Errorf("got artists=%q album=%q, want Artist Name / Album Name", np.Artists, np.Album)
	}
	if np.State != "Artist Name | Album Name" {
		t.Errorf("state = %q, want Artist Name | Album Name", np.State)
	}
}

func TestPlexPollMovieYearFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<MediaContainer size="1">
  <Video ratingKey="5" type="movie" title="Big Buck Bunny" originallyAvailableAt="2008-04-06"
         duration="596000" viewOffset="0"><Player state="playing"/></Video>
</MediaContainer>`))
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil {
		t.Fatal("expected a now playing item")
	}
	if np.MediaType != "Movie" || np.Year != 2008 || np.State != "" {
		t.Errorf("got type=%q year=%d state=%q, want Movie 2008 empty state", np.MediaType, np.Year, np.State)
	}
}

// TestPlexPollUsernameFilter checks the PLEX_USERNAME filter against the
// session's User title subelement.
func TestPlexPollUsernameFilter(t *testing.T) {
	cases := []struct {
		name     string
		filter   string
		filtered bool // filter configured, session belongs to someone else
	}{
		{"match", "someone", false},
		{"mismatch", "iris", true},
		{"no filter", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`<MediaContainer>
  <Video ratingKey="1" type="movie" title="M"><User title="someone"/><Player state="playing"/></Video>
</MediaContainer>`))
			}))
			defer server.Close()
			cfg := &config.Config{PlexURL: server.URL, PlexToken: "test-token", PlexUsername: c.filter}
			source := NewPlex(cfg, slog.Default())
			np, err := source.Poll(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if c.filtered && np != nil {
				t.Errorf("got np=%+v, want nil (filtered out)", np)
			}
			if !c.filtered && np == nil {
				t.Error("got nil, want a now playing item")
			}
		})
	}
}

// TestPlexPollPrefersPlayingSession checks that a paused session does not win
// over an actively playing one.
func TestPlexPollPrefersPlayingSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<MediaContainer>
  <Video ratingKey="1" type="movie" title="Paused One"><Player state="paused"/></Video>
  <Video ratingKey="2" type="movie" title="Active One"><Player state="playing"/></Video>
</MediaContainer>`))
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil || np.Title != "Active One" {
		t.Errorf("got %v, want the playing session", np)
	}
}

// multiPlexServer answers /status/sessions with the given xml, anything else
// 404s.
func multiPlexServer(t *testing.T, xml string) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(xml))
	}))
	t.Cleanup(up.Close)
	return up
}

func playingXML(ratingKey, title string) string {
	return `<MediaContainer size="1"><Video ratingKey="` + ratingKey + `" type="movie" title="` + title +
		`" duration="3600000" viewOffset="60000" thumb="/library/metadata/` + ratingKey + `/thumb.jpg">` +
		`<Player state="playing"/></Video></MediaContainer>`
}

func pausedXML(ratingKey, title string) string {
	return `<MediaContainer size="1"><Video ratingKey="` + ratingKey + `" type="movie" title="` + title +
		`" duration="3600000" viewOffset="60000"><Player state="paused"/></Video></MediaContainer>`
}

// TestPlexPollMultiServerWinner covers the battle: server one is paused, server
// two is actively playing, the playing session wins.
func TestPlexPollMultiServerWinner(t *testing.T) {
	a := multiPlexServer(t, pausedXML("1", "Paused One"))
	b := multiPlexServer(t, playingXML("2", "Active Two"))
	cfg := &config.Config{PlexURLs: []string{a.URL, b.URL}, PlexToken: "test-token"}
	source := newTestPlex(cfg)

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil || np.Title != "Active Two" || np.ItemID != "2" {
		t.Errorf("got %v, want the playing session from server two", np)
	}
	if !source.Healthy() {
		t.Error("healthy = false, want true with a live server")
	}
}

// TestPlexPollMultiServerTieByOrder covers the no-priority tie-break: two
// playing sessions and the earlier server in config order wins.
func TestPlexPollMultiServerTieByOrder(t *testing.T) {
	a := multiPlexServer(t, playingXML("1", "First Server"))
	b := multiPlexServer(t, playingXML("2", "Second Server"))
	cfg := &config.Config{PlexURLs: []string{a.URL, b.URL}, PlexToken: "test-token"}
	source := newTestPlex(cfg)

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil || np.Title != "First Server" {
		t.Errorf("got %v, want the earlier server's session on a tie", np)
	}
}

// TestPlexPollMultiServerDeadServerIgnored: one url errors, the other answers,
// the live one wins and the source stays healthy.
func TestPlexPollMultiServerDeadServerIgnored(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead.Close()
	b := multiPlexServer(t, playingXML("2", "Active Two"))
	cfg := &config.Config{PlexURLs: []string{dead.URL, b.URL}, PlexToken: "test-token"}
	source := newTestPlex(cfg)

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil || np.Title != "Active Two" {
		t.Errorf("got %v, want the live server's session", np)
	}
	if !source.Healthy() {
		t.Error("healthy = false, want true while one server answers")
	}
}

// TestPlexPollMultiServerAllDown: every url fails, poll reports the error and
// the source goes unhealthy.
func TestPlexPollMultiServerAllDown(t *testing.T) {
	dead1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer dead1.Close()
	dead2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer dead2.Close()
	cfg := &config.Config{PlexURLs: []string{dead1.URL, dead2.URL}, PlexToken: "test-token"}
	source := newTestPlex(cfg)

	if _, err := source.Poll(t.Context()); err == nil {
		t.Error("poll succeeded, want an error when every server fails")
	}
	if source.Healthy() {
		t.Error("healthy = true, want false when every server fails")
	}
}

// TestPlexPollMultiServerArtworkBase: the artwork url resolves against the
// winning server, not the first configured one.
func TestPlexPollMultiServerArtworkBase(t *testing.T) {
	a := multiPlexServer(t, pausedXML("1", "Paused One"))
	b := multiPlexServer(t, playingXML("2", "Active Two"))
	cfg := &config.Config{PlexURLs: []string{a.URL, b.URL}, PlexToken: "test-token"}
	source := newTestPlex(cfg)

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := b.URL + "/library/metadata/2/thumb.jpg?X-Plex-Token=test-token"
	if np.ImageURL != want {
		t.Errorf("image URL = %q, want %q", np.ImageURL, want)
	}
}

// TestPlexArtworkURLs covers both artwork shapes: with PublicArtURL the image
// goes through the padding endpoint (episodes use the series poster), without
// it the plex url carries the token in the query string.
func TestPlexArtworkURLs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(episodeXML))
	}))
	defer server.Close()

	t.Run("padded endpoint", func(t *testing.T) {
		cfg := &config.Config{PlexURL: server.URL, PlexToken: "test-token", PublicArtURL: "http://pad.example"}
		source := NewPlex(cfg, slog.Default())
		np, err := source.Poll(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// episodes point at the series, not the episode itself
		if want := "http://pad.example/art/plex/10"; np.ImageURL != want {
			t.Errorf("image URL = %q, want %q", np.ImageURL, want)
		}
	})

	t.Run("direct url with token", func(t *testing.T) {
		cfg := &config.Config{PlexURL: server.URL, PlexToken: "test-token"}
		source := newTestPlex(cfg)
		np, err := source.Poll(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := server.URL + "/library/series/10/poster.jpg?X-Plex-Token=test-token"
		if np.ImageURL != want {
			t.Errorf("image URL = %q, want %q", np.ImageURL, want)
		}
	})
}

// TestPlexArtworkRelay covers the lan-only fallback: plex on a private address
// is unreachable for discord, so its artwork bytes get relayed to a public
// temp host and that url goes into the presence instead. The relay result is
// cached, so steady-state polling does not re-upload.
func TestPlexArtworkRelay(t *testing.T) {
	var relayUploads int
	const relayURL = "https://relay.test/f/cover.png"
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayUploads++
		w.Write([]byte(relayURL))
	}))
	defer relaySrv.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status/sessions":
			w.Write([]byte(`<MediaContainer><Video ratingKey="5" type="movie" title="M" thumb="/library/items/5/poster.jpg"><Player state="playing"/></Video></MediaContainer>`))
		case "/library/items/5/poster.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte("fake-image-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := &config.Config{PlexURL: server.URL, PlexToken: "test-token"}
	source := NewPlex(cfg, slog.Default())
	source.relay = artrelay.New(relaySrv.URL, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np.ImageURL != relayURL {
		t.Errorf("image URL = %q, want the relayed url %q", np.ImageURL, relayURL)
	}

	// the next poll must be served from the relay cache
	if np, err = source.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if np.ImageURL != relayURL {
		t.Errorf("cached image URL = %q, want the relayed url %q", np.ImageURL, relayURL)
	}
	if relayUploads != 1 {
		t.Errorf("relay uploads = %d, want 1", relayUploads)
	}
}

// TestPlexArtworkRelayFallback checks that a dead relay leaves the lan url in
// place rather than dropping the artwork entirely.
func TestPlexArtworkRelayFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<MediaContainer><Video ratingKey="5" type="movie" title="M" thumb="/library/items/5/poster.jpg"><Player state="playing"/></Video></MediaContainer>`))
	}))
	defer server.Close()
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer relaySrv.Close()

	cfg := &config.Config{PlexURL: server.URL, PlexToken: "test-token"}
	source := NewPlex(cfg, slog.Default())
	source.relay = artrelay.New(relaySrv.URL, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := server.URL + "/library/items/5/poster.jpg?X-Plex-Token=test-token"
	if np.ImageURL != want {
		t.Errorf("image URL = %q, want the lan fallback %q", np.ImageURL, want)
	}
}

func TestIsLanIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", true},
		{"10.0.0.5", true},
		{"172.16.5.5", true},
		{"192.168.1.50", true},
		{"169.254.1.1", true},
		{"100.64.0.1", true}, // tailscale cg-nat
		{"100.127.255.255", true},
		{"100.128.0.1", false}, // just past cg-nat
		{"8.8.8.8", false},
		{"::1", true},
		{"fe80::1", true},
		{"fd00::1", true}, // ula
		{"2001:4860:4860::8888", false},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("test bug: %q is not an ip", c.ip)
		}
		if got := isLanIP(ip); got != c.want {
			t.Errorf("isLanIP(%q) = %t, want %t", c.ip, got, c.want)
		}
	}
}

func TestPlexHostIsLan(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:32400", true},
		{"https://10-251-252-145.1c0306501d274de39dd4c2c7ebf959f9.plex.direct:32400", true},
		{"http://[fd00::1]:32400", true},
		// a public embedded ip is a direct wan connection, not lan only
		{"https://76-20-48-16.1c0306501d274de39dd4c2c7ebf959f9.plex.direct:32401", false},
		{"https://8-8-8-8.1c0306501d274de39dd4c2c7ebf959f9.plex.direct:32400", false},
		// the 0.0.0.0 placeholder for relay-only servers is not fetchable
		{"https://0-0-0-0.1c0306501d274de39dd4c2c7ebf959f9.plex.direct:32400", true},
		{"not a url", true}, // unparseable: assume lan, fail soft
		{"", true},
	}
	for _, c := range cases {
		if got := plexHostIsLan(context.Background(), c.url); got != c.want {
			t.Errorf("plexHostIsLan(%q) = %t, want %t", c.url, got, c.want)
		}
	}
}

func TestDashedIPv4(t *testing.T) {
	cases := map[string]bool{
		"10-251-252-145":                   true,
		"0-0-0-0":                          true,
		"255-255-255-255":                  true,
		"10-251-252":                       false,
		"10-251-252-145-6":                 false,
		"10-251-252-999":                   false,
		"abc-def-ghi-jkl":                  false,
		"1c0306501d274de39dd4c2c7ebf959f9": false,
	}
	for s, want := range cases {
		if got := dashedIPv4(s); got != want {
			t.Errorf("dashedIPv4(%q) = %t, want %t", s, got, want)
		}
	}
}

// TestPlexSeriesArtworkPNG walks the padding endpoint's fetch chain: metadata
// lookup, image download (both with the auth header) and square padding, with
// the result cached per ratingKey.
func TestPlexSeriesArtworkPNG(t *testing.T) {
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

	var metaLookups, imageLookups int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "test-token" {
			t.Errorf("X-Plex-Token = %q, want test-token", r.Header.Get("X-Plex-Token"))
		}
		switch r.URL.Path {
		case "/library/metadata/12":
			metaLookups++
			w.Write([]byte(`<MediaContainer><Video ratingKey="12" thumb="/library/items/12/poster.jpg"/></MediaContainer>`))
		case "/library/items/12/poster.jpg":
			imageLookups++
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(src.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	data, ctype, err := source.SeriesArtworkPNG(t.Context(), "12")
	if err != nil {
		t.Fatal(err)
	}
	if ctype != "image/png" {
		t.Errorf("ctype = %q, want image/png", ctype)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != artSize || b.Dy() != artSize {
		t.Errorf("padded size = %dx%d, want %dx%d", b.Dx(), b.Dy(), artSize, artSize)
	}

	// the second call is served from the cache
	if _, _, err := source.SeriesArtworkPNG(t.Context(), "12"); err != nil {
		t.Fatal(err)
	}
	if metaLookups != 1 || imageLookups != 1 {
		t.Errorf("metadata lookups=%d image downloads=%d, want 1 and 1", metaLookups, imageLookups)
	}
}

// TestPlexPollEmptyResetsPlayback checks the clear path: an empty container
// reports nothing and drops the cached playback.
func TestPlexPollEmptyResetsPlayback(t *testing.T) {
	body := `<MediaContainer size="1"><Video ratingKey="1" type="movie" title="M"><Player state="playing"/></Video></MediaContainer>`
	empty := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if empty {
			w.Write([]byte(`<MediaContainer size="0"/>`))
			return
		}
		w.Write([]byte(body))
	}))
	defer server.Close()
	source := NewPlex(&config.Config{PlexURL: server.URL, PlexToken: "test-token"}, slog.Default())

	if _, err := source.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if source.CurrentPlayback() == nil {
		t.Fatal("expected cached playback after the first poll")
	}
	empty = true
	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np != nil {
		t.Errorf("got np=%+v, want nil", np)
	}
	if source.CurrentPlayback() != nil {
		t.Error("cached playback survived an empty session list")
	}
	if !source.Healthy() {
		t.Error("healthy = false, want true after a successful poll")
	}
}

func TestPlexStateLine(t *testing.T) {
	cases := []struct {
		name string
		sess plexSession
		want string
	}{
		{"artist and album", plexSession{GrandparentTitle: "A", ParentTitle: "B"}, "A | B"},
		{"artist only", plexSession{GrandparentTitle: "A"}, "A"},
		{"album only", plexSession{ParentTitle: "B"}, "B"},
		{"neither", plexSession{}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := plexStateLine(c.sess); got != c.want {
				t.Errorf("plexStateLine = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNewArtRelay(t *testing.T) {
	if r := newArtRelay("off", slog.Default()); r != nil {
		t.Errorf("newArtRelay(\"off\") = %v, want nil so the source keeps lan urls", r)
	}
	for _, mode := range []string{"", "litterbox"} {
		if r := newArtRelay(mode, slog.Default()); r == nil {
			t.Errorf("newArtRelay(%q) = nil, want a relay (empty defaults to litterbox)", mode)
		}
	}
}

func TestNewPlexHonorsArtRelay(t *testing.T) {
	off := NewPlex(&config.Config{ArtRelay: "off"}, slog.Default())
	if off.relay != nil {
		t.Error("relay is set with ART_RELAY=off, want nil")
	}
	on := NewPlex(&config.Config{ArtRelay: "litterbox"}, slog.Default())
	if on.relay == nil {
		t.Error("relay is nil with ART_RELAY=litterbox, want a relay")
	}
}

func TestPlexLanArtProblem(t *testing.T) {
	ctx := context.Background()
	// 127.0.0.1 and the dashed plex.direct form are lan without any dns
	// lookup, so the checks stay deterministic offline
	lan := "http://127.0.0.1:32400"
	relayOff := NewPlex(&config.Config{ArtRelay: "off", PlexURL: lan, PlexToken: "tok"}, slog.Default())
	if !relayOff.LanArtProblem(ctx) {
		t.Error("relay off with a lan server, want the problem flagged")
	}
	relayOn := NewPlex(&config.Config{ArtRelay: "litterbox", PlexURL: lan, PlexToken: "tok"}, slog.Default())
	if relayOn.LanArtProblem(ctx) {
		t.Error("relay on, want no problem flagged")
	}
	publicURL := NewPlex(&config.Config{ArtRelay: "off", PlexURL: lan, PlexToken: "tok", PublicArtURL: "https://art.example.com"}, slog.Default())
	if publicURL.LanArtProblem(ctx) {
		t.Error("public art url set, want no problem flagged")
	}
	// a plex.direct url with a public embedded ip is reachable from discord
	// even with the relay off, so it must not be flagged (iris's false
	// positive: a wan connection shaped like a lan one)
	wan := NewPlex(&config.Config{ArtRelay: "off", PlexURL: "https://76-20-48-16.1c0306501d274de39dd4c2c7ebf959f9.plex.direct:32401", PlexToken: "tok"}, slog.Default())
	if wan.LanArtProblem(ctx) {
		t.Error("public plex.direct server with relay off, want no problem flagged")
	}
	none := NewPlex(&config.Config{ArtRelay: "off"}, slog.Default())
	if none.LanArtProblem(ctx) {
		t.Error("no plex servers configured, want no problem flagged")
	}
}

func TestPlexYear(t *testing.T) {
	cases := []struct {
		name string
		sess plexSession
		want int
	}{
		{"year attribute wins", plexSession{Year: 2020, OriginallyAvailableAt: "1999-01-01"}, 2020},
		{"falls back to originally available", plexSession{OriginallyAvailableAt: "2008-04-06"}, 2008},
		{"garbage date", plexSession{OriginallyAvailableAt: "nope"}, 0},
		{"nothing", plexSession{}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := plexYear(c.sess); got != c.want {
				t.Errorf("plexYear = %d, want %d", got, c.want)
			}
		})
	}
}
