package presence

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

func TestBuildActivityPausedHasZeroedTimestamps(t *testing.T) {
	np := &sources.NowPlaying{
		Title:     "The World's Strongest Witch",
		State:     "S01E03",
		Duration:  23 * time.Minute,
		Paused:    true,
		Start:     time.Now().Add(-3 * time.Minute),
		MediaType: "Episode",
	}
	before := time.Now().UnixMilli()
	a := buildActivity("Jellyfin", np, "", BadgeIcons{}, "", true, true, config.Formats{}, "off")
	after := time.Now().UnixMilli()
	b, _ := json.Marshal(a)
	t.Logf("paused activity json: %s", b)
	if a.Timestamps == nil {
		t.Fatal("paused activity should have timestamps, want a frozen 00:00 / 00:00 bar")
	}
	// start and end collapse to the same instant, so discord renders 00:00 / 00:00
	if a.Timestamps.Start != a.Timestamps.End {
		t.Errorf("timestamps start=%d end=%d, want them equal (frozen bar)", a.Timestamps.Start, a.Timestamps.End)
	}
	if a.Timestamps.Start < before || a.Timestamps.Start > after {
		t.Errorf("timestamps start=%d, want it within [%d, %d]", a.Timestamps.Start, before, after)
	}
	if a.Details != "The World's Strongest Witch (paused)" {
		t.Errorf("details = %q, want the title with a (paused) suffix", a.Details)
	}
	if a.State != "S01E03" {
		t.Errorf("state = %q, want it untouched", a.State)
	}
	if a.Assets != nil {
		t.Errorf("assets = %+v, want none while no pause icon is configured", a.Assets)
	}
}

// TestBuildActivityPausedSmallImage checks that a paused activity carries the
// configured pause icon url as the small image overlay, and that playing ones
// never get the badge.
func TestBuildActivityPausedSmallImage(t *testing.T) {
	const iconURL = "https://example.com/pause.png"
	np := &sources.NowPlaying{Title: "Some Show", Paused: true, MediaType: "Episode"}
	a := buildActivity("Jellyfin", np, "mp:external/cover", BadgeIcons{Pause: iconURL}, "", true, true, config.Formats{}, "off")
	if a.Assets == nil {
		t.Fatal("assets = nil, want cover + pause badge")
	}
	if a.Assets.LargeImage != "mp:external/cover" {
		t.Errorf("large image = %q", a.Assets.LargeImage)
	}
	if a.Assets.SmallImage != iconURL {
		t.Errorf("small image = %q, want the pause icon url", a.Assets.SmallImage)
	}
	if a.Assets.SmallText != "paused" {
		t.Errorf("small text = %q, want paused", a.Assets.SmallText)
	}
	// an unpaused activity never gets the badge, even with an icon configured
	np.Paused = false
	a = buildActivity("Jellyfin", np, "mp:external/cover", BadgeIcons{Pause: iconURL}, "", true, true, config.Formats{}, "off")
	if a.Assets != nil && a.Assets.SmallImage != "" {
		t.Errorf("small image = %q, want none while playing", a.Assets.SmallImage)
	}
}

// TestBuildActivityPausedToggleOff checks that a paused item with the paused
// indicator turned off clears the presence instead of publishing it.
func TestBuildActivityPausedToggleOff(t *testing.T) {
	np := &sources.NowPlaying{Title: "Some Show", Paused: true, MediaType: "Episode"}
	if a := buildActivity("Jellyfin", np, "mp:external/cover", BadgeIcons{Pause: "icon"}, "", true, false, config.Formats{}, "off"); a != nil {
		t.Errorf("activity = %+v, want nil (paused hidden)", a)
	}
	// unpaused items are unaffected by the toggle
	np.Paused = false
	if a := buildActivity("Jellyfin", np, "", BadgeIcons{}, "", true, false, config.Formats{}, "off"); a == nil {
		t.Error("activity = nil, want the unpaused item still published")
	}
}

