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
	go pollLoop(ctx, log, gw, jelly, cfg)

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

func pollLoop(ctx context.Context, log *slog.Logger, gw *discord.Gateway, jelly *sources.Source, cfg *config.Config) {
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()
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
			gw.SetActivity(buildActivity(cfg.ActivityName, np))
		}
	}
}

func buildActivity(name string, np *sources.NowPlaying) *discord.Activity {
	if np == nil {
		return nil
	}
	a := &discord.Activity{
		Name:         name,
		ActivityType: discord.ActivityTypeWatching,
		Details:      np.Title,
		State:        np.State,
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
	if !np.Start.IsZero() {
		ts := &discord.Timestamps{Start: np.Start.UnixMilli()}
		if np.Duration > 0 {
			ts.End = np.Start.Add(np.Duration).UnixMilli()
		}
		a.Timestamps = ts
	}
	if np.ImageURL != "" {
		a.Assets = &discord.Assets{LargeImage: np.ImageURL, LargeText: np.Title}
	}
	return a
}
