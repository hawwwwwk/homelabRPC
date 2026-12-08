package sources

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

func TestPollPlaybackTiming(t *testing.T) {
	const ticksPerSecond = 10_000_000
	samples := make(chan session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode([]session{<-samples})
	}))
	defer server.Close()
	source := NewJellyfin(&config.Config{JellyfinURL: server.URL, JellyfinAPIKey: "test-key"}, slog.Default())

	reportedAt := time.Now().Add(-time.Minute).UTC()
	initialStart := reportedAt.Add(-8 * time.Minute)
	resumedAt := reportedAt.Add(10 * time.Second)
	seekAt := resumedAt.Add(5 * time.Second)

	for _, sample := range []struct {
		name     string
		seenAt   time.Time
		position int64
		paused   bool
		start    time.Time
	}{
		{name: "playing", seenAt: reportedAt, position: 480, start: initialStart},
		{name: "same position", seenAt: reportedAt.Add(5 * time.Second), position: 480, start: initialStart},
		{name: "paused", seenAt: reportedAt.Add(6 * time.Second), position: 481, paused: true},
		{name: "resumed", seenAt: resumedAt, position: 481, start: resumedAt.Add(-481 * time.Second)},
		{name: "seeked", seenAt: seekAt, position: 600, start: seekAt.Add(-600 * time.Second)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			sess := session{
				ID:               "session",
				NowPlayingItem:   item{ID: "episode", RunTimeTicks: 1420 * ticksPerSecond},
				LastActivityDate: sample.seenAt,
			}
			sess.PlayState.PositionTicks = sample.position * ticksPerSecond
			sess.PlayState.IsPaused = sample.paused
			samples <- sess
			np, err := source.Poll(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if np == nil {
				t.Fatal("expected a now playing item")
			}
			if !np.Start.Equal(sample.start) || np.Duration != 1420*time.Second || np.Paused != sample.paused {
				t.Errorf("got start=%v duration=%v paused=%t; want start=%v duration=23m40s paused=%t",
					np.Start, np.Duration, np.Paused, sample.start, sample.paused)
			}
			if want := server.URL + "/Items/episode/Images/Primary?maxWidth=512"; np.ImageURL != want {
				t.Errorf("image URL = %q; want %q", np.ImageURL, want)
			}
		})
	}
}
