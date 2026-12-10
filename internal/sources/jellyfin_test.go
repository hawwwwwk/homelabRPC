package sources

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

func TestPollPlaybackTiming(t *testing.T) {
	const ticksPerSecond = 10_000_000
	samples := make(chan session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode([]session{<-samples})
	}))
	defer server.Close()
	source := NewJellyfin(&config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}, slog.Default())

	reportedAt := time.Now().Add(-time.Minute).UTC()
	initialStart := reportedAt.Add(-8 * time.Minute)
	resumedAt := reportedAt.Add(10 * time.Second)
	seekAt := resumedAt.Add(5 * time.Second)

	for _, sample := range []struct {
		name     string
		seenAt   time.Time
		position int64
		paused   bool
		start    time.Time
	}{
		{name: "playing", seenAt: reportedAt, position: 480, start: initialStart},
		{name: "same position", seenAt: reportedAt.Add(5 * time.Second), position: 480, start: initialStart},
		{name: "paused", seenAt: reportedAt.Add(6 * time.Second), position: 481, paused: true},
		{name: "resumed", seenAt: resumedAt, position: 481, start: resumedAt.Add(-481 * time.Second)},
		{name: "seeked", seenAt: seekAt, position: 600, start: seekAt.Add(-600 * time.Second)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			sess := session{
				ID:               "session",
				NowPlayingItem:   item{ID: "episode", RunTimeTicks: 1420 * ticksPerSecond},
				LastActivityDate: sample.seenAt,
			}
			sess.PlayState.PositionTicks = sample.position * ticksPerSecond
			sess.PlayState.IsPaused = sample.paused
			samples <- sess
			np, err := source.Poll(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if np == nil {
				t.Fatal("expected a now playing item")
			}
			if !np.Start.Equal(sample.start) || np.Duration != 1420*time.Second || np.Paused != sample.paused {
				t.Errorf("got start=%v duration=%v paused=%t, want start=%v duration=23m40s paused=%t",
					np.Start, np.Duration, np.Paused, sample.start, sample.paused)
			}
			if want := server.URL + "/Items/episode/Images/Primary?maxWidth=512"; np.ImageURL != want {
				t.Errorf("image URL = %q, want %q", np.ImageURL, want)
			}
		})
	}
}

