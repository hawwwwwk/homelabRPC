package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/auth"
	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/presence"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

//go:embed index.html login.html assets
var pages embed.FS

type Server struct {
	cfg       *config.Config
	oauth     *discord.OAuth
	gw        *discord.Gateway
	jelly     *sources.Source
	plex      *sources.PlexSource
	settings  *settings.Store
	log       *slog.Logger
	indexTmpl *template.Template
	loginTmpl *template.Template
	auth      *auth.Manager
	saveMu    sync.Mutex // serializes merging, persisting and applying settings
	// Discord PKCE verifiers stay in the server and are consumed on callback.
	discordLoginMu sync.Mutex
	discordLogins  map[string]discordLogin

	// plexAuth drives the plex.tv pin sign-in flow. it is nil until the caller
	// injects a client (see SetPlexAuth), so the sign-in endpoints report an
	// error instead of crashing when plex auth was never wired up.
	plexAuth plexAuthClient
	// sign holds the in-flight plex sign-in: the pending pin plus the account
	// token, user and discovered servers resolved once the pin is authorized.
	// it is single-user state, guarded by its own mutex.
	sign *plexSignIn
	// device drives the discord device authorization flow (rfc 8628). it is
	// nil when the server was built without an oauth client (some tests), in
	// which case the device endpoints report unavailable.
	device deviceAuthClient
	// restart is invoked after saving general config. env-level values can't
	// be hot-swapped safely, so main cancels the context and docker restarts
	// the container with the new settings.json overrides applied.
	restart func()
	// startedAt is used to show "starting up" instead of red offline states
	// while the gateway and jellyfin checks are still coming up.
	startedAt time.Time
}

type discordLogin struct {
	verifier  string
	expiresAt time.Time
}

// OnRestart registers a callback fired after general config is saved.
func (s *Server) OnRestart(fn func()) { s.restart = fn }

func New(cfg *config.Config, oauth *discord.OAuth, gw *discord.Gateway, jelly *sources.Source, plex *sources.PlexSource, st *settings.Store, log *slog.Logger) *Server {
	indexTmpl, err := template.ParseFS(pages, "index.html")
	if err != nil {
		panic(err)
	}
	loginTmpl, err := template.ParseFS(pages, "login.html")
	if err != nil {
		panic(err)
	}
	// sessions persist in the data dir so restarts keep the browser logged
	// in; if the dir is unusable the dashboard still works, it just forgets
	// logins on restart
	authMgr, err := auth.NewWithFile(cfg.DashboardPassword, cfg.DataDir)
	if err != nil {
		log.Warn("dashboard sessions will not survive restarts", "error", err)
		authMgr = auth.New(cfg.DashboardPassword)
	}
	return &Server{
		cfg: cfg, oauth: oauth, gw: gw, jelly: jelly, plex: plex, settings: st, log: log,
		indexTmpl: indexTmpl, loginTmpl: loginTmpl,
		auth:          authMgr,
		discordLogins: make(map[string]discordLogin), sign: &plexSignIn{}, startedAt: time.Now(),
		device: deviceClient(oauth),
	}
}

// deviceClient adapts the concrete oauth client to the deviceAuthClient
// interface, returning nil (not a typed nil) when oauth itself is nil so the
// device endpoints can report unavailable instead of panicking.
func deviceClient(oauth *discord.OAuth) deviceAuthClient {
	if oauth == nil {
		return nil
	}
	return oauth
}

// SetPlexAuth injects the plex.tv client used by the sign-in endpoints. It is
// called from main once the stable client identifier has been loaded. leaving
// it unset makes the sign-in endpoints report that plex auth is unavailable.
func (s *Server) SetPlexAuth(c plexAuthClient) { s.plexAuth = c }