// TestBuildActivityProgressToggleOff checks that turning the progress toggle
// off drops the timestamps entirely, both playing and paused.
func TestBuildActivityProgressToggleOff(t *testing.T) {
	np := &sources.NowPlaying{
		Title:     "Some Show",
		MediaType: "Episode",
		Duration:  23 * time.Minute,
		Start:     time.Now().Add(-3 * time.Minute),
	}
	if a := buildActivity("Jellyfin", np, "", BadgeIcons{}, "", false, true, config.Formats{}, "off"); a.Timestamps != nil {
		t.Errorf("timestamps = %+v, want none while playing with progress off", a.Timestamps)
	}
	np.Paused = true
	if a := buildActivity("Jellyfin", np, "", BadgeIcons{}, "", false, true, config.Formats{}, "off"); a.Timestamps != nil {
		t.Errorf("timestamps = %+v, want none while paused with progress off", a.Timestamps)
	} else if a.Details != "Some Show (paused)" {
		t.Errorf("details = %q, want the paused suffix kept", a.Details)
	}
}

// TestApplyFormatSubstitutesPlaceholders checks the template substitution:
// known tags get their values, missing ones render as empty strings.
func TestApplyFormatSubstitutesPlaceholders(t *testing.T) {
	np := &sources.NowPlaying{
		Title:       "Blue",
		Artists:     "Aphex Twin, Board of Canada",
		Album:       "Selected Ambient Works",
		Year:        1992,
		Season:      1,
		EpisodeNum:  3,
		EpisodeName: "The Test",
	}
	got := applyFormat("{artists} - {album} ({year})", np)
	if got != "Aphex Twin, Board of Canada - Selected Ambient Works (1992)" {
		t.Errorf("got %q", got)
	}
	// zero values collapse to empty so templates don't leak "0"
	got = applyFormat("S{season}E{episode}", &sources.NowPlaying{Title: "x"})
	if got != "SE" {
		t.Errorf("got %q, want empty numbers", got)
	}
}

// TestBuildActivityFormatTemplates checks that filled templates replace the
// details and state lines, and that empty ones keep the source defaults.
func TestBuildActivityFormatTemplates(t *testing.T) {
	np := &sources.NowPlaying{
		Title:     "Blue",
		State:     "Aphex Twin: Selected Ambient Works",
		MediaType: "Audio",
		Artists:   "Aphex Twin",
		Album:     "Selected Ambient Works",
	}
	formats := config.Formats{
		ListenDetails: "{artists}",
		ListenState:   "{album}",
	}
	a := buildActivity("Jellyfin", np, "", BadgeIcons{}, "", true, true, formats, "off")
	if a.Details != "Aphex Twin" {
		t.Errorf("details = %q, want the artists template", a.Details)
	}
	if a.State != "Selected Ambient Works" {
		t.Errorf("state = %q, want the album template", a.State)
	}
	// empty templates leave the default lines alone
	a = buildActivity("Jellyfin", np, "", BadgeIcons{}, "", true, true, config.Formats{}, "off")
	if a.Details != "Blue" || a.State != "Aphex Twin: Selected Ambient Works" {
		t.Errorf("details/state = %q / %q, want the source defaults", a.Details, a.State)
	}
	// a listening template doesn't bleed into watching items
	w := &sources.NowPlaying{Title: "Show", State: "S01E03", MediaType: "Episode"}
	a = buildActivity("Jellyfin", w, "", BadgeIcons{}, "", true, true, config.Formats{
		ListenDetails: "{title}",
	}, "off")
	if a.Details != "Show" {
		t.Errorf("details = %q, want the untouched title", a.Details)
	}
}

