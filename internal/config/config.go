package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultDiscordClientID = "1579962581974646997"

// defaultPauseIconURL ships with the container: the pause badge shown as the
// small image while playback is paused, served from the repo's main branch.
// override with PAUSE_ICON_URL.
const defaultPauseIconURL = "https://raw.githubusercontent.com/hawwwwwk/homelabRPC/main/assets/pause.png"

// defaultPlayIconURL, defaultJellyfinIconURL and defaultPlexIconURL ship with
// the container too: the play badge shown while playing in play/pause mode and
// the jellyfin / plex logo badges, also served from the repo's main branch.
// Override with PLAY_ICON_URL, JELLYFIN_ICON_URL and PLEX_ICON_URL.
const (
	defaultPlayIconURL     = "https://raw.githubusercontent.com/hawwwwwk/homelabRPC/main/assets/play.png"
	defaultJellyfinIconURL = "https://raw.githubusercontent.com/hawwwwwk/homelabRPC/main/assets/jellyfin.png"
	defaultPlexIconURL     = "https://raw.githubusercontent.com/hawwwwwk/homelabRPC/main/assets/plex.png"
)

// Version is the shipped client version, shown in the web ui. Bumped only
// on branch merges or major changes, not every commit.
const Version = "0.6.0"

// Shipped defaults for the general settings. The web UI offers a
// reset-to-default button for each of these, so they are exported and served
// via the config endpoint instead of being duplicated in the frontend.
const (
	DefaultActivityName          = ""
	DefaultJellyfinWatchingName  = "Jellyfin"
	DefaultJellyfinListeningName = "Jellyfin"
	DefaultPlexWatchingName      = "Plex"
	DefaultPlexListeningName     = "Plexamp"
	DefaultScopes                = "openid sdk.social_layer_presence"
	DefaultPollIntervalSeconds   = 5
	DefaultListenArt             = "album"
	DefaultListenHover           = "off"
	// the cover badge preference: "off", "logo", "pause" or "playpause"
	DefaultBadgeMode = "pause"
	// the presence status published alongside activity updates. discord's
	// social-layer gateway requires a status on every update, so the rpc
	// publishes the one the user picked instead of forcing a status
	DefaultPresenceStatus = "online"
	// where artwork from lan-only media servers is uploaded so discord can
	// fetch it: "litterbox" or "off", opt-in so nothing uploads unless asked
	DefaultArtRelay = "off"
	// the web ui shows these as the default template text. saving them
	// unchanged maps back to an empty template so media without the
	// placeholders (e.g. movies) keep their empty default lines
	DefaultWatchDetailsFormat  = "{title}"
	DefaultWatchStateFormat    = "S{season}E{episode} | {episode_name}"
	DefaultListenDetailsFormat = "{title}"
	DefaultListenStateFormat   = "{artists} | {album}"
)

// DefaultPlaybackPriority is the shipped order of the four categories that
// compete for the discord slot: jellyfin watching first, then jellyfin
// listening, plex watching, plex listening. the web ui can reorder them at
// runtime and the order persists in settings.json.
func DefaultPlaybackPriority() []string {
	return []string{"jellyfin_watch", "jellyfin_listen", "plex_watch", "plex_listen"}
}