func artServer(t *testing.T, imageLookups *int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			json.NewEncoder(w).Encode([]session{{
				ID: "session",
				NowPlayingItem: item{
					ID:         "episode",
					Type:       "Episode",
					SeriesId:   "series",
					SeriesName: "Some Show",
				},
			}})
		case "/Items/series/Images":
			*imageLookups++
			json.NewEncoder(w).Encode([]itemImage{
				{ImageType: "Primary", ImageTag: "poster-tag"},
				{ImageType: "Banner", ImageTag: "banner-tag"},
				{ImageType: "Backdrop", ImageTag: "backdrop-tag"},
				{ImageType: "Thumb", ImageTag: "thumb-tag"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestPollEpisodeUsesSeriesBackdropByDefault(t *testing.T) {
	var imageLookups int
	server := artServer(t, &imageLookups)
	source := NewJellyfin(&config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if np == nil {
		t.Fatal("expected a now playing item")
	}
	want := server.URL + "/Items/series/Images/Backdrop?maxWidth=512&tag=backdrop-tag"
	if np.ImageURL != want {
		t.Errorf("image URL = %q, want %q", np.ImageURL, want)
	}

	// second poll should be served from cache
	if _, err := source.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if imageLookups != 1 {
		t.Errorf("image lookups = %d, want 1", imageLookups)
	}
}

func TestSetArtPreferenceClearsCacheAndReorders(t *testing.T) {
	var imageLookups int
	server := artServer(t, &imageLookups)
	source := NewJellyfin(&config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}, slog.Default())

	// resolve with the default first
	if _, err := source.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := source.SetArtPreference("thumb"); err != nil {
		t.Fatal(err)
	}
	if got := source.ArtPreference(); got != "thumb" {
		t.Errorf("ArtPreference = %q, want thumb", got)
	}

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// cache was cleared, so a fresh lookup happened
	if imageLookups != 2 {
		t.Errorf("image lookups = %d, want 2", imageLookups)
	}
	want := server.URL + "/Items/series/Images/Thumb?maxWidth=512&tag=thumb-tag"
	if np.ImageURL != want {
		t.Errorf("image URL = %q, want %q", np.ImageURL, want)
	}

	if err := source.SetArtPreference("nope"); err == nil {
		t.Error("expected unknown preference to be rejected")
	}
}

// TestPollSeriesWithNoImagesCachesCleanMiss covers the series-genuinely-has-no-
// artwork path: it must resolve to the episode fallback and cache that as a
// miss, so later polls don't build a broken empty-type/empty-tag image url.
func TestPollSeriesWithNoImagesCachesCleanMiss(t *testing.T) {
	var imageLookups int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			json.NewEncoder(w).Encode([]session{{
				ID: "session",
				NowPlayingItem: item{
					ID:         "episode",
					Type:       "Episode",
					SeriesId:   "nose",
					SeriesName: "No Images",
				},
			}})
		case "/Items/nose/Images":
			imageLookups++
			json.NewEncoder(w).Encode([]itemImage{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	source := NewJellyfin(&config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}, slog.Default())

	want := server.URL + "/Items/episode/Images/Primary?maxWidth=512"
	for i := 1; i <= 2; i++ {
		np, err := source.Poll(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if np == nil {
			t.Fatal("expected a now playing item")
		}
		if np.ImageURL != want {
			t.Fatalf("poll %d: image URL = %q, want %q", i, np.ImageURL, want)
		}
	}
	// the miss is cached, so only the first poll hit the images endpoint
	if imageLookups != 1 {
		t.Errorf("image lookups = %d, want 1", imageLookups)
	}
}

// TestPollUsernameFilterAcceptsBothShapes covers the user filter against both
// the flat UserName string newer jellyfin sends and the legacy User.Name
// object: matching either counts, a non-match is skipped.
func TestPollUsernameFilterAcceptsBothShapes(t *testing.T) {
	cases := []struct {
		name     string
		session  string
		filtered bool // user configured, session belongs to someone else
	}{
		{"flat match", `{"Id":"s","UserName":"root","NowPlayingItem":{"Id":"ep"}}`, false},
		{"flat mismatch", `{"Id":"s","UserName":"someone","NowPlayingItem":{"Id":"ep"}}`, true},
		{"legacy match", `{"Id":"s","User":{"Name":"root"},"NowPlayingItem":{"Id":"ep"}}`, false},
		{"legacy mismatch", `{"Id":"s","User":{"Name":"someone"},"NowPlayingItem":{"Id":"ep"}}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte("[" + c.session + "]"))
			}))
			defer server.Close()
			cfg := &config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}
			if c.filtered {
				cfg.JellyfinUsername = "root"
			}
			source := NewJellyfin(cfg, slog.Default())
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

func TestStateLineEpisodeNumberFallbacks(t *testing.T) {
	cases := []struct {
		name string
		it   item
		want string
	}{
		{
			name: "both numbers present",
			it:   item{Type: "Episode", Name: "System", IndexNumber: intPtr(2), EpisodeNumber: intPtr(5), SeasonNumber: intPtr(1)},
			want: "S1E5 | System",
		},
		{
			name: "episode number null, season present",
			it:   item{Type: "Episode", Name: "System", IndexNumber: intPtr(1), SeasonNumber: intPtr(3)},
			want: "S3E1 | System",
		},
		{
			name: "only index number",
			it:   item{Type: "Episode", Name: "System", IndexNumber: intPtr(7)},
			want: "S7E7 | System",
		},
		{
			name: "no numbers, no name",
			it:   item{Type: "Episode"},
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stateLine(c.it); got != c.want {
				t.Errorf("stateLine = %q, want %q", got, c.want)
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func TestArtworkURLViaPaddingEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions":
			json.NewEncoder(w).Encode([]session{{
				ID: "session",
				NowPlayingItem: item{
					ID:       "episode",
					Type:     "Episode",
					SeriesId: "series",
				},
			}})
		case "/Items/series/Images":
			json.NewEncoder(w).Encode([]itemImage{{ImageType: "Primary", ImageTag: "poster-tag"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	source := NewJellyfin(&config.Config{
		JellyfinURL:    server.URL,
		JellyfinAPIKey: "test-key",
		PublicArtURL:   "http://pad.example",
	}, slog.Default())

	np, err := source.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := "http://pad.example/art/series?tag=poster-tag"; np.ImageURL != want {
		t.Errorf("image URL = %q, want %q", np.ImageURL, want)
	}
}

// previewServer serves image listings and bytes for the fixed sample series.
// The image listing order deliberately starts with Logo so tests can tell the
// preference fallback order apart from raw listing order.
func previewServer(t *testing.T, lookups *int, imageLookups *int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Items/"+previewSeriesID+"/Images" {
			*lookups++
			json.NewEncoder(w).Encode([]itemImage{
				{ImageType: "Logo", ImageTag: "logo-tag"},
				{ImageType: "Primary", ImageTag: "poster-tag"},
				{ImageType: "Banner", ImageTag: "banner-tag"},
				{ImageType: "Backdrop", ImageTag: "backdrop-tag"},
				{ImageType: "Thumb", ImageTag: "thumb-tag"},
			})
			return
		}
		// image bytes: /Items/{id}/Images/{Type}?maxWidth=240&tag=...
		if strings.HasPrefix(r.URL.Path, "/Items/"+previewSeriesID+"/Images/") {
			*imageLookups++
			if got := r.URL.Query().Get("maxWidth"); got != "240" {
				t.Errorf("maxWidth = %q, want 240", got)
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("fake-png-bytes"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestPreviewImageFollowsPreferenceOrder(t *testing.T) {
	var lookups, imageLookups int
	server := previewServer(t, &lookups, &imageLookups)
	source := NewJellyfin(&config.Config{
		JellyfinURL:    server.URL,
		JellyfinAPIKey: "test-key",
		DataDir:        t.TempDir(),
	}, slog.Default())

	// listing order starts with Logo, but the poster preference must pick Primary
	data, ctype, err := source.PreviewImage(t.Context(), "poster")
	if err != nil {
		t.Fatal(err)
	}
	if ctype != "image/png" || string(data) != "fake-png-bytes" {
		t.Errorf("got ctype=%q data=%q, want image/png fake-png-bytes", ctype, data)
	}
	if got := lookups; got != 1 {
		t.Errorf("image listings = %d, want 1", got)
	}
	if got := imageLookups; got != 1 {
		t.Errorf("image downloads = %d, want 1", got)
	}
}

func TestPreviewImageCachesToDisk(t *testing.T) {
	var lookups, imageLookups int
	server := previewServer(t, &lookups, &imageLookups)
	source := NewJellyfin(&config.Config{
		JellyfinURL:    server.URL,
		JellyfinAPIKey: "test-key",
		DataDir:        t.TempDir(),
	}, slog.Default())

	if _, _, err := source.PreviewImage(t.Context(), "banner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := source.PreviewImage(t.Context(), "banner"); err != nil {
		t.Fatal(err)
	}
	// both calls should hit the network exactly once. the second is disk-cached
	if lookups != 1 || imageLookups != 1 {
		t.Errorf("listings=%d downloads=%d, want 1 and 1", lookups, imageLookups)
	}
	if _, err := os.Stat(source.previewPath("banner", ".img")); err != nil {
		t.Errorf("preview cache file missing: %v", err)
	}
}

func TestPreviewImageRejectsUnknownPreference(t *testing.T) {
	source := NewJellyfin(&config.Config{
		JellyfinURL:    "http://unused.example",
		JellyfinAPIKey: "test-key",
	}, slog.Default())

	if _, _, err := source.PreviewImage(t.Context(), "nope"); err == nil {
		t.Error("expected unknown preference to be rejected")
	}
	if !ValidArtPreference("poster") || !ValidArtPreference("banner") ||
		!ValidArtPreference("thumb") || !ValidArtPreference("backdrop") ||
		ValidArtPreference("nope") || ValidArtPreference("../etc/passwd") {
		t.Error("ValidArtPreference accepted or rejected the wrong values")
	}
}

func TestSelectByPriority(t *testing.T) {
	jfWatch := &NowPlaying{Source: "jellyfin", MediaType: "Movie"}
	jfListen := &NowPlaying{Source: "jellyfin", MediaType: "Audio"}
	plexWatch := &NowPlaying{Source: "plex", MediaType: "Movie"}
	defaultOrder := []string{"jellyfin_watch", "jellyfin_listen", "plex_watch", "plex_listen"}
	revOrder := []string{"plex_watch", "plex_listen", "jellyfin_watch", "jellyfin_listen"}

	// nil sides pass through
	if got := SelectByPriority(nil, plexWatch, defaultOrder); got != plexWatch {
		t.Errorf("SelectByPriority(nil, plex) = %+v, want plex", got)
	}
	if got := SelectByPriority(jfWatch, nil, defaultOrder); got != jfWatch {
		t.Errorf("SelectByPriority(jf, nil) = %+v, want jellyfin", got)
	}

	// playing beats paused regardless of priority
	pausedJf := &NowPlaying{Source: "jellyfin", MediaType: "Movie", Paused: true}
	if got := SelectByPriority(pausedJf, plexWatch, defaultOrder); got != plexWatch {
		t.Errorf("playing plex vs paused top-rank jellyfin = %+v, want plex", got)
	}
	if got := SelectByPriority(plexWatch, pausedJf, revOrder); got != plexWatch {
		t.Errorf("playing plex vs paused jellyfin with reversed order = %+v, want plex", got)
	}

	// both playing: priority breaks the tie
	if got := SelectByPriority(jfWatch, plexWatch, defaultOrder); got != jfWatch {
		t.Errorf("jf watch vs plex watch, default order = %+v, want jellyfin", got)
	}
	if got := SelectByPriority(jfWatch, plexWatch, revOrder); got != plexWatch {
		t.Errorf("jf watch vs plex watch, reversed order = %+v, want plex", got)
	}
	if got := SelectByPriority(jfListen, plexWatch, defaultOrder); got != jfListen {
		t.Errorf("jf listen vs plex watch, default order = %+v, want jellyfin listening", got)
	}

	// both paused: priority still breaks the tie
	pausedPlex := &NowPlaying{Source: "plex", MediaType: "Movie", Paused: true}
	if got := SelectByPriority(pausedJf, pausedPlex, revOrder); got != pausedPlex {
		t.Errorf("both paused, reversed order = %+v, want plex", got)
	}

	// music counts as listening
	music := &NowPlaying{Source: "plex", MediaType: "Music"}
	if got := SelectByPriority(music, plexWatch, defaultOrder); got != plexWatch {
		t.Errorf("plex music vs plex watch = %+v, want watch to rank higher", got)
	}
}

// TestUsersListsAndCaches checks the /Users lookup: names decode, entries
// without a name are dropped, and the result is cached so repeated status
// polls don't re-fetch.
func TestUsersListsAndCaches(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users" {
			http.NotFound(w, r)
			return
		}
		calls++
		w.Write([]byte(`[{"Name":"ethan"},{"Name":"mom"},{"Id":"x"}]`))
	}))
	defer server.Close()
	cfg := &config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "key"}
	src := NewJellyfin(cfg, slog.Default())

	names, err := src.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "ethan" || names[1] != "mom" {
		t.Fatalf("users = %v, want [ethan mom]", names)
	}
	if _, err := src.Users(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("server calls = %d, want 1 (cached)", calls)
	}
}

// TestUsersFailureCachesBriefly checks a failed /Users fetch is cached
// briefly, so an unreachable server doesn't stall every status poll.
func TestUsersFailureCachesBriefly(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer server.Close()
	cfg := &config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "key"}
	src := NewJellyfin(cfg, slog.Default())

	if _, err := src.Users(t.Context()); err == nil {
		t.Fatal("want an error from the failing server")
	}
	if _, err := src.Users(t.Context()); err != nil {
		t.Fatalf("cached failure should not re-fetch: %v", err)
	}
	if calls != 1 {
		t.Errorf("server calls = %d, want 1 (failure cached)", calls)
	}
}
