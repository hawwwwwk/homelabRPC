package settings

import (
	"slices"
	"testing"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

// TestApplyPlexURLsPrefersList checks the server list wins when present and
// PlexURL always ends up as the first entry.
func TestApplyPlexURLsPrefersList(t *testing.T) {
	g := GeneralSettings{
		PlexURL:   "http://legacy:32400",
		PlexURLs:  []string{"http://a:32400", "http://b:32400/"},
		PlexToken: "tok",
	}
	c := &config.Config{}
	g.Apply(c)
	if len(c.PlexURLs) != 2 || c.PlexURLs[0] != "http://a:32400" || c.PlexURLs[1] != "http://b:32400" {
		t.Errorf("plexUrls = %v, want the list with trailing slashes trimmed", c.PlexURLs)
	}
	if c.PlexURL != "http://a:32400" {
		t.Errorf("plexUrl = %q, want the first entry", c.PlexURL)
	}
}

// TestApplyPlexLegacySingleURL checks settings.json files written before the
// list existed keep working: the single url becomes a one-entry list.
func TestApplyPlexLegacySingleURL(t *testing.T) {
	g := GeneralSettings{PlexURL: "http://solo:32400/", PlexToken: "tok"}
	c := &config.Config{}
	g.Apply(c)
	if len(c.PlexURLs) != 1 || c.PlexURLs[0] != "http://solo:32400" {
		t.Errorf("plexUrls = %v, want [http://solo:32400]", c.PlexURLs)
	}
	if c.PlexURL != "http://solo:32400" {
		t.Errorf("plexUrl = %q, want http://solo:32400", c.PlexURL)
	}
}

// TestApplyPlexNoURLs checks an empty settings block leaves the config alone.
func TestApplyPlexNoURLs(t *testing.T) {
	c := &config.Config{PlexURL: "http://env:32400", PlexURLs: []string{"http://env:32400"}}
	GeneralSettings{}.Apply(c)
	if len(c.PlexURLs) != 1 || c.PlexURLs[0] != "http://env:32400" {
		t.Errorf("plexUrls = %v, want the env value untouched", c.PlexURLs)
	}
}

// TestApplyPresenceStatus checks the pointer semantics: a stored status wins,
// an unset setting keeps whatever the config already has.
func TestApplyPresenceStatus(t *testing.T) {
	c := &config.Config{}
	c.SetPresenceStatus("online")
	GeneralSettings{}.Apply(c)
	if got := c.PresenceStatus(); got != "online" {
		t.Errorf("status = %q, want the unset setting to keep online", got)
	}
	dnd := "dnd"
	GeneralSettings{PresenceStatus: &dnd}.Apply(c)
	if got := c.PresenceStatus(); got != "dnd" {
		t.Errorf("status = %q, want dnd from the stored setting", got)
	}
}

// TestApplyPlaybackPriority checks the stored order wins over the config and
// an empty list keeps whatever the config already has.
func TestApplyPlaybackPriority(t *testing.T) {
	order := []string{"plex_watch", "jellyfin_watch", "plex_listen", "jellyfin_listen"}
	c := &config.Config{PlaybackPriority: config.DefaultPlaybackPriority()}
	GeneralSettings{PlaybackPriority: order}.Apply(c)
	if got := c.PlaybackPriorityList(); !slices.Equal(got, order) {
		t.Errorf("priority = %v, want the stored order", got)
	}
	// the applied slice is a copy, mutating the setting must not leak in
	order[0] = "mutated"
	if got := c.PlaybackPriorityList(); got[0] != "plex_watch" {
		t.Errorf("priority = %v, want the stored order untouched", got)
	}
	c2 := &config.Config{PlaybackPriority: config.DefaultPlaybackPriority()}
	GeneralSettings{}.Apply(c2)
	if got := c2.PlaybackPriorityList(); !slices.Equal(got, config.DefaultPlaybackPriority()) {
		t.Errorf("priority = %v, want the default kept for an empty setting", got)
	}
}

// TestApplyEnabled checks the master switch: a stored false flips the config
// off, an unset setting keeps whatever the config already has.
func TestApplyEnabled(t *testing.T) {
	c := &config.Config{MasterEnabled: true}
	off := false
	GeneralSettings{Enabled: &off}.Apply(c)
	if c.Enabled() {
		t.Error("masterEnabled = true, want false from the stored setting")
	}
	GeneralSettings{}.Apply(c)
	if c.Enabled() {
		t.Error("masterEnabled changed with an unset setting, want it kept")
	}
	on := true
	GeneralSettings{Enabled: &on}.Apply(c)
	if !c.Enabled() {
		t.Error("masterEnabled = false, want true from the stored setting")
	}
}
