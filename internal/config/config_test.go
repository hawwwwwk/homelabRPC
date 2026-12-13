package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDefaultDiscordClientIDShips(t *testing.T) {
	t.Setenv("DISCORD_CLIENT_ID", "")
	t.Setenv("DISCORD_CLIENT_SECRET", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DiscordClientID != defaultDiscordClientID {
		t.Errorf("clientID = %q, want shipped default %q", c.DiscordClientID, defaultDiscordClientID)
	}
	if c.DiscordClientSecret != "" {
		t.Error("default Discord app should not ship a client secret")
	}
}

func TestEnvOverridesClientID(t *testing.T) {
	t.Setenv("DISCORD_CLIENT_ID", "custom-id")
	t.Setenv("DISCORD_CLIENT_SECRET", "custom-secret")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DiscordClientID != "custom-id" {
		t.Errorf("clientID = %q, want custom-id", c.DiscordClientID)
	}
	if c.DiscordClientSecret != "custom-secret" {
		t.Error("Discord client secret override was not loaded")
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

func TestDashboardPasswordDisabledByDefault(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "")
	t.Setenv("AUTH_PASSWORD_FILE", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DashboardPassword != "" {
		t.Errorf("DashboardPassword = %q, want empty when unset", c.DashboardPassword)
	}
}

func TestDashboardPasswordFromEnv(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "env-pass")
	t.Setenv("AUTH_PASSWORD_FILE", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DashboardPassword != "env-pass" {
		t.Errorf("DashboardPassword = %q, want env-pass", c.DashboardPassword)
	}
}

func TestDashboardPasswordFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	// secret files normally carry a trailing newline; it is not part of the password
	if err := os.WriteFile(path, []byte("file-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUTH_PASSWORD", "")
	t.Setenv("AUTH_PASSWORD_FILE", path)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DashboardPassword != "file-pass" {
		t.Errorf("DashboardPassword = %q, want file-pass", c.DashboardPassword)
	}
}

func TestDashboardPasswordBothSetIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("file-pass"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUTH_PASSWORD", "env-pass")
	t.Setenv("AUTH_PASSWORD_FILE", path)
	if _, err := Load(); err == nil {
		t.Error("setting both AUTH_PASSWORD and AUTH_PASSWORD_FILE should fail")
	}
}

func TestDashboardPasswordEmptyFileIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUTH_PASSWORD", "")
	t.Setenv("AUTH_PASSWORD_FILE", path)
	if _, err := Load(); err == nil {
		t.Error("a whitespace-only secret file should fail")
	}
}

func TestDashboardPasswordMissingFileIsRejected(t *testing.T) {
	t.Setenv("AUTH_PASSWORD", "")
	t.Setenv("AUTH_PASSWORD_FILE", filepath.Join(t.TempDir(), "nope"))
	if _, err := Load(); err == nil {
		t.Error("a missing secret file should fail")
	}
}

func TestDefaultMasterSwitchShipsOn(t *testing.T) {
	t.Setenv("ENABLED", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Enabled() {
		t.Error("master switch = off, want the shipped default on")
	}
}

func TestEnvDisablesMasterSwitch(t *testing.T) {
	t.Setenv("ENABLED", "0")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled() {
		t.Error("master switch = on, want off from ENABLED=0")
	}
}
