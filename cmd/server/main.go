package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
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
	// settings.json overrides win over env vars, then we validate the result
	prefs, err := settings.New(cfg.DataDir)
	if err != nil {
		log.Error("settings store", "error", err)
		os.Exit(1)
	}
	prefs.Get().General.Apply(cfg)
	if err := cfg.Validate(); err != nil {
		log.Error("config", "error", err)
		os.Exit(1)
	}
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
	jelly := sources.NewJellyfin(cfg, log)

	if pref := prefs.Get().ArtPreference; pref != "" {
		if err := jelly.SetArtPreference(pref); err != nil {
			log.Warn("ignoring saved artwork preference", "preference", pref, "error", err)
		}
	}

	go gw.Run(ctx)
	go pollLoop(ctx, log, oauth, gw, jelly, cfg)

	webSrv := web.New(cfg, oauth, gw, jelly, prefs, log)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// saving general config cancels the context, which shuts the server down
	// and exits; the container's restart policy brings it back with the new
	// settings.json overrides applied
	webSrv.OnRestart(stop)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	log.Info("homelab rpc starting", "addr", cfg.ListenAddr, "data_dir", cfg.DataDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("server", "error", err)
		os.Exit(1)
	}
	// clean shutdown (e.g. after a general-settings restart): exit 0 so the
	// container restart policy brings us right back
}

func pollLoop(ctx context.Context, log *slog.Logger, oauth *discord.OAuth, gw *discord.Gateway, jelly *sources.Source, cfg *config.Config) {
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
	var imageURL, imageAsset string
	var retryImageAt time.Time
	var pauseIcon string
	var retryPauseAt time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			np, err := jelly.Poll(ctx)
			if err != nil {
				log.Warn("jellyfin poll", "error", err)
				continue
			}
			if np == nil {
				gw.SetActivity(nil)
				continue
			}
			showProgress, showPaused := cfg.Presence()
			formats := cfg.Formats()
			listenHover := cfg.ListenHoverMode()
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
			// the pause badge is a small-image overlay; like cover art it
			// goes through the media proxy, raw urls don't resolve
			if cfg.PauseIconURL != "" && pauseIcon == "" && time.Now().After(retryPauseAt) {
				pauseCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				path, err := oauth.ResolveExternalAsset(pauseCtx, cfg.PauseIconURL)
				cancel()
				if err != nil {
					log.Warn("discord pause icon lookup failed", "error", err)
					retryPauseAt = time.Now().Add(time.Minute)
				}
				pauseIcon = path
			}
			gw.SetActivity(buildActivity(activityName(cfg, np), np, imageAsset, pauseIcon, showProgress, showPaused, formats, listenHover))
		}
	}
}

func activityName(cfg *config.Config, np *sources.NowPlaying) string {
	if cfg.ActivityName != "" {
		return cfg.ActivityName
	}
	// read under the config lock: the web ui can rewrite these at runtime
	jellyfinWatching, jellyfinListening, _, _ := cfg.ActivityNames()
	listening := np.MediaType == "Audio" || np.MediaType == "Music"
	if listening {
		return jellyfinListening
	}
	return jellyfinWatching
}

func buildActivity(name string, np *sources.NowPlaying, imageAsset, pauseIcon string, showProgress, showPaused bool, formats config.Formats, listenHover string) *discord.Activity {
	// paused with the paused indicator turned off: clear the presence instead
	// of publishing a stale one (SetActivity(nil) does that)
	if np.Paused && !showPaused {
		return nil
	}
	// the templates are optional: an empty one keeps the lines the source
	// built, a filled one replaces details and/or state
	listening := np.MediaType == "Audio" || np.MediaType == "Music"
	details, state := np.Title, np.State
	if listening {
		if formats.ListenDetails != "" {
			details = applyFormat(formats.ListenDetails, np)
		}
		if formats.ListenState != "" {
			state = applyFormat(formats.ListenState, np)
		}
	} else {
		if formats.WatchDetails != "" {
			details = applyFormat(formats.WatchDetails, np)
		}
		if formats.WatchState != "" {
			state = applyFormat(formats.WatchState, np)
		}
	}
	a := &discord.Activity{
		Name:         name,
		ActivityType: discord.ActivityTypeWatching,
		Details:      details,
		State:        state,
		ImageURL:     np.ImageURL,
	}
	if listening {
		a.ActivityType = discord.ActivityTypeListening
	}
	if np.Paused {
		a.Details += " (paused)"
		// freeze the progress bar at zero (00:00 / 00:00) instead of dropping
		// timestamps entirely, so paused tracks don't show a ticking counter
		if showProgress {
			now := time.Now().UnixMilli()
			a.Timestamps = &discord.Timestamps{Start: now, End: now}
		}
	} else if showProgress && !np.Start.IsZero() {
		ts := &discord.Timestamps{Start: np.Start.UnixMilli()}
		if np.Duration > 0 {
			ts.End = np.Start.Add(np.Duration).UnixMilli()
		}
		a.Timestamps = ts
	}
	// small images render over the corner of the large image, so the pause
	// badge only shows once cover art is available
	var assets discord.Assets
	hasAssets := false
	if imageAsset != "" {
		assets.LargeImage = imageAsset
		// Discord renders large_text as the cover hover and, on listening
		// cards, as a visible third line: one field, so the two always come
		// as a pair and can't be set separately.
		switch {
		case !listening:
			assets.LargeText = np.Title
		case listenHover == "title":
			assets.LargeText = np.Title
		case listenHover == "album":
			assets.LargeText = np.Album
		}
		hasAssets = true
	}
	if np.Paused && pauseIcon != "" {
		assets.SmallImage = pauseIcon
		assets.SmallText = "paused"
		hasAssets = true
	}
	if hasAssets {
		a.Assets = &assets
	}
	return a
}

// applyFormat substitutes the {placeholder} tags in a presence line template.
// Values the source didn't report render as empty strings.
func applyFormat(tpl string, np *sources.NowPlaying) string {
	return strings.NewReplacer(
		"{title}", np.Title,
		"{episode_name}", np.EpisodeName,
		"{artists}", np.Artists,
		"{album}", np.Album,
		"{season}", intOrEmpty(np.Season),
		"{episode}", intOrEmpty(np.EpisodeNum),
		"{year}", intOrEmpty(np.Year),
	).Replace(tpl)
}

func intOrEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}