// TestBuildActivityListeningArtworkOmitsLargeText checks that with the hover
// preference off (the default), a listening activity carries the cover
// without large_text, so neither the third line nor the hover shows.
func TestBuildActivityListeningArtworkOmitsLargeText(t *testing.T) {
	np := &sources.NowPlaying{
		Title:     "death rolL",
		State:     "brakence | marroW",
		MediaType: "Audio",
	}
	const cover = "mp:external/cover"
	a := buildActivity("Jellyfin", np, cover, BadgeIcons{}, "", true, true, config.Formats{}, "off")
	if a.Details != np.Title || a.State != np.State {
		t.Fatalf("details/state = %q / %q, want %q / %q", a.Details, a.State, np.Title, np.State)
	}
	b, err := json.Marshal(a.Assets)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"large_image":"mp:external/cover"}`; string(b) != want {
		t.Errorf("listening assets = %s, want %s", b, want)
	}
}

// TestBuildActivityListenHoverModes checks what fills large_text (the cover
// hover and, on listening cards, the visible third line) for each hover
// preference, and that watching keeps the title hover regardless.
func TestBuildActivityListenHoverModes(t *testing.T) {
	np := &sources.NowPlaying{
		Title:     "death rolL",
		Album:     "marroW",
		MediaType: "Audio",
	}
	const cover = "mp:external/cover"

	// off: cover only, no large_text
	a := buildActivity("Jellyfin", np, cover, BadgeIcons{}, "", true, true, config.Formats{}, "off")
	if a.Assets == nil || a.Assets.LargeText != "" {
		t.Errorf("assets = %+v, want cover without large text", a.Assets)
	}
	// title: the track name
	a = buildActivity("Jellyfin", np, cover, BadgeIcons{}, "", true, true, config.Formats{}, "title")
	if a.Assets == nil || a.Assets.LargeText != "death rolL" {
		t.Errorf("large text = %+v, want the track name", a.Assets)
	}
	// album: the album name
	a = buildActivity("Jellyfin", np, cover, BadgeIcons{}, "", true, true, config.Formats{}, "album")
	if a.Assets == nil || a.Assets.LargeText != "marroW" {
		t.Errorf("large text = %+v, want the album name", a.Assets)
	}
	// album mode with no album reported: nothing to show, field stays empty
	noAlbum := &sources.NowPlaying{Title: "single", MediaType: "Audio"}
	a = buildActivity("Jellyfin", noAlbum, cover, BadgeIcons{}, "", true, true, config.Formats{}, "album")
	if a.Assets == nil || a.Assets.LargeText != "" {
		t.Errorf("assets = %+v, want no large text without an album", a.Assets)
	}
	// watching always hovers the title, whatever the listening preference is
	w := &sources.NowPlaying{Title: "Show", MediaType: "Episode"}
	for _, mode := range []string{"off", "title", "album"} {
		a = buildActivity("Jellyfin", w, cover, BadgeIcons{}, "", true, true, config.Formats{}, mode)
		if a.Assets == nil || a.Assets.LargeText != "Show" {
			t.Errorf("mode %q: large text = %+v, want the title", mode, a.Assets)
		}
	}
}

// TestBuildActivityBadgeModes checks which small image each cover badge
// preference picks, playing and paused, and that an unknown mode keeps the
// historic pause-only behaviour.
func TestBuildActivityBadgeModes(t *testing.T) {
	icons := BadgeIcons{Pause: "pause-icon", Play: "play-icon", Logo: "jellyfin-icon"}
	cover := "mp:external/cover"
	cases := []struct {
		mode      string
		paused    bool
		wantImage string
		wantText  string
	}{
		{"off", false, "", ""},
		{"off", true, "", ""},
		{"logo", false, "jellyfin-icon", "jellyfin"},
		{"logo", true, "jellyfin-icon", "jellyfin"},
		{"pause", false, "", ""},
		{"pause", true, "pause-icon", "paused"},
		{"playpause", false, "play-icon", "playing"},
		{"playpause", true, "pause-icon", "paused"},
		{"weird", false, "", ""},
		{"weird", true, "pause-icon", "paused"},
	}
	for _, tc := range cases {
		np := &sources.NowPlaying{Title: "Some Show", MediaType: "Episode", Paused: tc.paused}
		a := buildActivity("Jellyfin", np, cover, icons, tc.mode, true, true, config.Formats{}, "off")
		if a.Assets == nil {
			t.Fatalf("mode %q paused %v: assets = nil", tc.mode, tc.paused)
		}
		if a.Assets.SmallImage != tc.wantImage || a.Assets.SmallText != tc.wantText {
			t.Errorf("mode %q paused %v: small = %q/%q, want %q/%q",
				tc.mode, tc.paused, a.Assets.SmallImage, a.Assets.SmallText, tc.wantImage, tc.wantText)
		}
	}
	// a mode that wants a badge but has no icon configured stays clean
	np := &sources.NowPlaying{Title: "Some Show", MediaType: "Episode"}
	a := buildActivity("Jellyfin", np, cover, BadgeIcons{}, "logo", true, true, config.Formats{}, "off")
	if a.Assets != nil && a.Assets.SmallImage != "" {
		t.Errorf("small image = %q, want none without a logo icon", a.Assets.SmallImage)
	}
	// the logo badge follows the item's source
	icons.PlexLogo = "plex-icon"
	p := &sources.NowPlaying{Title: "Some Show", MediaType: "Episode", Source: "plex"}
	a = buildActivity("Jellyfin", p, cover, icons, "logo", true, true, config.Formats{}, "off")
	if a.Assets == nil || a.Assets.SmallImage != "plex-icon" || a.Assets.SmallText != "plex" {
		t.Errorf("plex logo badge = %+v, want plex-icon/plex", a.Assets)
	}
}

func TestActivityNameUsesGlobalThenMediaSpecificName(t *testing.T) {
	cfg := &config.Config{
		JellyfinWatchingName:  "jf watch",
		JellyfinListeningName: "jf listen",
		PlexWatchingName:      "plex watch",
		PlexListeningName:     "plex listen",
	}
	if got := activityName(cfg, &sources.NowPlaying{MediaType: "Episode"}); got != "jf watch" {
		t.Fatalf("watching name = %q", got)
	}
	if got := activityName(cfg, &sources.NowPlaying{MediaType: "Audio"}); got != "jf listen" {
		t.Fatalf("listening name = %q", got)
	}
	// plex items pick the plex names
	if got := activityName(cfg, &sources.NowPlaying{Source: "plex", MediaType: "Episode"}); got != "plex watch" {
		t.Fatalf("plex watching name = %q", got)
	}
	if got := activityName(cfg, &sources.NowPlaying{Source: "plex", MediaType: "Audio"}); got != "plex listen" {
		t.Fatalf("plex listening name = %q", got)
	}
	cfg.ActivityName = "custom"
	if got := activityName(cfg, &sources.NowPlaying{Source: "plex", MediaType: "Audio"}); got != "custom" {
		t.Fatalf("global override = %q", got)
	}
}

// TestForPlaybackBadgeIsJellyfinOnly checks the cover badge preference is
// scoped to jellyfin items: plex items never get a corner badge even when the
// setting would give jellyfin one.
func TestForPlaybackBadgeIsJellyfinOnly(t *testing.T) {
	icons := BadgeIcons{Pause: "pause-icon", Play: "play-icon", Logo: "jellyfin-icon", PlexLogo: "plex-icon"}
	cover := "mp:external/cover"
	cfg := &config.Config{Badge: "playpause"}
	jf := &sources.NowPlaying{Title: "Some Show", MediaType: "Episode", Source: "jellyfin"}
	if a := ForPlayback(cfg, jf, cover, icons); a.Assets == nil || a.Assets.SmallImage != "play-icon" {
		t.Errorf("jellyfin small = %+v, want the play badge", a.Assets)
	}
	px := &sources.NowPlaying{Title: "Some Show", MediaType: "Episode", Source: "plex"}
	if a := ForPlayback(cfg, px, cover, icons); a.Assets != nil && a.Assets.SmallImage != "" {
		t.Errorf("plex small = %q, want no badge for plex", a.Assets.SmallImage)
	}
}