// SetDeviceAuth injects the device authorization client used by the discord
// device endpoints. mainly for tests; main builds it from the oauth client in
// New.
func (s *Server) SetDeviceAuth(c deviceAuthClient) { s.device = c }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// the public allowlist, and only these:
	//   - the login page and the /assets tree: the stylesheets and the
	//     dashboard scripts. none of it carries secrets, the csrf token is
	//     injected into the protected html only
	//   - the dashboard logout, which only clears a session cookie
	//   - the artwork endpoints: discord fetches them unauthenticated when
	//     rendering the presence card (see handleArt / handlePlexArt)
	//   - the discord oauth callback: discord redirects the browser back to
	//     it and no session cookie travels with that request. the flow is
	//     self-defending through the oauth_state cookie and the pkce
	//     verifiers kept server-side
	// everything else, including every /api route and the discord sign-in
	// endpoints, goes through the session check.
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleDashboardLogin)
	mux.HandleFunc("POST /logout", s.handleDashboardLogout)
	mux.HandleFunc("GET /assets/{path...}", func(w http.ResponseWriter, r *http.Request) {
		// pin the mime types we serve instead of relying on extension
		// sniffing: browsers refuse to execute scripts delivered as
		// anything but a javascript content type
		p := r.PathValue("path")
		switch {
		case strings.HasSuffix(p, ".css"):
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case strings.HasSuffix(p, ".js"):
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		http.ServeFileFS(w, r, pages, "assets/"+p)
	})
	mux.HandleFunc("GET /auth/discord/callback", s.handleCallback)
	mux.HandleFunc("GET /art/{id}", s.handleArt)
	mux.HandleFunc("GET /art/plex/{ratingKey}", s.handlePlexArt)
	mux.HandleFunc("GET /{$}", s.auth.Require(s.handleIndex))
	mux.HandleFunc("GET /auth/discord", s.auth.Require(s.handleLogin))
	mux.HandleFunc("POST /auth/discord/device", s.auth.Require(s.handleDeviceStart))
	mux.HandleFunc("GET /auth/discord/device/status", s.auth.Require(s.handleDeviceStatus))
	mux.HandleFunc("POST /auth/discord/device/cancel", s.auth.Require(s.handleDeviceCancel))
	mux.HandleFunc("GET /auth/discord/device/qr", s.auth.Require(s.handleDeviceQR))
	mux.HandleFunc("POST /auth/logout", s.auth.Require(s.handleLogout))
	mux.HandleFunc("GET /api/status", s.auth.Require(s.handleStatus))
	mux.HandleFunc("POST /api/settings", s.auth.Require(s.handleSettings))
	mux.HandleFunc("GET /api/config", s.auth.Require(s.handleConfigGet))
	mux.HandleFunc("POST /api/config", s.auth.Require(s.handleConfigPost))
	mux.HandleFunc("GET /api/art-preview/{pref}", s.auth.Require(s.handleArtPreview))
	mux.HandleFunc("POST /api/plex/signin", s.auth.Require(s.handlePlexSigninStart))
	mux.HandleFunc("GET /api/plex/signin/status", s.auth.Require(s.handlePlexSigninStatus))
	mux.HandleFunc("POST /api/plex/signin/select", s.auth.Require(s.handlePlexSigninSelect))
	mux.HandleFunc("POST /api/plex/signout", s.auth.Require(s.handlePlexSignout))
	return mux
}

// indexData wraps viewData for the dashboard html render. the csrf token and
// the auth flag only exist for the template: viewData itself stays the json
// payload of /api/status, so the token never leaks into an api response.
type indexData struct {
	viewData
	AuthEnabled bool
	CSRFToken   string
}

// loginData is the render context of the login page. Error carries the
// message shown under the form after a failed or rate-limited attempt; it is
// html-escaped by the template.
type loginData struct {
	Error string
}

type viewData struct {
	Linked bool `json:"linked"`
	// Enabled is the master switch: when off the poll loop does no presence
	// work at all. the ui toggle reads its state back from here
	Enabled        bool   `json:"enabled"`
	UserName       string `json:"userName"`
	UserAvatar     string `json:"userAvatar"`
	GatewayUp      bool   `json:"gatewayUp"`
	LastError      string `json:"lastError"`
	JellyfinOK     bool   `json:"jellyfinOK"`
	JellyfinURL    string `json:"jellyfinURL"`
	JellyfinConfig bool   `json:"jellyfinConfigured"`
	// JellyfinMultiUser feeds the "please fix" aside: the jellyfin server
	// lists more than one user and no username is pinned yet, so the rpc may
	// pick up someone else's playback.
	JellyfinMultiUser bool   `json:"jellyfinMultiUser"`
	PlexOK            bool   `json:"plexOK"`
	PlexURL           string `json:"plexURL"`
	PlexConfigured    bool   `json:"plexConfigured"`
	// PlexLANArt feeds the "please fix" aside: plex is configured, but the
	// servers are only reachable over lan, the art relay is off and no public
	// art url is set, so discord cannot load the artwork.
	PlexLANArt    bool             `json:"plexLANArt"`
	ArtPreference string           `json:"artPreference"`
	ActivityName  string           `json:"activityName"`
	ActivityLine  string           `json:"activityLine"`
	ActivityImage string           `json:"activityImage"`
	Activity      *activityPreview `json:"activity"`
	Version       string           `json:"version"`
	GwState       string           `json:"gwState"`
	JfState       string           `json:"jfState"`
	PlexState     string           `json:"plexState"`
}

type activityPreview struct {
	Listening  bool                `json:"listening"`
	Heading    string              `json:"heading"`
	Name       string              `json:"name"`
	Details    string              `json:"details"`
	State      string              `json:"state"`
	CoverURL   string              `json:"coverUrl"`
	CoverText  string              `json:"coverText"`
	BadgeURL   string              `json:"badgeUrl"`
	BadgeText  string              `json:"badgeText"`
	Timestamps *discord.Timestamps `json:"timestamps"`
}

