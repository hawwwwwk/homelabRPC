package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg" // needed so image.Decode accepts jellyfin jpegs
	"image/png"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"

	"github.com/hawwwwwk/homelabRPC/internal/config"
)

type NowPlaying struct {
	// Source identifies which media server reported the item ("jellyfin" or
	// "plex"). the presence layer uses it to pick the activity name and logo.
	Source    string
	ItemID    string
	Title     string // main line (movie/series/track name)
	State     string // secondary line (episode info, artist...)
	MediaType string // jellyfin item type: Movie, Episode, Audio, ...
	ImageURL  string // absolute url to artwork (padded series poster for episodes)
	Start     time.Time
	Duration  time.Duration
	Paused    bool

	// structured bits the presence line templates can reference. zero values
	// mean "not reported" and render as empty strings
	Artists     string // comma-joined artist names
	Album       string
	Year        int
	Season      int
	EpisodeNum  int
	EpisodeName string
}

type Source struct {
	cfg    *config.Config
	client *http.Client
	log    *slog.Logger

	mu             sync.Mutex
	healthy        bool
	lastSession    string
	lastItem       string
	lastPosition   time.Duration
	lastStart      time.Time
	lastPlayback   *playback
	artPref        string
	imgCache       map[string]string   // series id -> resolved "type|tag" key
	artCache       map[string]artEntry // "series id|tag" -> padded png
	artistImgCache map[string]bool     // artist id -> has a primary image
	usersCache     []string            // display names from the last /Users fetch
	usersUntil     time.Time           // when the cached user list expires
}

// artPreferences maps a user-facing artwork preference to the jellyfin image
// types it tries, in order. The first match wins, the rest are fallbacks.
var artPreferences = map[string][]string{
	"poster":   {"Primary", "Banner", "Thumb", "Backdrop"},
	"banner":   {"Banner", "Primary", "Thumb", "Backdrop"},
	"thumb":    {"Thumb", "Backdrop", "Primary", "Banner"},
	"backdrop": {"Backdrop", "Thumb", "Primary", "Banner"},
}

const defaultArtPreference = "backdrop"

type artEntry struct {
	data  []byte
	ctype string
}

func NewJellyfin(cfg *config.Config, log *slog.Logger) *Source {
	return &Source{
		cfg:            cfg,
		client:         &http.Client{Timeout: 10 * time.Second},
		log:            log,
		artPref:        defaultArtPreference,
		imgCache:       make(map[string]string),
		artCache:       make(map[string]artEntry),
		artistImgCache: make(map[string]bool),
	}
}

// ArtPreference returns the configured artwork preference (poster, banner,
// thumb or backdrop).
func (s *Source) ArtPreference() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.artPref
}

// ValidArtPreference reports whether pref is one of the known artwork
// preferences (poster, banner, thumb, backdrop).
func ValidArtPreference(pref string) bool {
	_, ok := artPreferences[pref]
	return ok
}

// ValidListenArt reports whether mode is one of the known listening artwork
// modes (album art or artist photo).
func ValidListenArt(mode string) bool {
	return mode == "album" || mode == "artist"
}

// ValidListenHover reports whether mode is one of the known listening hover
// modes (off, track name or album name).
func ValidListenHover(mode string) bool {
	return mode == "off" || mode == "title" || mode == "album"
}

// SetArtPreference switches the artwork preference and drops the resolved
// artwork cache so the next poll re-resolves with the new order.
func (s *Source) SetArtPreference(pref string) error {
	if _, ok := artPreferences[pref]; !ok {
		return fmt.Errorf("unknown artwork preference %q", pref)
	}
	s.mu.Lock()
	if pref != s.artPref {
		s.artPref = pref
		s.imgCache = make(map[string]string)
	}
	s.mu.Unlock()
	return nil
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
	SeriesId      string   `json:"SeriesId"`
	SeriesName    string   `json:"SeriesName"`
	IndexNumber   *int     `json:"IndexNumber"`
	EpisodeNumber *int     `json:"EpisodeNumber"`
	SeasonNumber  *int     `json:"ParentIndexNumber"`
	RunTimeTicks  int64    `json:"RunTimeTicks"`
	Artists       []string `json:"Artists"`
	Album         string   `json:"Album"`
	// artist ids let us pull the artist photo. jellyfin sends these on audio
	// items as ArtistItems
	ArtistItems []artistRef `json:"ArtistItems"`
	// ProductionYear is only set on some items, nil means unknown
	ProductionYear *int `json:"ProductionYear"`
}

type playback struct {
	NowPlaying
	item item
}

type artistRef struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

