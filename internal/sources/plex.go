package sources

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

// plexSession is one entry of the plex /status/sessions feed. plex reports
// movies and episodes as <Video> elements and music as <Track> elements; the
// title fields mean different things per kind: grandparentTitle is the series
// (episode) or the artist (track), parentTitle the album (track), parentIndex
// the season (episode), index the episode or track number. Durations and
// positions are milliseconds, unlike jellyfin's 100ns ticks.
type plexSession struct {
	RatingKey string `xml:"ratingKey,attr"`
	Type      string `xml:"type,attr"`
	Title     string `xml:"title,attr"`
	// series info, episodes only
	GrandparentTitle     string `xml:"grandparentTitle,attr"`
	GrandparentRatingKey string `xml:"grandparentRatingKey,attr"`
	GrandparentThumb     string `xml:"grandparentThumb,attr"`
	// album info, tracks only
	ParentTitle string `xml:"parentTitle,attr"`
	ParentIndex int    `xml:"parentIndex,attr"`
	Index       int    `xml:"index,attr"`
	Duration    int64  `xml:"duration,attr"`
	ViewOffset  int64  `xml:"viewOffset,attr"`
	Thumb       string `xml:"thumb,attr"`
	Year        int    `xml:"year,attr"`
	// originallyAvailableAt is "YYYY-MM-DD"; only the year is used
	OriginallyAvailableAt string `xml:"originallyAvailableAt,attr"`
	SessionKey            string `xml:"sessionKey,attr"`
	User                  struct {
		Title string `xml:"title,attr"`
	} `xml:"User"`
	Player struct {
		State string `xml:"state,attr"`
	} `xml:"Player"`
}

type plexSessions struct {
	Videos []plexSession `xml:"Video"`
	Tracks []plexSession `xml:"Track"`
}

// plexMetadata is the slice of /library/metadata/{key} the padding endpoint
// needs: the item's poster (thumb) or background (art) image paths. plex wraps
// the item in a MediaContainer element, so decode through the wrapper.
type plexMetadata struct {
	Thumb string `xml:"thumb,attr"`
	Art   string `xml:"art,attr"`
}

type plexMetadataResponse struct {
	Video plexMetadata `xml:"Video"`
}

// PlexSource polls a plex server's /status/sessions feed.
type PlexSource struct {
	cfg    *config.Config
	client *http.Client
	log    *slog.Logger

	mu           sync.Mutex
	healthy      bool
	lastSession  string
	lastItem     string
	lastPosition time.Duration
	lastStart    time.Time
	lastPlayback *NowPlaying
	artCache     map[string]artEntry // ratingKey -> padded png
}

func NewPlex(cfg *config.Config, log *slog.Logger) *PlexSource {
	return &PlexSource{
		cfg:      cfg,
		client:   &http.Client{Timeout: 10 * time.Second},
		log:      log,
		artCache: make(map[string]artEntry),
	}
}

func (s *PlexSource) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthy
}

// Poll returns the currently playing plex item, or nil if nothing is playing.
func (s *PlexSource) Poll(ctx context.Context) (*NowPlaying, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.PlexURL+"/status/sessions", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", s.cfg.PlexToken)

	resp, err := s.client.Do(req)
	if err != nil {
		s.setHealthy(false)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		s.setHealthy(false)
		return nil, fmt.Errorf("plex /status/sessions: %s: %s", resp.Status, body)
	}
	s.setHealthy(true)

	var mc plexSessions
	if err := xml.NewDecoder(resp.Body).Decode(&mc); err != nil {
		return nil, fmt.Errorf("plex decode: %w", err)
	}

	// filter to the configured user if set. plex sessions carry no activity
	// timestamp, so prefer a session that is actively playing over a paused
	// one and otherwise take the first match.
	candidates := make([]plexSession, 0, len(mc.Videos)+len(mc.Tracks))
	candidates = append(candidates, mc.Videos...)
	candidates = append(candidates, mc.Tracks...)
	best := -1
	for i := range candidates {
		c := candidates[i]
		if s.cfg.PlexUsername != "" && !strings.EqualFold(c.User.Title, s.cfg.PlexUsername) {
			continue
		}
		if c.RatingKey == "" {
			continue
		}
		if best == -1 || (c.Player.State == "playing" && candidates[best].Player.State != "playing") {
			best = i
		}
	}
	if best == -1 {
		s.resetTrack()
		return nil, nil
	}

	sess := candidates[best]
	pos := time.Duration(sess.ViewOffset) * time.Millisecond
	dur := time.Duration(sess.Duration) * time.Millisecond

	np := &NowPlaying{
		Source:   "plex",
		ItemID:   sess.RatingKey,
		Title:    sess.Title,
		Duration: dur,
		Paused:   sess.Player.State == "paused",
	}
	switch sess.Type {
	case "episode":
		np.MediaType = "Episode"
		np.EpisodeName = sess.Title
		if sess.GrandparentTitle != "" {
			np.Title = sess.GrandparentTitle
		}
		if sess.Index > 0 {
			np.Season = sess.ParentIndex
			np.EpisodeNum = sess.Index
			np.State = fmt.Sprintf("S%dE%d", sess.ParentIndex, sess.Index)
			if sess.Title != "" {
				np.State += " | " + sess.Title
			}
		}
		if y := plexYear(sess); y > 0 {
			np.Year = y
		}
	case "movie":
		np.MediaType = "Movie"
		if y := plexYear(sess); y > 0 {
			np.Year = y
		}
	default: // plex reports music as <Track> elements
		np.MediaType = "Audio"
		// for tracks grandparentTitle is the artist and parentTitle the album
		np.Artists = sess.GrandparentTitle
		np.Album = sess.ParentTitle
		np.State = plexStateLine(sess)
	}

	// keep the timer stable between progress reports and re-anchor after a
	// seek or resume, same heuristic as the jellyfin source
	now := time.Now()
	start := now.Add(-pos)
	s.mu.Lock()
	switch {
	case np.Paused:
		s.lastStart = time.Time{}
	case s.lastSession != sess.SessionKey || s.lastItem != sess.RatingKey || s.lastStart.IsZero():
		s.lastStart = start
	case pos != s.lastPosition && start.Sub(s.lastStart).Abs() > 2*time.Second:
		s.lastStart = start
	}
	s.lastSession = sess.SessionKey
	s.lastItem = sess.RatingKey
	s.lastPosition = pos
	np.Start = s.lastStart
	s.lastPlayback = np
	s.mu.Unlock()

	np.ImageURL = s.resolveArtwork(sess)
	return np, nil
}

