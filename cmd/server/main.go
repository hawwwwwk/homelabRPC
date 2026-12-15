package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/plexauth"
	"github.com/hawwwwwk/homelabRPC/internal/presence"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
	"github.com/hawwwwwk/homelabRPC/internal/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		log.Error("config", "error", err)
		os.Exit(1)
	}
	// settings.json overrides win over env vars
	prefs, err := settings.New(cfg.DataDir)
	if err != nil {
		log.Error("settings store", "error", err)
		os.Exit(1)
	}
	prefs.Get().General.Apply(cfg)
	cfg.PollInterval = max(time.Second, cfg.PollInterval)
	if cfg.Debug {
		log = slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
			Level: slog.LevelDebug,
		}))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := tokens.New(cfg.DataDir)
	if err != nil {
		log.Error("token store", "error", err)
		os.Exit(1)
	}

	oauth := discord.NewOAuth(cfg, store, log)
	gw := discord.NewGateway(oauth, cfg.DiscordClientID, cfg.Debug, log)
	// settings.json may override the env default; push the resolved choice
	// into the gateway before the run loop starts
	gw.SetStatus(cfg.PresenceStatus())
	jelly := sources.NewJellyfin(cfg, log)
	plex := sources.NewPlex(cfg, log)

	if pref := prefs.Get().ArtPreference; pref != "" {
		if err := jelly.SetArtPreference(pref); err != nil {
			log.Warn("ignoring saved artwork preference", "preference", pref, "error", err)
		}
	}

	go gw.Run(ctx)
	go pollLoop(ctx, log, oauth, gw, jelly, plex, cfg)

	webSrv := web.New(cfg, oauth, gw, jelly, plex, prefs, log)

	// the plex sign-in flow needs a stable client identifier. if it can't be
	// loaded the rest of the app still runs, just without plex sign in
	if clientID, err := plexauth.LoadOrCreateClientID(cfg.DataDir); err != nil {
		log.Warn("plex sign in disabled, could not load client id", "error", err)
	} else {
		webSrv.SetPlexAuth(plexauth.New(clientID))
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// saving general config cancels the context, which shuts the server down
	// and exits. the container's restart policy brings it back with the new
	// settings.json overrides applied
	webSrv.OnRestart(stop)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	log.Info("homelab rpc starting", "addr", cfg.ListenAddr, "data_dir", cfg.DataDir)
	// never log the password itself, only whether the login is armed. the
	// disabled case gets a loud warning: an open dashboard on a reachable
	// port exposes settings changes and the linked media servers
	if cfg.DashboardPassword == "" {
		log.Warn("dashboard auth is disabled: anyone who can reach this port can use the dashboard and change settings. set AUTH_PASSWORD or AUTH_PASSWORD_FILE to require a login")
	} else {
		log.Info("dashboard auth enabled")
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("server", "error", err)
		os.Exit(1)
	}
	// clean shutdown (e.g. after a general-settings restart): exit 0 so the
	// container restart policy brings us right back
}

func pollLoop(ctx context.Context, log *slog.Logger, oauth *discord.OAuth, gw *discord.Gateway, jelly *sources.Source, plex *sources.PlexSource, cfg *config.Config) {
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
	var imageURL, imageAsset string
	var retryImageAt time.Time
	// the badges are small-image overlays. like cover art they go through
	// the media proxy, raw urls don't resolve
	badges := []badgeAsset{
		{url: cfg.PauseIconURL},
		{url: cfg.PlayIconURL},
		{url: cfg.JellyfinIconURL},
		{url: cfg.PlexIconURL},
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// master switch off: stop polling the media servers and keep
			// the presence clear. the cached image state is kept, so
			// re-enabling while the same item plays needs no fresh
			// artwork lookup
			if !cfg.Enabled() {
				gw.SetActivity(nil)
				continue
			}
			// both sources are polled every tick. a failing one is skipped
			// for this tick instead of clearing the presence
			var jnp, pnp *sources.NowPlaying
			if cfg.JellyfinURL != "" && cfg.JellyfinAPIKey != "" {
				var err error
				if jnp, err = jelly.Poll(ctx); err != nil {
					log.Warn("jellyfin poll", "error", err)
				}
			}
			if cfg.PlexURL != "" && cfg.PlexToken != "" {
				var err error
				if pnp, err = plex.Poll(ctx); err != nil {
					log.Warn("plex poll", "error", err)
				}
			}
			np := sources.SelectByPriority(jnp, pnp, cfg.PlaybackPriorityList())
			if np == nil {
				gw.SetActivity(nil)
				continue
			}
			if np.ImageURL != imageURL {
				imageURL, imageAsset = np.ImageURL, ""
				retryImageAt = time.Time{}
			}
			if imageURL != "" && imageAsset == "" && time.Now().After(retryImageAt) {
				imageCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				path, err := oauth.ResolveExternalAsset(imageCtx, imageURL)
				cancel()
				if err != nil {
					log.Warn("discord cover art lookup failed", "error", err)
					retryImageAt = time.Now().Add(time.Minute)
				}
				imageAsset = path
			}
			for i := range badges {
				badges[i].resolve(ctx, oauth, log)
			}
			gw.SetActivity(presence.ForPlayback(cfg, np, imageAsset, presence.BadgeIcons{
				Pause:    badges[0].asset,
				Play:     badges[1].asset,
				Logo:     badges[2].asset,
				PlexLogo: badges[3].asset,
			}))
		}
	}
}

// badgeAsset caches one resolved small-image badge. The urls come from config
// and only change on restart, so one lookup per url is enough. failures retry
// after a minute.
type badgeAsset struct {
	url   string
	asset string
	retry time.Time
}

func (b *badgeAsset) resolve(ctx context.Context, oauth *discord.OAuth, log *slog.Logger) {
	if b.url == "" || b.asset != "" || time.Now().Before(b.retry) {
		return
	}
	resolveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	path, err := oauth.ResolveExternalAsset(resolveCtx, b.url)
	if err != nil {
		log.Warn("discord badge icon lookup failed", "url", b.url, "error", err)
		b.retry = time.Now().Add(time.Minute)
		return
	}
	b.asset = path
}