type Config struct {
	ListenAddr          string
	DataDir             string
	DiscordClientID     string
	DiscordClientSecret string
	DiscordRedirectURI  string
	DiscordScopes       string
	PauseIconURL        string // public image shown as the small image while paused
	PlayIconURL         string // public play badge shown while playing in play/pause mode
	JellyfinIconURL     string // public jellyfin logo badge
	PlexIconURL         string // public plex logo badge
	ActivityName        string
	// nameMu guards the four per-source activity-name overrides below: the web
	// ui rewrites them at runtime while the poll loop and status handlers read
	// them, so plain field access would be a data race.
	nameMu                sync.RWMutex
	JellyfinWatchingName  string
	JellyfinListeningName string
	PlexWatchingName      string
	PlexListeningName     string
	JellyfinURL           string
	JellyfinAPIKey        string
	JellyfinUsername      string
	PlexURL               string   // first configured plex server, kept for single-server callers
	PlexURLs              []string // all plex servers to read sessions from, PLEX_URL split on commas
	PlexToken             string   // plex auth token, sent as the X-Plex-Token header
	PlexUsername          string
	PublicArtURL          string // public base url of this server, for padded artwork
	// where artwork from lan-only media servers is uploaded so discord can
	// fetch it: "litterbox" or "off". read once at startup (the relay is
	// built with the source), so changes apply on restart.
	ArtRelay     string
	PollInterval time.Duration
	Debug        bool

	// toggleMu guards the presence toggles, the cover badge mode and the
	// master switch below: the web ui rewrites them at runtime while the
	// poll loop reads them, same deal as nameMu.
	toggleMu      sync.RWMutex
	MasterEnabled bool   // master on/off switch: off stops all presence work
	ShowProgress  bool   // include playback timestamps in the presence
	ShowPaused    bool   // keep publishing presence while paused
	Badge         string // cover badge preference: "off", "logo", "pause" or "playpause"
	// Status is the presence status published with activity updates:
	// "online", "dnd" or "idle". discord requires one on every
	// update, so the dashboard lets the user pick the one that matches their
	// real status instead of the rpc forcing online
	Status string

	// fmtMu guards the presence line templates and the listening artwork
	// mode: the web ui rewrites them at runtime while the poll loop reads
	// them, same deal as nameMu. Empty format strings mean "use the default
	// lines the source builds".
	fmtMu               sync.RWMutex
	WatchDetailsFormat  string
	WatchStateFormat    string
	ListenDetailsFormat string
	ListenStateFormat   string
	ListenArt           string // "album" or "artist"
	ListenHover         string // "off", "title" or "album": cover hover / third line on listening cards

	// prioMu guards the playback priority order below: the web ui rewrites
	// it at runtime while the poll loop reads it, same deal as nameMu.
	prioMu           sync.RWMutex
	PlaybackPriority []string // category order, highest priority first

	// DashboardPassword, when non-empty, enables the dashboard login. It is
	// resolved once at Load from AUTH_PASSWORD or AUTH_PASSWORD_FILE and is
	// deliberately not part of settings.json: the password only ever comes
	// from the environment or a docker secret.
	DashboardPassword string
}

// Formats holds the four presence line templates (empty = default behavior).
type Formats struct {
	WatchDetails  string
	WatchState    string
	ListenDetails string
	ListenState   string
}

func Load() (*Config, error) {
	listenAddr := env("LISTEN_ADDR", ":8097")
	plexURLs := SplitURLList(os.Getenv("PLEX_URL"))
	dashPass, err := loadDashboardPassword()
	if err != nil {
		return nil, err
	}
	c := &Config{
		ListenAddr:            listenAddr,
		DataDir:               env("DATA_DIR", "/data"),
		DiscordClientID:       env("DISCORD_CLIENT_ID", defaultDiscordClientID),
		DiscordClientSecret:   os.Getenv("DISCORD_CLIENT_SECRET"),
		DiscordRedirectURI:    env("DISCORD_REDIRECT_URI", DefaultRedirectURI(listenAddr)),
		DiscordScopes:         env("DISCORD_SCOPES", DefaultScopes),
		PauseIconURL:          env("PAUSE_ICON_URL", defaultPauseIconURL),
		PlayIconURL:           env("PLAY_ICON_URL", defaultPlayIconURL),
		JellyfinIconURL:       env("JELLYFIN_ICON_URL", defaultJellyfinIconURL),
		PlexIconURL:           env("PLEX_ICON_URL", defaultPlexIconURL),
		Badge:                 env("BADGE_MODE", DefaultBadgeMode),
		Status:                env("PRESENCE_STATUS", DefaultPresenceStatus),
		MasterEnabled:         envBool("ENABLED", true),
		ActivityName:          os.Getenv("ACTIVITY_NAME"),
		JellyfinWatchingName:  env("JELLYFIN_WATCHING_NAME", DefaultJellyfinWatchingName),
		JellyfinListeningName: env("JELLYFIN_LISTENING_NAME", DefaultJellyfinListeningName),
		PlexWatchingName:      env("PLEX_WATCHING_NAME", DefaultPlexWatchingName),
		PlexListeningName:     env("PLEX_LISTENING_NAME", DefaultPlexListeningName),
		JellyfinURL:           strings.TrimRight(os.Getenv("JELLYFIN_URL"), "/"),
		JellyfinAPIKey:        os.Getenv("JELLYFIN_API_KEY"),
		JellyfinUsername:      os.Getenv("JELLYFIN_USERNAME"),
		PlexURL:               firstURL(plexURLs),
		PlexURLs:              plexURLs,
		PlexToken:             os.Getenv("PLEX_TOKEN"),
		PlexUsername:          os.Getenv("PLEX_USERNAME"),
		PublicArtURL:          strings.TrimRight(os.Getenv("PUBLIC_ART_URL"), "/"),
		ArtRelay:              env("ART_RELAY", DefaultArtRelay),
		PollInterval:          time.Duration(envInt("POLL_INTERVAL_SECONDS", DefaultPollIntervalSeconds)) * time.Second,
		Debug:                 env("DISCORD_DEBUG", "0") == "1",
		ShowProgress:          envBool("SHOW_PROGRESS", true),
		ShowPaused:            envBool("SHOW_PAUSED", true),
		ListenArt:             env("LISTEN_ART", DefaultListenArt),
		ListenHover:           env("LISTEN_HOVER", DefaultListenHover),
		PlaybackPriority:      DefaultPlaybackPriority(),
		DashboardPassword:     dashPass,
	}
	return c, nil
}

