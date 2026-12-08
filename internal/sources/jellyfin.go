package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

type NowPlaying struct {
	ItemID    string
	Title     string // main line (movie/series/track name)
	State     string // secondary line (episode info, artist...)
	MediaType string // jellyfin item type: Movie, Episode, Audio, ...
	ImageURL  string // absolute url to primary artwork
	Start     time.Time
	Duration  time.Duration
	Paused    bool
}

type Source struct {
	cfg    *config.Config
	client *http.Client
	log    *slog.Logger

	mu        sync.Mutex
	healthy   bool
	lastKey   string
	lastStart time.Time
}

func NewJellyfin(cfg *config.Config, log *slog.Logger) *Source {
	return &Source{
		cfg:    cfg,
		client: &http.Client{Timeout: 10 * time.Second},
		log:    log,
	}
}

func (s *Source) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthy
}

type item struct {
	ID            string   `json:"Id"`
	Name          string   `json:"Name"`
	Type          string   `json:"Type"`
	SeriesName    string   `json:"SeriesName"`
	IndexNumber   *int     `json:"IndexNumber"`
	EpisodeNumber *int     `json:"EpisodeNumber"`
	RunTimeTicks  int64    `json:"RunTimeTicks"`
	Artists       []string `json:"Artists"`
	Album         string   `json:"Album"`
}

type session struct {
	User struct {
		Name string `json:"Name"`
	} `json:"User"`
	NowPlayingItem item `json:"NowPlayingItem"`
	PlayState      struct {
		PositionTicks int64 `json:"PositionTicks"`
		IsPaused      bool  `json:"IsPaused"`
	} `json:"PlayState"`
	LastActivityDate time.Time `json:"LastActivityDate"`
}

// Poll returns the currently playing item, or nil if nothing is playing.
func (s *Source) Poll(ctx context.Context) (*NowPlaying, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.JellyfinURL+"/sessions", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+s.cfg.JellyfinAPIKey+`"`)

	resp, err := s.client.Do(req)
	if err != nil {
		s.setHealthy(false)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		s.setHealthy(false)
		return nil, fmt.Errorf("jellyfin /sessions: %s: %s", resp.Status, body)
	}
	s.setHealthy(true)

	var sessions []session
	if err := json.NewDecoder(resp.Body).Decode(&sessions); err != nil {
		return nil, fmt.Errorf("jellyfin decode: %w", err)
	}

	// filter to configured user if set, pick the most recently active session
	bestIdx := -1
	var bestActivity time.Time
	for i := range sessions {
		if s.cfg.JellyfinUsername != "" &&
			!strings.EqualFold(sessions[i].User.Name, s.cfg.JellyfinUsername) {
			continue
		}
		if sessions[i].NowPlayingItem.ID == "" {
			continue
		}
		if bestIdx == -1 || sessions[i].LastActivityDate.After(bestActivity) {
			bestIdx = i
			bestActivity = sessions[i].LastActivityDate
		}
	}
	if bestIdx == -1 {
		s.resetTrack()
		return nil, nil
	}

	sess := sessions[bestIdx]
	it := sess.NowPlayingItem
	pos := time.Duration(sess.PlayState.PositionTicks) * 100 * time.Microsecond
	dur := time.Duration(it.RunTimeTicks) * 100 * time.Microsecond

	np := &NowPlaying{
		ItemID:    it.ID,
		MediaType: it.Type,
		Title:     it.Name,
		State:     stateLine(it),
		ImageURL: fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=512&ApiKey=%s",
			s.cfg.JellyfinURL, it.ID, s.cfg.JellyfinAPIKey),
		Duration: dur,
		Paused:   sess.PlayState.IsPaused,
	}
	if it.Type == "Episode" && it.SeriesName != "" {
		np.Title = it.SeriesName
	}

	// keep a stable start time for the same item so timestamps don't jump
	s.mu.Lock()
	if s.lastKey == it.ID && !s.lastStart.IsZero() {
		np.Start = s.lastStart
	} else {
		np.Start = time.Now().Add(-pos)
		s.lastKey = it.ID
		s.lastStart = np.Start
	}
	s.mu.Unlock()

	return np, nil
}

func stateLine(it item) string {
	switch it.Type {
	case "Episode":
		if it.IndexNumber != nil && it.EpisodeNumber != nil {
			ep := fmt.Sprintf("S%02dE%02d", *it.IndexNumber, *it.EpisodeNumber)
			if it.Name != "" {
				return ep + " · " + it.Name
			}
			return ep
		}
	case "Audio":
		if len(it.Artists) > 0 {
			if it.Album != "" {
				return strings.Join(it.Artists, ", ") + " · " + it.Album
			}
			return strings.Join(it.Artists, ", ")
		}
	}
	return ""
}

func (s *Source) setHealthy(b bool) {
	s.mu.Lock()
	s.healthy = b
	s.mu.Unlock()
}

func (s *Source) resetTrack() {
	s.mu.Lock()
	s.lastKey = ""
	s.lastStart = time.Time{}
	s.mu.Unlock()
}
