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

	go gw.Run(ctx)
	go pollLoop(ctx, log, oauth, gw, jelly, cfg)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           web.New(cfg, oauth, gw, jelly, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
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
}

func pollLoop(ctx context.Context, log *slog.Logger, oauth *discord.OAuth, gw *discord.Gateway, jelly *sources.Source, cfg *config.Config) {
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
	var imageURL, imageAsset string
	var retryImageAt time.Time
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
			gw.SetActivity(buildActivity(cfg.ActivityName, np, imageAsset))
		}
	}
}

func buildActivity(name string, np *sources.NowPlaying, imageAsset string) *discord.Activity {
	a := &discord.Activity{
		Name:         name,
		ActivityType: discord.ActivityTypeWatching,
		Details:      np.Title,
		State:        np.State,
		ImageURL:     np.ImageURL,
	}
	if np.MediaType == "Audio" || np.MediaType == "Music" {
		a.ActivityType = discord.ActivityTypeListening
	}
	if np.Paused {
		if a.State != "" {
			a.State += " · paused"
		} else {
			a.State = "paused"
		}
	}
	if !np.Paused && !np.Start.IsZero() {
		ts := &discord.Timestamps{Start: np.Start.UnixMilli()}
		if np.Duration > 0 {
			ts.End = np.Start.Add(np.Duration).UnixMilli()
		}
		a.Timestamps = ts
	}
	if imageAsset != "" {
		a.Assets = &discord.Assets{LargeImage: imageAsset, LargeText: np.Title}
	}
	return a
}