// loadDashboardPassword resolves the optional dashboard login password. it
// comes from AUTH_PASSWORD directly or from AUTH_PASSWORD_FILE, the classic
// docker secret mount. setting both is rejected, and so is a secret file that
// cannot be read or holds nothing but whitespace. an empty result disables
// dashboard auth entirely, which Load reports without an error: the warning
// about the open dashboard is logged at startup instead.
func loadDashboardPassword() (string, error) {
	inline := os.Getenv("AUTH_PASSWORD")
	file := os.Getenv("AUTH_PASSWORD_FILE")
	if inline != "" && file != "" {
		return "", errors.New("set only one of AUTH_PASSWORD and AUTH_PASSWORD_FILE, not both")
	}
	if file == "" {
		return inline, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("reading AUTH_PASSWORD_FILE: %w", err)
	}
	// secret files usually end in a newline, which is not part of the password
	pass := strings.TrimSpace(string(data))
	if pass == "" {
		return "", errors.New("AUTH_PASSWORD_FILE is empty")
	}
	return pass, nil
}

// SplitURLList splits a comma-separated list of server urls, trims trailing
// slashes and drops empty entries. order is preserved.
func SplitURLList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if u := strings.TrimRight(strings.TrimSpace(part), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func firstURL(urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// PlexURLList returns every configured plex server url, falling back to the
// legacy single-url field when the list is empty.
func (c *Config) PlexURLList() []string {
	if len(c.PlexURLs) > 0 {
		return c.PlexURLs
	}
	if c.PlexURL != "" {
		return []string{c.PlexURL}
	}
	return nil
}

// ActivityNames returns the four per-source activity-name overrides. The web
// ui rewrites them at runtime while the poll loop reads them, so callers go
// through here instead of touching the fields directly.
func (c *Config) ActivityNames() (jellyfinWatching, jellyfinListening, plexWatching, plexListening string) {
	c.nameMu.RLock()
	defer c.nameMu.RUnlock()
	return c.JellyfinWatchingName, c.JellyfinListeningName, c.PlexWatchingName, c.PlexListeningName
}

// SetActivityNames replaces the four per-source activity-name overrides under
// the config lock.
func (c *Config) SetActivityNames(jellyfinWatching, jellyfinListening, plexWatching, plexListening string) {
	c.nameMu.Lock()
	defer c.nameMu.Unlock()
	c.JellyfinWatchingName = jellyfinWatching
	c.JellyfinListeningName = jellyfinListening
	c.PlexWatchingName = plexWatching
	c.PlexListeningName = plexListening
}

// Enabled reports the master switch. When it is off the poll loop stops
// polling the media servers and the presence gets cleared, so the web ui
// can rewrite it at runtime while those read it, same deal as the rest of
// the toggleMu fields.
func (c *Config) Enabled() bool {
	c.toggleMu.RLock()
	defer c.toggleMu.RUnlock()
	return c.MasterEnabled
}

// SetEnabled replaces the master switch under the config lock.
func (c *Config) SetEnabled(on bool) {
	c.toggleMu.Lock()
	defer c.toggleMu.Unlock()
	c.MasterEnabled = on
}

// Presence returns the two presence toggles (progress timestamps and the
// paused indicator). The web ui can rewrite them at runtime while the poll
// loop reads them, so callers go through here instead of touching the fields.
func (c *Config) Presence() (showProgress, showPaused bool) {
	c.toggleMu.RLock()
	defer c.toggleMu.RUnlock()
	return c.ShowProgress, c.ShowPaused
}

// SetPresence replaces the two presence toggles under the config lock.
func (c *Config) SetPresence(showProgress, showPaused bool) {
	c.toggleMu.Lock()
	defer c.toggleMu.Unlock()
	c.ShowProgress = showProgress
	c.ShowPaused = showPaused
}

// BadgeMode returns the cover badge preference ("off", "logo", "pause" or
// "playpause"). The web ui can rewrite it at runtime while the poll loop
// reads it, so callers go through here instead of touching the field.
func (c *Config) BadgeMode() string {
	c.toggleMu.RLock()
	defer c.toggleMu.RUnlock()
	return c.Badge
}

// SetBadgeMode replaces the cover badge preference under the config lock.
func (c *Config) SetBadgeMode(mode string) {
	c.toggleMu.Lock()
	defer c.toggleMu.Unlock()
	c.Badge = mode
}

// ValidBadgeMode reports whether mode is one of the known cover badge modes.
func ValidBadgeMode(mode string) bool {
	return mode == "off" || mode == "logo" || mode == "pause" || mode == "playpause"
}

// PresenceStatus returns the presence status published with activity updates.
// The web ui can rewrite it at runtime while the gateway reads it, so callers
// go through here instead of touching the field.
func (c *Config) PresenceStatus() string {
	c.toggleMu.RLock()
	defer c.toggleMu.RUnlock()
	return c.Status
}

// SetPresenceStatus replaces the presence status under the config lock.
func (c *Config) SetPresenceStatus(status string) {
	c.toggleMu.Lock()
	defer c.toggleMu.Unlock()
	c.Status = status
}

// ValidPresenceStatus reports whether status is one of the statuses the
// gateway accepts on a presence update.
func ValidPresenceStatus(status string) bool {
	switch status {
	case "online", "dnd", "idle":
		return true
	default:
		return false
	}
}

// ValidArtRelay reports whether mode is one of the known art relay backends.
func ValidArtRelay(mode string) bool {
	return mode == "off" || mode == "litterbox"
}

// Formats returns the four presence line templates under the config lock.
func (c *Config) Formats() Formats {
	c.fmtMu.RLock()
	defer c.fmtMu.RUnlock()
	return Formats{
		WatchDetails:  c.WatchDetailsFormat,
		WatchState:    c.WatchStateFormat,
		ListenDetails: c.ListenDetailsFormat,
		ListenState:   c.ListenStateFormat,
	}
}

// SetFormats replaces the presence line templates under the config lock.
func (c *Config) SetFormats(f Formats) {
	c.fmtMu.Lock()
	defer c.fmtMu.Unlock()
	c.WatchDetailsFormat = f.WatchDetails
	c.WatchStateFormat = f.WatchState
	c.ListenDetailsFormat = f.ListenDetails
	c.ListenStateFormat = f.ListenState
}

// ListenArtMode returns the listening artwork preference ("album"/"artist").
func (c *Config) ListenArtMode() string {
	c.fmtMu.RLock()
	defer c.fmtMu.RUnlock()
	return c.ListenArt
}

// SetListenArtMode replaces the listening artwork preference under the lock.
func (c *Config) SetListenArtMode(mode string) {
	c.fmtMu.Lock()
	defer c.fmtMu.Unlock()
	c.ListenArt = mode
}

// ListenHoverMode returns the listening hover / third line preference
// ("off", "title" or "album").
func (c *Config) ListenHoverMode() string {
	c.fmtMu.RLock()
	defer c.fmtMu.RUnlock()
	return c.ListenHover
}

// SetListenHoverMode replaces the listening hover preference under the lock.
func (c *Config) SetListenHoverMode(mode string) {
	c.fmtMu.Lock()
	defer c.fmtMu.Unlock()
	c.ListenHover = mode
}

// PlaybackPriorityList returns the playback category priority order, highest
// priority first. The web ui rewrites it at runtime while the poll loop reads
// it, so callers go through here instead of touching the field. The result is
// a copy: mutating it never affects the config. An empty stored order falls
// back to the shipped default so configs built without Load still work.
func (c *Config) PlaybackPriorityList() []string {
	c.prioMu.RLock()
	defer c.prioMu.RUnlock()
	if len(c.PlaybackPriority) == 0 {
		return DefaultPlaybackPriority()
	}
	return append([]string(nil), c.PlaybackPriority...)
}

// SetPlaybackPriority replaces the playback category priority order under the
// config lock. The slice is copied, so the caller keeps ownership of it.
func (c *Config) SetPlaybackPriority(p []string) {
	c.prioMu.Lock()
	defer c.prioMu.Unlock()
	c.PlaybackPriority = append([]string(nil), p...)
}

// ValidPlaybackPriority reports whether p is a permutation of the four known
// categories, each listed exactly once.
func ValidPlaybackPriority(p []string) bool {
	if len(p) != 4 {
		return false
	}
	seen := map[string]bool{}
	for _, k := range p {
		if seen[k] {
			return false
		}
		switch k {
		case "jellyfin_watch", "jellyfin_listen", "plex_watch", "plex_listen":
		default:
			return false
		}
		seen[k] = true
	}
	return true
}

// DefaultRedirectURI builds the oauth callback url from the listen port, so
// changing LISTEN_ADDR alone is enough and the two never drift apart.
func DefaultRedirectURI(listenAddr string) string {
	port := listenAddr
	if i := strings.LastIndex(port, ":"); i >= 0 {
		port = port[i+1:]
	}
	if port == "" {
		port = "8097"
	}
	return "http://localhost:" + port + "/auth/discord/callback"
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// envBool parses "1"/"true"/"yes"/"on" as true and everything else as false,
// falling back to def when the variable is unset.
func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