// startupGrace is how long after boot a disconnected status is treated as
// "starting up" (orange) instead of genuinely broken (red).
const startupGrace = 30 * time.Second

// dotState maps connection flags to a dot class. idle (nothing to publish,
// session intentionally closed) outranks the startup grace window: that is
// the normal state, not a failure. Within the startup grace window, a
// not-yet-connected status is "warn" so the UI shows "starting up..."
// instead of alarming red.
func dotState(connected, idle bool, uptime time.Duration) string {
	switch {
	case connected:
		return "ok"
	case idle:
		return "idle"
	case uptime < startupGrace:
		return "warn"
	default:
		return "bad"
	}
}

func (s *Server) statusData(ctx context.Context) viewData {
	// the status bar shows the name actually in use: the global override when
	// set, otherwise the watching name of whichever source is configured
	name := s.cfg.ActivityName
	if name == "" {
		jellyfinWatching, _, plexWatching, _ := s.cfg.ActivityNames()
		if s.cfg.JellyfinURL != "" {
			name = jellyfinWatching
		} else {
			name = plexWatching
		}
	}
	d := viewData{
		Enabled:        s.cfg.Enabled(),
		JellyfinOK:     s.jelly.Healthy(),
		JellyfinURL:    s.cfg.JellyfinURL,
		JellyfinConfig: s.cfg.JellyfinURL != "" && s.cfg.JellyfinAPIKey != "",
		PlexOK:         s.plex.Healthy(),
		PlexURL:        strings.Join(s.cfg.PlexURLList(), ", "),
		PlexConfigured: len(s.cfg.PlexURLList()) > 0 && s.cfg.PlexToken != "",
		ArtPreference:  s.jelly.ArtPreference(),
		ActivityName:   name,
		Version:        config.Version,
	}
	// the "please fix" aside: flag the jellyfin multi-user issue when the
	// server lists more than one user and no username is pinned yet, since
	// pinning the username resolves it. healthy is checked first so an
	// unreachable server doesn't stall this call
	if d.JellyfinConfig && s.jelly.Healthy() && s.cfg.JellyfinUsername == "" {
		if names, err := s.jelly.Users(ctx); err == nil && len(names) > 1 {
			d.JellyfinMultiUser = true
		}
	}
	// the lan art warning only matters once plex is fully configured, the
	// card would just be noise otherwise. lan verdicts are memoized per url
	if d.PlexConfigured {
		d.PlexLANArt = s.plex.LanArtProblem(ctx)
	}
	if user, ok := s.oauth.User(); ok {
		d.Linked = true
		d.UserName = user.GlobalName
		if d.UserName == "" {
			d.UserName = user.Username
		}
		avatar := s.gw.UserAvatar(user.ID)
		if avatar == "" {
			avatar = user.Avatar
		}
		if id, err := strconv.ParseUint(user.ID, 10, 64); err == nil {
			if avatar != "" {
				d.UserAvatar = fmt.Sprintf("https://cdn.discordapp.com/avatars/%d/%s.png?size=64", id, url.PathEscape(avatar))
			} else {
				d.UserAvatar = fmt.Sprintf("https://cdn.discordapp.com/embed/avatars/%d.png", (id>>22)%6)
			}
		}
	}
	d.GatewayUp = s.gw.Connected()
	d.LastError = s.gw.LastError()
	uptime := time.Since(s.startedAt)
	// with no activity to publish the gateway is intentionally disconnected:
	// that is idle, not offline
	d.GwState = dotState(d.GatewayUp, !s.gw.HasActivity(), uptime)
	d.JfState = dotState(d.JellyfinOK, false, uptime)
	d.PlexState = dotState(d.PlexOK, false, uptime)
	// the preview shows whichever source wins, same merge rule as the poll
	// loop: playing beats paused, priority breaks ties. while the master
	// switch is off nothing is published, so the preview stays empty too
	var np *sources.NowPlaying
	if s.cfg.Enabled() {
		np = sources.SelectByPriority(s.jelly.CurrentPlayback(ctx), s.plex.CurrentPlayback(), s.cfg.PlaybackPriorityList())
	}
	if np == nil {
		return d
	}
	// the preview shows the badges as direct urls, no media proxy needed
	icons := presence.BadgeIcons{
		Pause:    s.cfg.PauseIconURL,
		Play:     s.cfg.PlayIconURL,
		Logo:     s.cfg.JellyfinIconURL,
		PlexLogo: s.cfg.PlexIconURL,
	}
	if a := presence.ForPlayback(s.cfg, np, np.ImageURL, icons); a != nil {
		kind := "Watching"
		heading := "Watching"
		listening := a.ActivityType == discord.ActivityTypeListening
		if listening {
			kind = "Listening"
			heading = "Listening to"
		}
		d.ActivityLine = kind + ": " + a.Details
		if a.State != "" {
			d.ActivityLine += " (" + a.State + ")"
		}
		d.ActivityImage = a.ImageURL
		preview := &activityPreview{
			Listening:  listening,
			Heading:    heading + " " + a.Name,
			Name:       a.Name,
			Details:    a.Details,
			State:      a.State,
			Timestamps: a.Timestamps,
		}
		if a.Assets != nil && a.Assets.LargeImage != "" {
			preview.CoverURL = a.ImageURL
			preview.CoverText = a.Assets.LargeText
			if a.Assets.SmallImage != "" {
				preview.BadgeURL = a.Assets.SmallImage
				preview.BadgeText = a.Assets.SmallText
			}
		}
		d.Activity = preview
	}
	return d
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data := indexData{viewData: s.statusData(r.Context()), AuthEnabled: s.auth.Enabled()}
	if sess, ok := s.auth.Session(r); ok {
		data.CSRFToken = sess.CSRF
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.indexTmpl.Execute(w, data); err != nil {
		s.log.Error("template render", "error", err)
	}
}

// handleLoginPage renders the dashboard login form. it is only reachable
// while auth is on: with auth disabled there is nothing to log into, and an
// already signed-in browser is bounced straight back to the dashboard.
func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if !s.auth.Enabled() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if _, ok := s.auth.Session(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.renderLogin(w, http.StatusOK, loginData{})
}

// handleDashboardLogin checks the submitted password. wrong guesses are
// counted per ip and rate limited; a correct one mints a session and sends
// the browser to the dashboard. the login form itself carries no csrf token:
// there is no session to bind one to yet, and logging someone into an
// attacker-chosen session is not a threat here because every session is
// created fresh server-side and the cookie is httponly.
func (s *Server) handleDashboardLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.Enabled() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !s.auth.AllowLogin(r) {
		s.renderLogin(w, http.StatusTooManyRequests, loginData{Error: "too many wrong guesses, wait a minute and try again"})
		return
	}
	// the password field is the only thing this form needs; cap the body so
	// a giant post cannot turn the login handler into a memory hole
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, http.StatusBadRequest, loginData{Error: "could not read the form"})
		return
	}
	if !s.auth.Login(r.PostFormValue("password")) {
		s.auth.NoteFailedLogin(r)
		s.renderLogin(w, http.StatusUnauthorized, loginData{Error: "wrong password"})
		return
	}
	s.auth.ClearLoginAttempts(r)
	s.auth.NewSession(w, r)
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleDashboardLogout clears the session and its cookie. the discord
// unlink lives at /auth/logout; this is the dashboard's own sign out.
func (s *Server) handleDashboardLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.Logout(w, r)
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) renderLogin(w http.ResponseWriter, status int, data loginData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.loginTmpl.Execute(w, data); err != nil {
		s.log.Error("login template render", "error", err)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.statusData(r.Context()))
}

