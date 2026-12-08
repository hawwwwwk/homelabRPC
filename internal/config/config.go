package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr          string
	DataDir             string
	DiscordClientID     string
	DiscordClientSecret string
	DiscordRedirectURI  string
	DiscordScopes       string
	ActivityName        string
	JellyfinURL         string
	JellyfinAPIKey      string
	JellyfinUsername    string
	PollInterval        time.Duration
	Debug               bool
}

func Load() (*Config, error) {
	c := &Config{
		ListenAddr:          env("LISTEN_ADDR", ":8097"),
		DataDir:             env("DATA_DIR", "/data"),
		DiscordClientID:     os.Getenv("DISCORD_CLIENT_ID"),
		DiscordClientSecret: os.Getenv("DISCORD_CLIENT_SECRET"),
		DiscordRedirectURI:  env("DISCORD_REDIRECT_URI", "http://localhost:8097/auth/discord/callback"),
		DiscordScopes:       env("DISCORD_SCOPES", "openid sdk.social_layer_presence"),
		ActivityName:        env("ACTIVITY_NAME", "Jellyfin"),
		JellyfinURL:         strings.TrimRight(os.Getenv("JELLYFIN_URL"), "/"),
		JellyfinAPIKey:      os.Getenv("JELLYFIN_API_KEY"),
		JellyfinUsername:    os.Getenv("JELLYFIN_USERNAME"),
		PollInterval:        time.Duration(envInt("POLL_INTERVAL_SECONDS", 5)) * time.Second,
		Debug:               env("DISCORD_DEBUG", "0") == "1",
	}

	var missing []string
	if c.DiscordClientID == "" {
		missing = append(missing, "DISCORD_CLIENT_ID")
	}
	if c.DiscordClientSecret == "" {
		missing = append(missing, "DISCORD_CLIENT_SECRET")
	}
	if c.JellyfinURL == "" {
		missing = append(missing, "JELLYFIN_URL")
	}
	if c.JellyfinAPIKey == "" {
		missing = append(missing, "JELLYFIN_API_KEY")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}
	if c.PollInterval < time.Second {
		c.PollInterval = time.Second
	}
	return c, nil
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
