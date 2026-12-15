// Package settings stores user-editable preferences that survive restarts.
package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

type Settings struct {
	ArtPreference string          `json:"art_preference"`
	General       GeneralSettings `json:"general,omitempty"`
}

// GeneralSettings holds overrides for values that normally come from env
// vars. Empty fields mean "use the env value", so saving through the web UI
// never wipes configuration the user didn't touch.
type GeneralSettings struct {
	DiscordRedirectURI    string   `json:"discord_redirect_uri,omitempty"`
	DiscordScopes         string   `json:"discord_scopes,omitempty"`
	ActivityName          string   `json:"activity_name,omitempty"`
	JellyfinWatchingName  string   `json:"jellyfin_watching_name,omitempty"`
	JellyfinListeningName string   `json:"jellyfin_listening_name,omitempty"`
	PlexWatchingName      string   `json:"plex_watching_name,omitempty"`
	PlexListeningName     string   `json:"plex_listening_name,omitempty"`
	JellyfinURL           string   `json:"jellyfin_url,omitempty"`
	JellyfinAPIKey        string   `json:"jellyfin_api_key,omitempty"`
	JellyfinUsername      string   `json:"jellyfin_username,omitempty"`
	PlexURL               string   `json:"plex_url,omitempty"`
	PlexURLs              []string `json:"plex_urls,omitempty"`
	PlexToken             string   `json:"plex_token,omitempty"`
	PlexUsername          string   `json:"plex_username,omitempty"`
	PollIntervalSeconds   int      `json:"poll_interval_seconds,omitempty"`
	// pointers so an explicit false survives the json round-trip. nil means
	// "not set", which keeps the shipped default (on)
	Enabled      *bool `json:"enabled,omitempty"`
	ShowProgress *bool `json:"show_progress,omitempty"`
	ShowPaused   *bool `json:"show_paused,omitempty"`
	// pointers for the same reason: an empty string is a valid value (it
	// means "default lines"), so nil has to mean "not set" instead
	WatchDetailsFormat  *string `json:"watch_details_format,omitempty"`
	WatchStateFormat    *string `json:"watch_state_format,omitempty"`
	ListenDetailsFormat *string `json:"listen_details_format,omitempty"`
	ListenStateFormat   *string `json:"listen_state_format,omitempty"`
	ListenArt           *string `json:"listen_art,omitempty"`
	ListenHover         *string `json:"listen_hover,omitempty"`
	BadgeMode           *string `json:"badge_mode,omitempty"`
	// pointer for the same reason: "online" is a valid status, so nil has to
	// mean "not set" instead of reusing the empty string
	PresenceStatus *string `json:"presence_status,omitempty"`
	// pointer for the same reason: "off" is a valid backend, so nil has to
	// mean "not set" instead of reusing the empty string
	ArtRelay *string `json:"art_relay,omitempty"`
	// playback category order, highest priority first. empty means "use the
	// shipped default", so saving never wipes an order the user didn't touch
	PlaybackPriority []string `json:"playback_priority,omitempty"`
}

// Apply overrides the given config with every non-empty setting, mirroring
// the trailing-slash trimming Load does for URLs.
func (g GeneralSettings) Apply(c *config.Config) {
	if g.DiscordRedirectURI != "" {
		c.DiscordRedirectURI = g.DiscordRedirectURI
	}
	if g.DiscordScopes != "" {
		c.DiscordScopes = g.DiscordScopes
	}
	if g.ActivityName != "" {
		c.ActivityName = g.ActivityName
	}
	if g.JellyfinWatchingName != "" {
		c.JellyfinWatchingName = g.JellyfinWatchingName
	}
	if g.JellyfinListeningName != "" {
		c.JellyfinListeningName = g.JellyfinListeningName
	}
	if g.PlexWatchingName != "" {
		c.PlexWatchingName = g.PlexWatchingName
	}
	if g.PlexListeningName != "" {
		c.PlexListeningName = g.PlexListeningName
	}
	if g.JellyfinURL != "" {
		c.JellyfinURL = strings.TrimRight(g.JellyfinURL, "/")
	}
	if g.JellyfinAPIKey != "" {
		c.JellyfinAPIKey = g.JellyfinAPIKey
	}
	if g.JellyfinUsername != "" {
		c.JellyfinUsername = g.JellyfinUsername
	}
	// the server list wins when present, the legacy single url keeps older
	// settings.json files working. either way PlexURL stays the first entry so
	// single-server callers keep seeing a usable value.
	if len(g.PlexURLs) > 0 {
		urls := config.SplitURLList(strings.Join(g.PlexURLs, ","))
		if len(urls) > 0 {
			c.PlexURLs = urls
			c.PlexURL = urls[0]
		}
	} else if g.PlexURL != "" {
		c.PlexURL = strings.TrimRight(g.PlexURL, "/")
		c.PlexURLs = []string{c.PlexURL}
	}
	if g.PlexToken != "" {
		c.PlexToken = g.PlexToken
	}
	if g.PlexUsername != "" {
		c.PlexUsername = g.PlexUsername
	}
	if g.PollIntervalSeconds > 0 {
		c.PollInterval = time.Duration(g.PollIntervalSeconds) * time.Second
	}
	if g.Enabled != nil {
		c.MasterEnabled = *g.Enabled
	}
	if g.ShowProgress != nil {
		c.ShowProgress = *g.ShowProgress
	}
	if g.ShowPaused != nil {
		c.ShowPaused = *g.ShowPaused
	}
	if g.WatchDetailsFormat != nil {
		c.WatchDetailsFormat = *g.WatchDetailsFormat
	}
	if g.WatchStateFormat != nil {
		c.WatchStateFormat = *g.WatchStateFormat
	}
	if g.ListenDetailsFormat != nil {
		c.ListenDetailsFormat = *g.ListenDetailsFormat
	}
	if g.ListenStateFormat != nil {
		c.ListenStateFormat = *g.ListenStateFormat
	}
	if g.ListenArt != nil {
		c.ListenArt = *g.ListenArt
	}
	if g.ListenHover != nil {
		c.ListenHover = *g.ListenHover
	}
	if g.BadgeMode != nil {
		c.Badge = *g.BadgeMode
	}
	if g.PresenceStatus != nil {
		c.SetPresenceStatus(*g.PresenceStatus)
	}
	if g.ArtRelay != nil {
		c.ArtRelay = *g.ArtRelay
	}
	if len(g.PlaybackPriority) > 0 {
		c.PlaybackPriority = append([]string(nil), g.PlaybackPriority...)
	}
}

type Store struct {
	path string
	mu   sync.Mutex
	s    Settings
}

func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &Store{path: filepath.Join(dir, "settings.json")}
	if data, err := os.ReadFile(st.path); err == nil {
		var s Settings
		if json.Unmarshal(data, &s) == nil {
			st.s = s
		}
	}
	return st, nil
}

func (st *Store) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.s
}

func (st *Store) Set(s Settings) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	st.s = s
	return os.WriteFile(st.path, data, 0o600)
}
