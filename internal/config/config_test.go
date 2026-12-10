package config

import (
	"os"
	"slices"
	"testing"
)

func TestDefaultDiscordClientIDShips(t *testing.T) {
	os.Unsetenv("DISCORD_CLIENT_ID")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DiscordClientID != defaultDiscordClientID {
		t.Errorf("clientID = %q, want shipped default %q", c.DiscordClientID, defaultDiscordClientID)
	}
}

func TestEnvOverridesClientID(t *testing.T) {
	t.Setenv("DISCORD_CLIENT_ID", "custom-id")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DiscordClientID != "custom-id" {
		t.Errorf("clientID = %q, want custom-id", c.DiscordClientID)
	}
}

func TestValidateSkipsClientID(t *testing.T) {
	c := &Config{
		DiscordClientSecret: "secret",
		JellyfinURL:         "http://jellyfin.example",
		JellyfinAPIKey:      "key",
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil (client id is not required)", err)
	}
}

// TestValidateAllowsMissingMediaServer checks that a config without a media
// server passes validation: the web page still serves and its "please fix"
// cards walk the user through connecting one. the client secret stays
// required because the oauth flow cannot run without it.
func TestValidateAllowsMissingMediaServer(t *testing.T) {
	c := &Config{DiscordClientSecret: "secret"}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil without a media server", err)
	}
	if err := (&Config{}).Validate(); err == nil {
		t.Error("Validate() = nil without a client secret, want an error")
	}
}

func TestDefaultRedirectURIUsesListenPort(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{":8097", "http://localhost:8097/auth/discord/callback"},
		{"0.0.0.0:9999", "http://localhost:9999/auth/discord/callback"},
		{":", "http://localhost:8097/auth/discord/callback"},
	} {
		if got := DefaultRedirectURI(tc.addr); got != tc.want {
			t.Errorf("DefaultRedirectURI(%q) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}

func TestLoadRedirectFollowsListenAddr(t *testing.T) {
	t.Setenv("LISTEN_ADDR", ":1234")
	os.Unsetenv("DISCORD_REDIRECT_URI")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DiscordRedirectURI != "http://localhost:1234/auth/discord/callback" {
		t.Errorf("redirect = %q, want port 1234 in callback", c.DiscordRedirectURI)
	}
}

func TestSplitURLList(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"http://a:32400", []string{"http://a:32400"}},
		{"http://a:32400/,http://b:32400/", []string{"http://a:32400", "http://b:32400"}},
		{" http://a:32400 , , http://b:32400 ", []string{"http://a:32400", "http://b:32400"}},
		{",,,", nil},
	} {
		got := SplitURLList(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("SplitURLList(%q) = %v, want %v", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("SplitURLList(%q) = %v, want %v", tc.in, got, tc.want)
				break
			}
		}
	}
}

func TestLoadSplitsPlexURLList(t *testing.T) {
	t.Setenv("PLEX_URL", "http://a:32400/, http://b:32400")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.PlexURLs) != 2 || c.PlexURLs[0] != "http://a:32400" || c.PlexURLs[1] != "http://b:32400" {
		t.Errorf("plexUrls = %v, want [http://a:32400 http://b:32400]", c.PlexURLs)
	}
	if c.PlexURL != "http://a:32400" {
		t.Errorf("plexUrl = %q, want the first entry", c.PlexURL)
	}
}

func TestPlexURLListFallsBackToSingleURL(t *testing.T) {
	c := &Config{PlexURL: "http://solo:32400"}
	got := c.PlexURLList()
	if len(got) != 1 || got[0] != "http://solo:32400" {
		t.Errorf("PlexURLList() = %v, want the single url", got)
	}
	empty := &Config{}
	if got := empty.PlexURLList(); got != nil {
		t.Errorf("PlexURLList() = %v, want nil for an empty config", got)
	}
}