// CurrentPlayback returns the last plex poll result, or nil if nothing was
// playing when it was taken.
func (s *PlexSource) CurrentPlayback() *NowPlaying {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastPlayback == nil {
		return nil
	}
	np := *s.lastPlayback
	return &np
}

// resolveArtwork builds the url discord should fetch for a session's artwork.
// plex image urls need the auth token, so when PublicArtURL is set the image
// goes through our own /art/plex endpoint (which fetches it with the token and
// pads it square); otherwise the token rides along in the query string, which
// only works when plex is reachable from discord. Episodes show the series
// poster, everything else its own.
func (s *PlexSource) resolveArtwork(sess plexSession) string {
	id, path := sess.RatingKey, sess.Thumb
	if sess.Type == "episode" && sess.GrandparentRatingKey != "" {
		id, path = sess.GrandparentRatingKey, sess.GrandparentThumb
	}
	if s.cfg.PublicArtURL != "" {
		return fmt.Sprintf("%s/art/plex/%s", s.cfg.PublicArtURL, id)
	}
	if path == "" {
		return ""
	}
	return s.cfg.PlexURL + path + "?X-Plex-Token=" + url.QueryEscape(s.cfg.PlexToken)
}

// SeriesArtworkPNG returns the artwork for a plex ratingKey padded onto a
// square transparent canvas, so Discord's client-side crop shows the whole
// image. The poster (thumb) is preferred, the background (art) is the
// fallback. Results are cached per ratingKey.
func (s *PlexSource) SeriesArtworkPNG(ctx context.Context, ratingKey string) ([]byte, string, error) {
	s.mu.Lock()
	hit, cached := s.artCache[ratingKey]
	s.mu.Unlock()
	if cached {
		return hit.data, hit.ctype, nil
	}

	var meta plexMetadataResponse
	if err := s.getXML(ctx, "/library/metadata/"+ratingKey, &meta); err != nil {
		return nil, "", err
	}
	path := meta.Video.Thumb
	if path == "" {
		path = meta.Video.Art
	}
	if path == "" {
		return nil, "", fmt.Errorf("no artwork for plex item %s", ratingKey)
	}
	data, ctype, err := s.getImage(ctx, path)
	if err != nil {
		return nil, "", err
	}
	if padded, perr := padSquarePNG(data); perr == nil {
		data, ctype = padded, "image/png"
	} else {
		s.log.Warn("artwork padding failed, serving original", "plex", ratingKey, "error", perr)
	}

	s.mu.Lock()
	if len(s.artCache) >= 64 {
		s.artCache = make(map[string]artEntry, 64)
	}
	s.artCache[ratingKey] = artEntry{data: data, ctype: ctype}
	s.mu.Unlock()
	return data, ctype, nil
}

// getXML fetches a plex json/xml endpoint with the auth token and decodes the
// response into out.
func (s *PlexSource) getXML(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.PlexURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", s.cfg.PlexToken)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("plex %s: %s", path, resp.Status)
	}
	return xml.NewDecoder(resp.Body).Decode(out)
}

// getImage downloads one of the relative image paths plex metadata reports.
func (s *PlexSource) getImage(ctx context.Context, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.PlexURL+path, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-Plex-Token", s.cfg.PlexToken)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("plex artwork download: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	ctype := resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "image/jpeg"
	}
	return data, ctype, nil
}

// plexYear prefers the year attribute and falls back to the year prefix of
// originallyAvailableAt.
func plexYear(sess plexSession) int {
	if sess.Year > 0 {
		return sess.Year
	}
	if len(sess.OriginallyAvailableAt) >= 4 {
		if y, err := strconv.Atoi(sess.OriginallyAvailableAt[:4]); err == nil {
			return y
		}
	}
	return 0
}

// plexStateLine builds the secondary line for music: artist, album or both.
func plexStateLine(sess plexSession) string {
	switch {
	case sess.GrandparentTitle != "" && sess.ParentTitle != "":
		return sess.GrandparentTitle + " | " + sess.ParentTitle
	case sess.GrandparentTitle != "":
		return sess.GrandparentTitle
	default:
		return sess.ParentTitle
	}
}

func (s *PlexSource) setHealthy(b bool) {
	s.mu.Lock()
	s.healthy = b
	s.mu.Unlock()
}

func (s *PlexSource) resetTrack() {
	s.mu.Lock()
	s.lastSession = ""
	s.lastItem = ""
	s.lastPosition = 0
	s.lastStart = time.Time{}
	s.lastPlayback = nil
	s.mu.Unlock()
}
