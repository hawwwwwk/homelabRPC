package main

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
	a := buildActivity("Jellyfin", np, "", "", true, true)
	after := time.Now().UnixMilli()
	b, _ := json.Marshal(a)
	t.Logf("paused activity json: %s", b)
	if a.Timestamps == nil {
		t.Fatal("paused activity should have timestamps; want a frozen 00:00 / 00:00 bar")
	}
	// start and end collapse to the same instant, so discord renders 00:00 / 00:00
	if a.Timestamps.Start != a.Timestamps.End {
		t.Errorf("timestamps start=%d end=%d; want them equal (frozen bar)", a.Timestamps.Start, a.Timestamps.End)
	}
	if a.Timestamps.Start < before || a.Timestamps.Start > after {
		t.Errorf("timestamps start=%d; want it within [%d, %d]", a.Timestamps.Start, before, after)
	}
	if a.Details != "The World's Strongest Witch (paused)" {
		t.Errorf("details = %q; want the title with a (paused) suffix", a.Details)
	}
	if a.State != "S01E03" {
		t.Errorf("state = %q; want it untouched", a.State)
	}
	if a.Assets != nil {
		t.Errorf("assets = %+v; want none while no pause icon is configured", a.Assets)
	}
}

// TestBuildActivityPausedSmallImage checks that a paused activity carries the
// configured pause icon url as the small image overlay, and that playing ones
// never get the badge.
func TestBuildActivityPausedSmallImage(t *testing.T) {
	const iconURL = "https://example.com/pause.png"
	np := &sources.NowPlaying{Title: "Some Show", Paused: true, MediaType: "Episode"}
	a := buildActivity("Jellyfin", np, "mp:external/cover", iconURL, true, true)
	if a.Assets == nil {
		t.Fatal("assets = nil; want cover + pause badge")
	}
	if a.Assets.LargeImage != "mp:external/cover" {
		t.Errorf("large image = %q", a.Assets.LargeImage)
	}
	if a.Assets.SmallImage != iconURL {
		t.Errorf("small image = %q; want the pause icon url", a.Assets.SmallImage)
	}
	if a.Assets.SmallText != "paused" {
		t.Errorf("small text = %q; want paused", a.Assets.SmallText)
	}
	// an unpaused activity never gets the badge, even with an icon configured
	np.Paused = false
	a = buildActivity("Jellyfin", np, "mp:external/cover", iconURL, true, true)
	if a.Assets != nil && a.Assets.SmallImage != "" {
		t.Errorf("small image = %q; want none while playing", a.Assets.SmallImage)
	}
}

// TestBuildActivityPausedToggleOff checks that a paused item with the paused
// indicator turned off clears the presence instead of publishing it.
func TestBuildActivityPausedToggleOff(t *testing.T) {
	np := &sources.NowPlaying{Title: "Some Show", Paused: true, MediaType: "Episode"}
	if a := buildActivity("Jellyfin", np, "mp:external/cover", "icon", true, false); a != nil {
		t.Errorf("activity = %+v; want nil (paused hidden)", a)
	}
	// unpaused items are unaffected by the toggle
	np.Paused = false
	if a := buildActivity("Jellyfin", np, "", "", true, false); a == nil {
		t.Error("activity = nil; want the unpaused item still published")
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
	if a := buildActivity("Jellyfin", np, "", "", false, true); a.Timestamps != nil {
		t.Errorf("timestamps = %+v; want none while playing with progress off", a.Timestamps)
	}
	np.Paused = true
	if a := buildActivity("Jellyfin", np, "", "", false, true); a.Timestamps != nil {
		t.Errorf("timestamps = %+v; want none while paused with progress off", a.Timestamps)
	} else if a.Details != "Some Show (paused)" {
		t.Errorf("details = %q; want the paused suffix kept", a.Details)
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
	cfg.ActivityName = "custom"
	if got := activityName(cfg, &sources.NowPlaying{MediaType: "Audio"}); got != "custom" {
		t.Fatalf("global override = %q", got)
	}
}