func TestPresenceTogglesDefaultOn(t *testing.T) {
	os.Unsetenv("SHOW_PROGRESS")
	os.Unsetenv("SHOW_PAUSED")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ShowProgress || !c.ShowPaused {
		t.Errorf("showProgress = %v, showPaused = %v, want both true by default", c.ShowProgress, c.ShowPaused)
	}
}

func TestPresenceTogglesEnvOverride(t *testing.T) {
	t.Setenv("SHOW_PROGRESS", "0")
	t.Setenv("SHOW_PAUSED", "false")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ShowProgress || c.ShowPaused {
		t.Errorf("showProgress = %v, showPaused = %v, want both false", c.ShowProgress, c.ShowPaused)
	}
}

func TestArtRelayDefaultIsOff(t *testing.T) {
	os.Unsetenv("ART_RELAY")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ArtRelay != DefaultArtRelay {
		t.Errorf("ArtRelay = %q, want default %q", c.ArtRelay, DefaultArtRelay)
	}
}

func TestArtRelayEnvOverride(t *testing.T) {
	t.Setenv("ART_RELAY", "off")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ArtRelay != "off" {
		t.Errorf("ArtRelay = %q, want off", c.ArtRelay)
	}
}

func TestValidArtRelay(t *testing.T) {
	for _, mode := range []string{"off", "litterbox"} {
		if !ValidArtRelay(mode) {
			t.Errorf("ValidArtRelay(%q) = false, want true", mode)
		}
	}
	for _, mode := range []string{"", "OFF", "pomf", "catbox", "imgur"} {
		if ValidArtRelay(mode) {
			t.Errorf("ValidArtRelay(%q) = true, want false", mode)
		}
	}
}

func TestPlaybackPriorityDefaultOrder(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"jellyfin_watch", "jellyfin_listen", "plex_watch", "plex_listen"}
	if got := c.PlaybackPriorityList(); !slices.Equal(got, want) {
		t.Errorf("PlaybackPriorityList() = %v, want %v", got, want)
	}
}

func TestPlaybackPriorityListCopies(t *testing.T) {
	// a config built without Load has no stored order and falls back to the
	// shipped default, which must also come back as a copy
	c := &Config{}
	got := c.PlaybackPriorityList()
	got[0] = "mutated"
	if again := c.PlaybackPriorityList(); again[0] != "jellyfin_watch" {
		t.Errorf("mutating the returned slice changed the config: %v", again)
	}
}

func TestSetPlaybackPriority(t *testing.T) {
	c := &Config{}
	order := []string{"plex_listen", "plex_watch", "jellyfin_listen", "jellyfin_watch"}
	c.SetPlaybackPriority(order)
	order[0] = "mutated"
	if got := c.PlaybackPriorityList(); !slices.Equal(got, []string{"plex_listen", "plex_watch", "jellyfin_listen", "jellyfin_watch"}) {
		t.Errorf("PlaybackPriorityList() = %v, want the stored order as a copy", got)
	}
}

func TestValidPlaybackPriority(t *testing.T) {
	if !ValidPlaybackPriority(DefaultPlaybackPriority()) {
		t.Error("the shipped default order should be valid")
	}
	if !ValidPlaybackPriority([]string{"plex_listen", "plex_watch", "jellyfin_listen", "jellyfin_watch"}) {
		t.Error("a reversed permutation should be valid")
	}
	bad := [][]string{
		nil,
		{},
		{"jellyfin_watch"},
		{"jellyfin_watch", "jellyfin_listen", "plex_watch"},
		{"jellyfin_watch", "jellyfin_listen", "plex_watch", "plex_watch"},
		{"jellyfin_watch", "jellyfin_listen", "plex_watch", "jellyfin_watch"},
		{"jellyfin_watch", "jellyfin_listen", "plex_watch", "sonarr"},
	}
	for _, p := range bad {
		if ValidPlaybackPriority(p) {
			t.Errorf("ValidPlaybackPriority(%v) = true, want false", p)
		}
	}
}