// handleSettings updates user preferences that apply live: the artwork
// preference, the per-source activity names, and the presence toggles. These
// don't need a restart, so they're merged into settings.json and applied to
// the running config in place. Blank/omitted name fields keep their current
// value. toggles are only touched when included in the request.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ArtPreference         string   `json:"artPreference"`
		JellyfinWatchingName  *string  `json:"jellyfinWatchingName"`
		JellyfinListeningName *string  `json:"jellyfinListeningName"`
		PlexWatchingName      *string  `json:"plexWatchingName"`
		PlexListeningName     *string  `json:"plexListeningName"`
		Enabled               *bool    `json:"enabled"`
		ShowProgress          *bool    `json:"showProgress"`
		ShowPaused            *bool    `json:"showPaused"`
		WatchDetailsFormat    *string  `json:"watchDetailsFormat"`
		WatchStateFormat      *string  `json:"watchStateFormat"`
		ListenDetailsFormat   *string  `json:"listenDetailsFormat"`
		ListenStateFormat     *string  `json:"listenStateFormat"`
		ListenArt             *string  `json:"listenArt"`
		ListenHover           *string  `json:"listenHover"`
		BadgeMode             *string  `json:"badgeMode"`
		PresenceStatus        *string  `json:"presenceStatus"`
		PlaybackPriority      []string `json:"playbackPriority"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	// merge into the stored settings so saving every setting doesn't wipe
	// fields this request didn't mention
	merged := s.settings.Get()
	if req.ArtPreference != "" {
		if !sources.ValidArtPreference(req.ArtPreference) {
			http.Error(w, fmt.Sprintf("unknown artwork preference %q", req.ArtPreference), http.StatusBadRequest)
			return
		}
		merged.ArtPreference = req.ArtPreference
	}
	// stage each name override into the stored settings (blank = keep). the
	// running config is only updated after the save succeeds, so a failed
	// write never leaves cfg ahead of settings.json
	staged := []struct {
		dst *string
		src *string
	}{
		{&merged.General.JellyfinWatchingName, req.JellyfinWatchingName},
		{&merged.General.JellyfinListeningName, req.JellyfinListeningName},
		{&merged.General.PlexWatchingName, req.PlexWatchingName},
		{&merged.General.PlexListeningName, req.PlexListeningName},
	}
	for _, c := range staged {
		if c.src != nil && *c.src != "" {
			*c.dst = *c.src
		}
	}
	// toggles use pointer semantics instead: an included field sets them
	// as-is (false is a valid value), an omitted one keeps the stored setting
	if req.Enabled != nil {
		merged.General.Enabled = req.Enabled
	}
	if req.ShowProgress != nil {
		merged.General.ShowProgress = req.ShowProgress
	}
	if req.ShowPaused != nil {
		merged.General.ShowPaused = req.ShowPaused
	}
	// formats use the same pointer semantics: present means set as-is, so an
	// empty string is a valid value that restores the default lines
	if req.WatchDetailsFormat != nil {
		merged.General.WatchDetailsFormat = req.WatchDetailsFormat
	}
	if req.WatchStateFormat != nil {
		merged.General.WatchStateFormat = req.WatchStateFormat
	}
	if req.ListenDetailsFormat != nil {
		merged.General.ListenDetailsFormat = req.ListenDetailsFormat
	}
	if req.ListenStateFormat != nil {
		merged.General.ListenStateFormat = req.ListenStateFormat
	}
	if req.ListenArt != nil {
		if !sources.ValidListenArt(*req.ListenArt) {
			http.Error(w, fmt.Sprintf("unknown listening artwork mode %q", *req.ListenArt), http.StatusBadRequest)
			return
		}
		merged.General.ListenArt = req.ListenArt
	}
	if req.ListenHover != nil {
		if !sources.ValidListenHover(*req.ListenHover) {
			http.Error(w, fmt.Sprintf("unknown listening hover mode %q", *req.ListenHover), http.StatusBadRequest)
			return
		}
		merged.General.ListenHover = req.ListenHover
	}
	if req.BadgeMode != nil {
		if !config.ValidBadgeMode(*req.BadgeMode) {
			http.Error(w, fmt.Sprintf("unknown cover badge mode %q", *req.BadgeMode), http.StatusBadRequest)
			return
		}
		merged.General.BadgeMode = req.BadgeMode
	}
	if req.PresenceStatus != nil {
		if !config.ValidPresenceStatus(*req.PresenceStatus) {
			http.Error(w, fmt.Sprintf("unknown presence status %q", *req.PresenceStatus), http.StatusBadRequest)
			return
		}
		merged.General.PresenceStatus = req.PresenceStatus
	}
	if req.PlaybackPriority != nil {
		if !config.ValidPlaybackPriority(req.PlaybackPriority) {
			http.Error(w, "playback priority must list each of the four categories exactly once", http.StatusBadRequest)
			return
		}
		merged.General.PlaybackPriority = append([]string(nil), req.PlaybackPriority...)
	}
	if err := s.settings.Set(merged); err != nil {
		s.log.Error("save settings", "error", err)
		http.Error(w, "could not save settings", http.StatusInternalServerError)
		return
	}
	// save succeeded: apply the runtime changes. names go through the config
	// lock so the poll loop never reads a half-applied value
	jellyfinWatching, jellyfinListening, plexWatching, plexListening := s.cfg.ActivityNames()
	if req.JellyfinWatchingName != nil && *req.JellyfinWatchingName != "" {
		jellyfinWatching = *req.JellyfinWatchingName
	}
	if req.JellyfinListeningName != nil && *req.JellyfinListeningName != "" {
		jellyfinListening = *req.JellyfinListeningName
	}
	if req.PlexWatchingName != nil && *req.PlexWatchingName != "" {
		plexWatching = *req.PlexWatchingName
	}
	if req.PlexListeningName != nil && *req.PlexListeningName != "" {
		plexListening = *req.PlexListeningName
	}
	s.cfg.SetActivityNames(jellyfinWatching, jellyfinListening, plexWatching, plexListening)
	showProgress, showPaused := s.cfg.Presence()
	if req.ShowProgress != nil {
		showProgress = *req.ShowProgress
	}
	if req.ShowPaused != nil {
		showPaused = *req.ShowPaused
	}
	s.cfg.SetPresence(showProgress, showPaused)
	formats := s.cfg.Formats()
	if req.WatchDetailsFormat != nil {
		formats.WatchDetails = *req.WatchDetailsFormat
	}
	if req.WatchStateFormat != nil {
		formats.WatchState = *req.WatchStateFormat
	}
	if req.ListenDetailsFormat != nil {
		formats.ListenDetails = *req.ListenDetailsFormat
	}
	if req.ListenStateFormat != nil {
		formats.ListenState = *req.ListenStateFormat
	}
	s.cfg.SetFormats(formats)
	if req.ListenArt != nil {
		s.cfg.SetListenArtMode(*req.ListenArt)
	}
	if req.ListenHover != nil {
		s.cfg.SetListenHoverMode(*req.ListenHover)
	}
	if req.BadgeMode != nil {
		s.cfg.SetBadgeMode(*req.BadgeMode)
	}
	if req.PresenceStatus != nil {
		s.cfg.SetPresenceStatus(*req.PresenceStatus)
		// push it into the live gateway too: a session with an activity
		// re-sends presence immediately, an idle one picks it up on the
		// next identify
		s.gw.SetStatus(*req.PresenceStatus)
	}
	if req.PlaybackPriority != nil {
		s.cfg.SetPlaybackPriority(req.PlaybackPriority)
	}
	if req.Enabled != nil {
		s.cfg.SetEnabled(*req.Enabled)
		// flipping the switch off clears the presence right away instead of
		// waiting for the next poll tick. the gateway skips duplicate
		// updates, so the poll loop repeating the clear is cheap
		if !*req.Enabled {
			s.gw.SetActivity(nil)
		}
	}
	if req.ArtPreference != "" {
		// validated above so this cannot fail. applied only after the write
		// succeeded to keep settings.json and the runtime in sync
		if err := s.jelly.SetArtPreference(req.ArtPreference); err != nil {
			s.log.Warn("art preference saved but not applied", "error", err)
		}
	}
	s.handleStatus(w, r)
}

// configView is what the general settings UI gets. Secret values are never
// sent to the client, only whether one is configured. The nested defaults come
// straight from the shipped config package so the UI's reset buttons never
// hardcode values that can drift from the server.
type configView struct {
	DiscordRedirectURI    string       `json:"discordRedirectUri"`
	DiscordScopes         string       `json:"discordScopes"`
	ActivityName          string       `json:"activityName"`
	JellyfinWatchingName  string       `json:"jellyfinWatchingName"`
	JellyfinListeningName string       `json:"jellyfinListeningName"`
	PlexWatchingName      string       `json:"plexWatchingName"`
	PlexListeningName     string       `json:"plexListeningName"`
	JellyfinURL           string       `json:"jellyfinUrl"`
	JellyfinUsername      string       `json:"jellyfinUsername"`
	PlexURL               string       `json:"plexUrl"`
	PlexUsername          string       `json:"plexUsername"`
	PollIntervalSeconds   int          `json:"pollIntervalSeconds"`
	JellyfinAPIKey        bool         `json:"jellyfinApiKeySet"`
	PlexToken             bool         `json:"plexTokenSet"`
	ShowProgress          bool         `json:"showProgress"`
	ShowPaused            bool         `json:"showPaused"`
	WatchDetailsFormat    string       `json:"watchDetailsFormat"`
	WatchStateFormat      string       `json:"watchStateFormat"`
	ListenDetailsFormat   string       `json:"listenDetailsFormat"`
	ListenStateFormat     string       `json:"listenStateFormat"`
	ListenArt             string       `json:"listenArt"`
	ListenHover           string       `json:"listenHover"`
	BadgeMode             string       `json:"badgeMode"`
	PresenceStatus        string       `json:"presenceStatus"`
	ArtRelay              string       `json:"artRelay"`
	PlaybackPriority      []string     `json:"playbackPriority"`
	Defaults              defaultsview `json:"defaults"`
}

type defaultsview struct {
	DiscordRedirectURI    string   `json:"discordRedirectUri"`
	DiscordScopes         string   `json:"discordScopes"`
	ActivityName          string   `json:"activityName"`
	JellyfinWatchingName  string   `json:"jellyfinWatchingName"`
	JellyfinListeningName string   `json:"jellyfinListeningName"`
	PlexWatchingName      string   `json:"plexWatchingName"`
	PlexListeningName     string   `json:"plexListeningName"`
	PollIntervalSeconds   int      `json:"pollIntervalSeconds"`
	WatchDetailsFormat    string   `json:"watchDetailsFormat"`
	WatchStateFormat      string   `json:"watchStateFormat"`
	ListenDetailsFormat   string   `json:"listenDetailsFormat"`
	ListenStateFormat     string   `json:"listenStateFormat"`
	PresenceStatus        string   `json:"presenceStatus"`
	ArtRelay              string   `json:"artRelay"`
	PlaybackPriority      []string `json:"playbackPriority"`
}

func (s *Server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	jellyfinWatching, jellyfinListening, plexWatching, plexListening := s.cfg.ActivityNames()
	showProgress, showPaused := s.cfg.Presence()
	formats := s.cfg.Formats()
	v := configView{
		DiscordRedirectURI:    s.cfg.DiscordRedirectURI,
		DiscordScopes:         s.cfg.DiscordScopes,
		ActivityName:          s.cfg.ActivityName,
		JellyfinWatchingName:  jellyfinWatching,
		JellyfinListeningName: jellyfinListening,
		PlexWatchingName:      plexWatching,
		PlexListeningName:     plexListening,
		JellyfinURL:           s.cfg.JellyfinURL,
		JellyfinUsername:      s.cfg.JellyfinUsername,
		PlexURL:               strings.Join(s.cfg.PlexURLList(), ", "),
		PlexUsername:          s.cfg.PlexUsername,
		PollIntervalSeconds:   int(s.cfg.PollInterval.Seconds()),
		JellyfinAPIKey:        s.cfg.JellyfinAPIKey != "",
		PlexToken:             s.cfg.PlexToken != "",
		ShowProgress:          showProgress,
		ShowPaused:            showPaused,
		WatchDetailsFormat:    formats.WatchDetails,
		WatchStateFormat:      formats.WatchState,
		ListenDetailsFormat:   formats.ListenDetails,
		ListenStateFormat:     formats.ListenState,
		ListenArt:             s.cfg.ListenArtMode(),
		ListenHover:           s.cfg.ListenHoverMode(),
		BadgeMode:             s.cfg.BadgeMode(),
		PresenceStatus:        s.cfg.PresenceStatus(),
		ArtRelay:              s.cfg.ArtRelay,
		PlaybackPriority:      s.cfg.PlaybackPriorityList(),
		Defaults: defaultsview{
			DiscordRedirectURI:    config.DefaultRedirectURI(s.cfg.ListenAddr),
			DiscordScopes:         config.DefaultScopes,
			ActivityName:          config.DefaultActivityName,
			JellyfinWatchingName:  config.DefaultJellyfinWatchingName,
			JellyfinListeningName: config.DefaultJellyfinListeningName,
			PlexWatchingName:      config.DefaultPlexWatchingName,
			PlexListeningName:     config.DefaultPlexListeningName,
			PollIntervalSeconds:   config.DefaultPollIntervalSeconds,
			WatchDetailsFormat:    config.DefaultWatchDetailsFormat,
			WatchStateFormat:      config.DefaultWatchStateFormat,
			ListenDetailsFormat:   config.DefaultListenDetailsFormat,
			ListenStateFormat:     config.DefaultListenStateFormat,
			PresenceStatus:        config.DefaultPresenceStatus,
			ArtRelay:              config.DefaultArtRelay,
			PlaybackPriority:      config.DefaultPlaybackPriority(),
		},
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// handleConfigPost merges non-empty general settings into settings.json.
// Blank fields mean "keep the current value", which is why secrets are never
// echoed back to the client in the first place. After saving, the server
// restarts so the new env-level values take effect.
func (s *Server) handleConfigPost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DiscordRedirectURI  *string `json:"discordRedirectUri"`
		DiscordScopes       *string `json:"discordScopes"`
		ActivityName        *string `json:"activityName"`
		JellyfinURL         *string `json:"jellyfinUrl"`
		JellyfinAPIKey      *string `json:"jellyfinApiKey"`
		JellyfinUsername    *string `json:"jellyfinUsername"`
		PlexURL             *string `json:"plexUrl"`
		PlexToken           *string `json:"plexToken"`
		PlexUsername        *string `json:"plexUsername"`
		PollIntervalSeconds *int    `json:"pollIntervalSeconds"`
		ArtRelay            *string `json:"artRelay"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.PollIntervalSeconds != nil && *req.PollIntervalSeconds < 0 {
		http.Error(w, "poll interval must not be negative", http.StatusBadRequest)
		return
	}
	if req.ArtRelay != nil && !config.ValidArtRelay(*req.ArtRelay) {
		http.Error(w, fmt.Sprintf("unknown art relay %q", *req.ArtRelay), http.StatusBadRequest)
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	merged := s.settings.Get()
	assign := func(dst *string, src *string) {
		if src != nil && *src != "" {
			*dst = *src
		}
	}
	assign(&merged.General.DiscordRedirectURI, req.DiscordRedirectURI)
	assign(&merged.General.DiscordScopes, req.DiscordScopes)
	assign(&merged.General.JellyfinAPIKey, req.JellyfinAPIKey)
	// the plex url field carries a comma-separated server list. blank keeps the
	// stored value like every other assign field
	if req.PlexURL != nil && *req.PlexURL != "" {
		urls := config.SplitURLList(*req.PlexURL)
		merged.General.PlexURLs = urls
		if len(urls) > 0 {
			merged.General.PlexURL = urls[0]
		} else {
			merged.General.PlexURL = ""
		}
	}
	assign(&merged.General.PlexToken, req.PlexToken)
	// the global activity name, the jellyfin url and the username filters are
	// fields where blank is a valid value (no override / no server / no user
	// filter), so an included field sets them as-is instead of treating blank
	// as "keep"
	if req.ActivityName != nil {
		merged.General.ActivityName = *req.ActivityName
	}
	if req.JellyfinURL != nil {
		merged.General.JellyfinURL = *req.JellyfinURL
	}
	if req.JellyfinUsername != nil {
		merged.General.JellyfinUsername = *req.JellyfinUsername
	}
	if req.PlexUsername != nil {
		merged.General.PlexUsername = *req.PlexUsername
	}
	if req.PollIntervalSeconds != nil && *req.PollIntervalSeconds > 0 {
		merged.General.PollIntervalSeconds = *req.PollIntervalSeconds
	}
	// the art relay is a select in the ui, so an included field always carries
	// a valid backend. pointer semantics keep an omitted one untouched
	if req.ArtRelay != nil {
		merged.General.ArtRelay = req.ArtRelay
	}
	if err := s.settings.Set(merged); err != nil {
		s.log.Error("save general settings", "error", err)
		http.Error(w, "could not save settings", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "saved"})
	if s.restart != nil {
		s.log.Info("general settings saved, restarting")
		go s.restart()
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	state := rand.Text()
	var random [32]byte
	rand.Read(random[:])
	verifier := base64.RawURLEncoding.EncodeToString(random[:])
	now := time.Now()
	expiresAt := now.Add(10 * time.Minute)

	s.discordLoginMu.Lock()
	maps.DeleteFunc(s.discordLogins, func(_ string, login discordLogin) bool {
		return !now.Before(login.expiresAt)
	})
	const maxPendingDiscordLogins = 128
	if len(s.discordLogins) >= maxPendingDiscordLogins {
		s.discordLoginMu.Unlock()
		http.Error(w, "too many pending Discord logins, try again later", http.StatusTooManyRequests)
		return
	}
	s.discordLogins[state] = discordLogin{verifier: verifier, expiresAt: expiresAt}
	s.discordLoginMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Path:     "/",
		Expires:  expiresAt,
	})
	http.Redirect(w, r, s.oauth.AuthorizeURL(state, verifier), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("oauth_state")
	if err != nil || state == "" || cookie.Value != state {
		http.Error(w, "bad or missing state, try linking again", http.StatusBadRequest)
		return
	}
	s.discordLoginMu.Lock()
	login, ok := s.discordLogins[state]
	delete(s.discordLogins, state)
	s.discordLoginMu.Unlock()
	if !ok || !time.Now().Before(login.expiresAt) {
		http.Error(w, "bad or missing state, try linking again", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "oauth_state", Value: "", Path: "/", MaxAge: -1})
	if e := r.URL.Query().Get("error"); e != "" {
		desc := r.URL.Query().Get("error_description")
		http.Error(w, "discord returned an error: "+e+" "+desc, http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing code", http.StatusBadRequest)
		return
	}
	if err := s.oauth.HandleCallback(r.Context(), code, login.verifier); err != nil {
		s.log.Error("oauth callback failed", "error", err)
		http.Error(w, "discord login failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	// token is on disk now, tell the gateway loop to stop idling
	s.gw.Wake()
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.oauth.Logout()
	s.gw.SetActivity(nil)
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleArt serves series artwork padded onto a square transparent canvas.
// This is public by design: discord fetches it unauthenticated when rendering
// the presence card, same as it would fetch the jellyfin url directly.
func (s *Server) handleArt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !isSafeID(id) {
		http.NotFound(w, r)
		return
	}
	data, ctype, err := s.jelly.SeriesArtworkPNG(r.Context(), id)
	if err != nil {
		s.log.Warn("art endpoint", "series", id, "error", err)
		http.Error(w, "artwork unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	_, _ = w.Write(data)
}

// handlePlexArt serves plex artwork padded onto a square transparent canvas.
// The image is fetched from the plex server with the auth token, so this
// endpoint is what keeps the token away from discord. public by design, same
// as handleArt.
func (s *Server) handlePlexArt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("ratingKey")
	if !isSafeID(id) {
		http.NotFound(w, r)
		return
	}
	data, ctype, err := s.plex.SeriesArtworkPNG(r.Context(), id)
	if err != nil {
		s.log.Warn("plex art endpoint", "item", id, "error", err)
		http.Error(w, "artwork unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	_, _ = w.Write(data)
}

// handleArtPreview serves a small sample image (pulled from the fixed sample
// series) showing what the given artwork preference looks like, so the
// settings UI can preview each option before saving.
func (s *Server) handleArtPreview(w http.ResponseWriter, r *http.Request) {
	pref := r.PathValue("pref")
	if !sources.ValidArtPreference(pref) {
		http.NotFound(w, r)
		return
	}
	data, ctype, err := s.jelly.PreviewImage(r.Context(), pref)
	if err != nil {
		s.log.Warn("art preview", "pref", pref, "error", err)
		http.Error(w, "preview unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	_, _ = w.Write(data)
}

func isSafeID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdefABCDEF-", c) {
			return false
		}
	}
	return true
}
