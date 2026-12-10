package presence

import (
	"strconv"
	"strings"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

// BadgeIcons holds the small-image badge urls that can render over the corner
// of the cover art: the pause icon, the play icon and the jellyfin / plex logo
// badges. The publisher passes resolved Discord asset keys, while the browser
// preview passes direct image URLs.
type BadgeIcons struct {
	Pause    string
	Play     string
	Logo     string
	PlexLogo string
}

// ForPlayback builds the activity using the current settings. The publisher
// passes Discord asset keys, while the browser preview uses direct image URLs.
func ForPlayback(cfg *config.Config, np *sources.NowPlaying, imageAsset string, icons BadgeIcons) *discord.Activity {
	showProgress, showPaused := cfg.Presence()
	// the cover badge preference lives in the jellyfin section for now, so
	// plex items never get a corner badge regardless of the setting
	badgeMode := cfg.BadgeMode()
	if np.Source == "plex" {
		badgeMode = "off"
	}
	return buildActivity(activityName(cfg, np), np, imageAsset, icons, badgeMode, showProgress, showPaused, cfg.Formats(), cfg.ListenHoverMode())
}

func activityName(cfg *config.Config, np *sources.NowPlaying) string {
	if cfg.ActivityName != "" {
		return cfg.ActivityName
	}
	jellyfinWatching, jellyfinListening, plexWatching, plexListening := cfg.ActivityNames()
	listening := np.MediaType == "Audio" || np.MediaType == "Music"
	if np.Source == "plex" {
		if listening {
			return plexListening
		}
		return plexWatching
	}
	if listening {
		return jellyfinListening
	}
	return jellyfinWatching
}

func buildActivity(name string, np *sources.NowPlaying, imageAsset string, icons BadgeIcons, badgeMode string, showProgress, showPaused bool, formats config.Formats, listenHover string) *discord.Activity {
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
		// Discord uses large_text for both cover hover and the third line
		// on listening cards.
		switch {
		case !listening || listenHover == "title":
			assets.LargeText = np.Title
		case listenHover == "album":
			assets.LargeText = np.Album
		}
		hasAssets = true
	}
	// which badge (if any) sits over the cover corner depends on the cover
	// badge preference
	if small, text := badgeFor(badgeMode, np, icons); small != "" {
		assets.SmallImage = small
		assets.SmallText = text
		hasAssets = true
	}
	if hasAssets {
		a.Assets = &assets
	}
	return a
}

// badgeFor picks the small-image badge for the cover badge preference. An
// empty or unknown mode falls back to the historic pause-only behaviour.
func badgeFor(mode string, np *sources.NowPlaying, icons BadgeIcons) (image, text string) {
	switch mode {
	case "off":
		return "", ""
	case "logo":
		// the logo badge follows the server the item came from
		if np.Source == "plex" {
			return icons.PlexLogo, "plex"
		}
		return icons.Logo, "jellyfin"
	case "playpause":
		if np.Paused {
			return icons.Pause, "paused"
		}
		return icons.Play, "playing"
	default: // "pause"
		if np.Paused {
			return icons.Pause, "paused"
		}
	}
	return "", ""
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