type itemImage struct {
	ImageType string `json:"ImageType"`
	ImageTag  string `json:"ImageTag"`
}

type userInfo struct {
	Name string `json:"Name"`
}

type session struct {
	ID string `json:"Id"`
	// jellyfin sends the user as a flat UserName string. older responses
	// (and some proxies) only include the User object, so both are accepted
	UserName string `json:"UserName"`
	User     struct {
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
		name := sessions[i].UserName
		if name == "" {
			name = sessions[i].User.Name
		}
		if s.cfg.JellyfinUsername != "" && !strings.EqualFold(name, s.cfg.JellyfinUsername) {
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
	// jellyfin ticks are 100ns each
	pos := time.Duration(sess.PlayState.PositionTicks) * 100 * time.Nanosecond
	dur := time.Duration(it.RunTimeTicks) * 100 * time.Nanosecond

	np := &NowPlaying{
		Source:    "jellyfin",
		ItemID:    it.ID,
		MediaType: it.Type,
		Title:     it.Name,
		State:     stateLine(it),
		Duration:  dur,
		Paused:    sess.PlayState.IsPaused,
	}
	if it.Type == "Episode" && it.SeriesName != "" {
		np.Title = it.SeriesName
	}
	// structured mirror of the item for the presence line templates
	np.Artists = strings.Join(it.Artists, ", ")
	np.Album = it.Album
	if it.ProductionYear != nil {
		np.Year = *it.ProductionYear
	}
	// same fallbacks stateLine uses: some servers only fill IndexNumber
	season := it.SeasonNumber
	if season == nil {
		season = it.IndexNumber
	}
	episode := it.EpisodeNumber
	if episode == nil {
		episode = it.IndexNumber
	}
	if season != nil {
		np.Season = *season
	}
	if episode != nil {
		np.EpisodeNum = *episode
	}
	if it.Type == "Episode" {
		np.EpisodeName = it.Name
	}

	// Keep the timer stable between progress reports and re-anchor after a
	// seek or resume. Small differences from client reporting lag are normal.
	now := time.Now()
	reportedAt := sess.LastActivityDate
	if reportedAt.IsZero() || reportedAt.After(now) {
		reportedAt = now
	}
	start := reportedAt.Add(-pos)
	s.mu.Lock()
	switch {
	case np.Paused:
		s.lastStart = time.Time{}
	case s.lastSession != sess.ID || s.lastItem != it.ID || s.lastStart.IsZero():
		s.lastStart = start
	case pos != s.lastPosition && start.Sub(s.lastStart).Abs() > 2*time.Second:
		s.lastStart = start
	}
	s.lastSession = sess.ID
	s.lastItem = it.ID
	s.lastPosition = pos
	np.Start = s.lastStart
	s.lastPlayback = &playback{NowPlaying: *np, item: it}
	s.mu.Unlock()

	np.ImageURL = s.resolveArtwork(ctx, it)
	return np, nil
}

// CurrentPlayback uses the last Jellyfin poll with the current artwork
// settings, even if the corresponding Discord activity has not been sent.
func (s *Source) CurrentPlayback(ctx context.Context) *NowPlaying {
	s.mu.Lock()
	current := s.lastPlayback
	s.mu.Unlock()
	if current == nil {
		return nil
	}
	np := current.NowPlaying
	np.ImageURL = s.resolveArtwork(ctx, current.item)
	return &np
}

// usersCacheTTL is how long a /Users result stays cached. the web status
// page polls every few seconds and the user list changes rarely, so hitting
// jellyfin on every poll would be pointless load.
const usersCacheTTL = 10 * time.Minute

// usersRetryDelay is how long a failed /Users fetch stays cached before the
// next attempt, so an unreachable server doesn't stall every status poll.
const usersRetryDelay = 30 * time.Second

// Users returns the display names of the users configured on the jellyfin
// server. Successes are cached for usersCacheTTL, failures briefly, so the
// status page can call it on every poll without loading jellyfin.
func (s *Source) Users(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	cached, until := s.usersCache, s.usersUntil
	s.mu.Unlock()
	if time.Now().Before(until) {
		return cached, nil
	}

	names, err := s.fetchUsers(ctx)
	if err != nil {
		s.mu.Lock()
		s.usersCache = nil
		s.usersUntil = time.Now().Add(usersRetryDelay)
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Lock()
	s.usersCache = names
	s.usersUntil = time.Now().Add(usersCacheTTL)
	s.mu.Unlock()
	return names, nil
}

func (s *Source) fetchUsers(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.JellyfinURL+"/Users", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+s.cfg.JellyfinAPIKey+`"`)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return nil, fmt.Errorf("jellyfin /users: %s: %s", resp.Status, body)
	}

	var users []userInfo
	if err := json.NewDecoder(resp.Body).Decode(&users); err != nil {
		return nil, fmt.Errorf("jellyfin decode: %w", err)
	}
	names := make([]string, 0, len(users))
	for _, u := range users {
		if u.Name != "" {
			names = append(names, u.Name)
		}
	}
	return names, nil
}

// resolveArtwork picks the artwork url for an item. Episodes use the series
// artwork following the configured preference (cached per series), everything
// else uses the item's primary image. Falls back to the episode's own primary
// if the lookup finds nothing.
//
// When PublicArtURL is set, episode artwork is served through our own /art
// endpoint, which pads the image onto a square transparent canvas so Discord's
// client-side crop does not mangle it.
func (s *Source) resolveArtwork(ctx context.Context, it item) string {
	fallback := fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=512", s.cfg.JellyfinURL, it.ID)
	// music can show the artist photo instead of the album cover. many
	// artists have no photo uploaded though, so verify the image exists and
	// fall back to the album art when it doesn't
	if it.Type == "Audio" && s.cfg.ListenArtMode() == "artist" &&
		len(it.ArtistItems) > 0 && it.ArtistItems[0].ID != "" {
		artistURL := fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=512", s.cfg.JellyfinURL, it.ArtistItems[0].ID)
		if s.artistHasImage(ctx, it.ArtistItems[0].ID) {
			return artistURL
		}
		return fallback
	}
	if it.Type != "Episode" || it.SeriesId == "" {
		return fallback
	}

	s.mu.Lock()
	pref := s.artPref
	cached, ok := s.imgCache[it.SeriesId]
	s.mu.Unlock()
	if ok {
		if cached != "" {
			return s.artworkURL(it.SeriesId, cached)
		}
		return fallback
	}

	imgType, tag, ok := s.fetchSeriesImage(ctx, it.SeriesId, pref)
	key := imgType + "|" + tag
	result := fallback
	if key != "|" {
		result = s.artworkURL(it.SeriesId, key)
	}

	if ok {
		s.mu.Lock()
		if pref == s.artPref {
			if len(s.imgCache) >= 64 {
				s.imgCache = make(map[string]string, 64)
			}
			if key == "|" {
				key = "" // cache the miss so the next poll falls back cleanly
			}
			s.imgCache[it.SeriesId] = key
		}
		s.mu.Unlock()
	}
	return result
}

// artistHasImage reports whether the artist item has a primary image. The
// result is cached per artist. a 404 is cached as "no photo" but transport
// or server errors are not, so the next poll retries them.
func (s *Source) artistHasImage(ctx context.Context, artistID string) bool {
	s.mu.Lock()
	cached, ok := s.artistImgCache[artistID]
	s.mu.Unlock()
	if ok {
		return cached
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=512", s.cfg.JellyfinURL, artistID), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+s.cfg.JellyfinAPIKey+`"`)
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))

	var has bool
	switch resp.StatusCode {
	case http.StatusOK:
		has = true
	case http.StatusNotFound:
		has = false
	default:
		return false // transient: don't cache, retry next poll
	}
	s.mu.Lock()
	if len(s.artistImgCache) >= 64 {
		s.artistImgCache = make(map[string]bool)
	}
	s.artistImgCache[artistID] = has
	s.mu.Unlock()
	return has
}

// artworkURL builds the url discord should fetch for a series artwork entry
// ("type|tag"), either through our padding endpoint or straight from jellyfin.
func (s *Source) artworkURL(seriesID, key string) string {
	imgType, tag, _ := strings.Cut(key, "|")
	if s.cfg.PublicArtURL != "" {
		return fmt.Sprintf("%s/art/%s?tag=%s", s.cfg.PublicArtURL, seriesID, tag)
	}
	return fmt.Sprintf("%s/Items/%s/Images/%s?maxWidth=512&tag=%s",
		s.cfg.JellyfinURL, seriesID, imgType, tag)
}

// previewSeriesID is "BNA: Brand New Animal", the fixed sample series the web
// UI uses to preview what each artwork preference looks like.
const previewSeriesID = "a401166244eb55a0f2b156956e6df66d"

// fetchSeriesImage looks up the series artwork following the configured
// preference order. The bool reports whether the lookup completed, so
// transient failures are not cached.
func (s *Source) fetchSeriesImage(ctx context.Context, seriesID, pref string) (string, string, bool) {
	imgs, ok := s.listSeriesImages(ctx, seriesID)
	if !ok {
		return "", "", false
	}

	for _, want := range artPreferences[pref] {
		for _, im := range imgs {
			if im.ImageType == want {
				return im.ImageType, im.ImageTag, true
			}
		}
	}
	return "", "", true
}

// listSeriesImages returns the image list for a series. The bool reports
// whether the request completed, so transient failures can be distinguished
// from "this series genuinely has no images".
func (s *Source) listSeriesImages(ctx context.Context, seriesID string) ([]itemImage, bool) {
	url := fmt.Sprintf("%s/Items/%s/Images", s.cfg.JellyfinURL, seriesID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+s.cfg.JellyfinAPIKey+`"`)

	resp, err := s.client.Do(req)
	if err != nil {
		s.log.Warn("jellyfin image lookup", "series", seriesID, "error", err)
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.log.Warn("jellyfin image lookup", "series", seriesID, "status", resp.Status)
		return nil, false
	}

	var imgs []itemImage
	if err := json.NewDecoder(resp.Body).Decode(&imgs); err != nil {
		s.log.Warn("jellyfin image decode", "series", seriesID, "error", err)
		return nil, false
	}
	return imgs, true
}

// previewSize is the max width of the small sample images served to the web
// UI preview box. Small on purpose: the box is just a taste of the artwork.
const previewSize = 240

// PreviewImage returns a small sample image for the given artwork preference,
// pulled from the fixed sample series and following the same fallback order
// as real artwork resolution. Results are cached under DATA_DIR/previews so
// restarts don't re-download them.
func (s *Source) PreviewImage(ctx context.Context, pref string) ([]byte, string, error) {
	order, ok := artPreferences[pref]
	if !ok {
		return nil, "", fmt.Errorf("unknown artwork preference %q", pref)
	}
	if data, ctype, ok := s.readPreviewCache(pref); ok {
		return data, ctype, nil
	}
	imgs, ok := s.listSeriesImages(ctx, previewSeriesID)
	if !ok {
		return nil, "", fmt.Errorf("jellyfin image lookup failed")
	}
	for _, want := range order {
		for _, im := range imgs {
			if im.ImageType == want {
				data, ctype, err := s.fetchImageBytes(ctx, previewSeriesID, im.ImageType, im.ImageTag, previewSize)
				if err != nil {
					return nil, "", err
				}
				s.writePreviewCache(pref, data, ctype)
				return data, ctype, nil
			}
		}
	}
	return nil, "", fmt.Errorf("no sample artwork for preference %q", pref)
}

// previewPath is the disk cache file for a preference's sample image. The
// pref is validated against artPreferences before reaching here, so it can
// never contain path tricks.
func (s *Source) previewPath(pref, ext string) string {
	return filepath.Join(s.cfg.DataDir, "previews", pref+ext)
}

func (s *Source) readPreviewCache(pref string) ([]byte, string, bool) {
	if s.cfg.DataDir == "" {
		return nil, "", false
	}
	data, err := os.ReadFile(s.previewPath(pref, ".img"))
	if err != nil {
		return nil, "", false
	}
	ctype, err := os.ReadFile(s.previewPath(pref, ".ctype"))
	if err != nil || len(ctype) == 0 {
		return nil, "", false
	}
	return data, string(ctype), true
}

func (s *Source) writePreviewCache(pref string, data []byte, ctype string) {
	if s.cfg.DataDir == "" {
		return
	}
	dir := filepath.Dir(s.previewPath(pref, ".img"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.log.Warn("preview cache dir", "error", err)
		return
	}
	if err := os.WriteFile(s.previewPath(pref, ".img"), data, 0o600); err != nil {
		s.log.Warn("preview cache write", "pref", pref, "error", err)
		return
	}
	_ = os.WriteFile(s.previewPath(pref, ".ctype"), []byte(ctype), 0o600)
}

// artSize is the square canvas the artwork is padded onto. Discord recommends
// 1024x1024 for rich presence assets and crops non-square images.
const artSize = 1024

// SeriesArtworkPNG returns the series artwork (following the configured
// preference order) padded onto a square transparent canvas, so Discord's
// client-side crop shows the whole image instead of a mangled slice. If the
// image cannot be decoded, the original bytes are returned unchanged. Results
// are cached per series and image tag.
func (s *Source) SeriesArtworkPNG(ctx context.Context, seriesID string) ([]byte, string, error) {
	imgType, tag, ok := s.fetchSeriesImage(ctx, seriesID, s.ArtPreference())
	if !ok || imgType == "" {
		return nil, "", fmt.Errorf("no artwork for series %s", seriesID)
	}

	key := seriesID + "|" + tag
	s.mu.Lock()
	hit, cached := s.artCache[key]
	s.mu.Unlock()
	if cached {
		return hit.data, hit.ctype, nil
	}

	data, ctype, err := s.fetchImageBytes(ctx, seriesID, imgType, tag, artSize)
	if err != nil {
		return nil, "", err
	}
	if padded, perr := padSquarePNG(data); perr == nil {
		data, ctype = padded, "image/png"
	} else {
		s.log.Warn("artwork padding failed, serving original", "series", seriesID, "error", perr)
	}

	s.mu.Lock()
	if len(s.artCache) >= 64 {
		s.artCache = make(map[string]artEntry, 64)
	}
	s.artCache[key] = artEntry{data: data, ctype: ctype}
	s.mu.Unlock()
	return data, ctype, nil
}

func (s *Source) fetchImageBytes(ctx context.Context, seriesID, imgType, tag string, maxWidth int) ([]byte, string, error) {
	url := fmt.Sprintf("%s/Items/%s/Images/%s?maxWidth=%d&tag=%s",
		s.cfg.JellyfinURL, seriesID, imgType, maxWidth, tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+s.cfg.JellyfinAPIKey+`"`)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("jellyfin artwork download: %s", resp.Status)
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

// padSquarePNG fits an image onto a 1024x1024 transparent canvas without
// cropping or distorting it: wide banners get transparent bars above and
// below, tall posters get them on the sides.
func padSquarePNG(src []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("empty image")
	}

	scaled := img
	if w > artSize || h > artSize {
		scale := math.Min(float64(artSize)/float64(w), float64(artSize)/float64(h))
		nw, nh := max(int(float64(w)*scale), 1), max(int(float64(h)*scale), 1)
		out := image.NewNRGBA(image.Rect(0, 0, nw, nh))
		draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Src, nil)
		scaled = out
	}

	sb := scaled.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, artSize, artSize))
	ox, oy := (artSize-sw)/2, (artSize-sh)/2
	draw.Draw(dst, image.Rect(ox, oy, ox+sw, oy+sh), scaled, sb.Min, draw.Src)

	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// category returns the playback category the item competes in: its source
// combined with watching vs listening. audio media (jellyfin and plex both
// report "Audio", "Music" also counts) is listening, everything else is
// watching.
func (np *NowPlaying) category() string {
	if np == nil {
		return ""
	}
	mode := "watch"
	if np.MediaType == "Audio" || np.MediaType == "Music" {
		mode = "listen"
	}
	return np.Source + "_" + mode
}

// categoryRank returns the position of the item's category in the priority
// order. unknown or missing categories rank last.
func categoryRank(priority []string, np *NowPlaying) int {
	cat := np.category()
	for i, k := range priority {
		if k == cat {
			return i
		}
	}
	return len(priority)
}

// SelectByPriority picks between two sources' results. An actively playing
// item beats a paused one regardless of the priority order. When both share
// the same play state the configured category priority breaks the tie. Either
// side may be nil.
func SelectByPriority(a, b *NowPlaying, priority []string) *NowPlaying {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a.Paused != b.Paused {
		if a.Paused {
			return b
		}
		return a
	}
	if categoryRank(priority, b) < categoryRank(priority, a) {
		return b
	}
	return a
}

func stateLine(it item) string {
	switch it.Type {
	case "Episode":
		// jellyfin is inconsistent about which number fields it fills: some
		// servers report EpisodeNumber, others only IndexNumber + season.
		episode := it.EpisodeNumber
		if episode == nil {
			episode = it.IndexNumber
		}
		season := it.SeasonNumber
		if season == nil {
			season = it.IndexNumber
		}
		if episode != nil {
			ep := fmt.Sprintf("S%dE%d", derefOr(season, *episode), *episode)
			if it.Name != "" {
				return ep + " | " + it.Name
			}
			return ep
		}
	case "Audio":
		// artist plus album on one line. album dropped when the item
		// doesn't report one so we don't end with a dangling bullet
		if len(it.Artists) > 0 {
			if it.Album != "" {
				return strings.Join(it.Artists, ", ") + " | " + it.Album
			}
			return strings.Join(it.Artists, ", ")
		}
	}
	return ""
}

func derefOr(v *int, fallback int) int {
	if v != nil {
		return *v
	}
	return fallback
}

func (s *Source) setHealthy(b bool) {
	s.mu.Lock()
	s.healthy = b
	s.mu.Unlock()
}

func (s *Source) resetTrack() {
	s.mu.Lock()
	s.lastSession = ""
	s.lastItem = ""
	s.lastPosition = 0
	s.lastStart = time.Time{}
	s.lastPlayback = nil
	s.mu.Unlock()
}
