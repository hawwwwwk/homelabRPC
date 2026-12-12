package sources

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/artrelay"
	"github.com/hawwwwwk/homelabRPC/internal/config"
)

// plexSession is one entry of the plex /status/sessions feed. plex reports
// movies and episodes as <Video> elements and music as <Track> elements. the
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
	// originallyAvailableAt is "YYYY-MM-DD", only the year is used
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
	relay  *artrelay.Relay // nil disables artwork relaying (tests)
	log    *slog.Logger

	mu           sync.Mutex
	healthy      bool
	lastSession  string
	lastItem     string
	lastPosition time.Duration
	lastStart    time.Time
	lastPlayback *NowPlaying
	artCache     map[string]artEntry // ratingKey -> padded png
	lanHosts     map[string]bool     // plex url -> verdict, memoized per url
	fetchFailed  map[string]time.Time
}

func NewPlex(cfg *config.Config, log *slog.Logger) *PlexSource {
	return &PlexSource{
		cfg:         cfg,
		client:      &http.Client{Timeout: 10 * time.Second},
		relay:       newArtRelay(cfg.ArtRelay, log),
		log:         log,
		artCache:    make(map[string]artEntry),
		lanHosts:    make(map[string]bool),
		fetchFailed: make(map[string]time.Time),
	}
}

// newArtRelay builds the litterbox artwork relay. "off" disables relaying and
// returns nil, so resolveArtwork keeps handing out the lan url. The relay is
// built once here, so config changes apply on restart.
func newArtRelay(mode string, log *slog.Logger) *artrelay.Relay {
	if mode == "off" {
		return nil
	}
	return artrelay.New("", log)
}

func (s *PlexSource) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthy
}

// Poll returns the currently playing plex item across every configured
// server, or nil if nothing is playing. Servers are queried in parallel and
// their best sessions battle it out: an actively playing session beats a
// paused one, and ties go to the earlier server in config order (no priority
// setting yet, that is a later problem).
func (s *PlexSource) Poll(ctx context.Context) (*NowPlaying, error) {
	urls := s.cfg.PlexURLList()
	if len(urls) == 0 {
		return nil, nil
	}

	type serverResult struct {
		base  string
		sess  plexSession
		found bool // the server had a session for us
		err   error
	}
	results := make([]serverResult, len(urls))
	var wg sync.WaitGroup
	for i, base := range urls {
		wg.Add(1)
		go func(i int, base string) {
			defer wg.Done()
			sess, found, err := s.pollServer(ctx, base)
			results[i] = serverResult{base: base, sess: sess, found: found, err: err}
		}(i, base)
	}
	wg.Wait()

	anyOK := false
	for _, r := range results {
		if r.err == nil {
			anyOK = true
			continue
		}
		s.log.Debug("plex server poll failed", "url", r.base, "error", r.err)
	}
	s.setHealthy(anyOK)
	if !anyOK {
		// every url failed this tick: report it and keep the cached playback
		msgs := make([]string, 0, len(results))
		for _, r := range results {
			msgs = append(msgs, r.base+": "+r.err.Error())
		}
		return nil, fmt.Errorf("plex poll: %s", strings.Join(msgs, ", "))
	}

	best := -1
	for i := range results {
		if !results[i].found {
			continue
		}
		if best == -1 || (results[i].sess.Player.State == "playing" && results[best].sess.Player.State != "playing") {
			best = i
		}
	}
	if best == -1 {
		// a live server answered with nothing playing, clear the cache
		s.resetTrack()
		return nil, nil
	}

	sess := results[best].sess
	base := results[best].base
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

	np.ImageURL = s.resolveArtwork(ctx, base, sess)
	return np, nil
}

// pollServer fetches one server's session feed and returns its best session:
// filtered to the configured user, with an actively playing session preferred
// over a paused one. found reports whether a session survived the filters.
func (s *PlexSource) pollServer(ctx context.Context, base string) (sess plexSession, found bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/status/sessions", nil)
	if err != nil {
		return sess, false, err
	}
	req.Header.Set("X-Plex-Token", s.cfg.PlexToken)

	resp, err := s.client.Do(req)
	if err != nil {
		return sess, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return sess, false, fmt.Errorf("plex /status/sessions: %s: %s", resp.Status, body)
	}

	var mc plexSessions
	if err := xml.NewDecoder(resp.Body).Decode(&mc); err != nil {
		return sess, false, fmt.Errorf("plex decode: %w", err)
	}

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
		return sess, false, nil
	}
	return candidates[best], true, nil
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

// resolveArtwork builds the url discord should fetch for a session's artwork,
// resolving against the server the session came from. plex image urls need the
// auth token, so when PublicArtURL is set the image goes through our own
// /art/plex endpoint (which fetches it with the token and pads it square).
// Otherwise the token rides along in the query string, which only works when
// plex is reachable from discord. a lan-only server gets its artwork bytes
// relayed to a public temp host instead, falling back to the lan url whenever
// the relay cannot help. Episodes show the series poster, everything else its
// own.
func (s *PlexSource) resolveArtwork(ctx context.Context, base string, sess plexSession) string {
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
	lanURL := base + path + "?X-Plex-Token=" + url.QueryEscape(s.cfg.PlexToken)
	if !s.isLanHost(ctx, base) || s.relay == nil {
		return lanURL
	}
	// thumb paths are server-local, so the same path on two servers can name
	// different images: every relay and backoff key carries the server url
	key := base + path
	if u, ok := s.relay.Cached(key); ok {
		return u
	}
	if s.relay.Failed(key) || s.fetchBackoff(key) {
		return lanURL
	}
	relayCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	data, ctype, err := s.getImage(relayCtx, base, path)
	if err != nil {
		s.noteFetchFailed(key)
		s.log.Warn("plex artwork fetch for relay failed", "error", err)
		return lanURL
	}
	pub, err := s.relay.Publish(relayCtx, key, data, ctype)
	if err != nil {
		s.log.Warn("art relay upload failed, using lan url", "error", err)
		return lanURL
	}
	s.log.Info("relayed plex artwork", "item", id)
	return pub
}

// LanArtProblem reports whether plex artwork cannot reach discord: at least
// one configured server is only reachable on the local network, the relay that
// works around that is disabled, and there is no public art url in front. the
// web layer uses this for its "please fix" card. lan verdicts are memoized per
// url inside isLanHost, so repeat calls are cheap.
func (s *PlexSource) LanArtProblem(ctx context.Context) bool {
	if s.relay != nil || s.cfg.PublicArtURL != "" {
		return false
	}
	for _, base := range s.cfg.PlexURLList() {
		if s.isLanHost(ctx, base) {
			return true
		}
	}
	return false
}

// isLanHost reports whether a plex server url is only reachable from the
// local network, i.e. discord cannot fetch its images directly. plex.direct
// urls embed the address in their first label. other hosts are resolved once
// and the verdict memoized per url, since config only changes on restart.
func (s *PlexSource) isLanHost(ctx context.Context, base string) bool {
	s.mu.Lock()
	cached, ok := s.lanHosts[base]
	s.mu.Unlock()
	if ok {
		return cached
	}
	lan := plexHostIsLan(ctx, base)
	s.mu.Lock()
	s.lanHosts[base] = lan
	s.mu.Unlock()
	return lan
}

func plexHostIsLan(ctx context.Context, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return true // unparseable: try the relay, it fails soft
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		return isLanIP(ip)
	}
	if strings.HasSuffix(host, ".plex.direct") {
		// direct addresses ride in the first label with dots replaced by
		// dashes. the embedded address decides the verdict: a private or
		// link-local one is lan only, but a public one is a direct wan
		// connection discord can fetch. the 0.0.0.0 placeholder plex hands
		// out for relay-only servers is not fetchable either, so it stays
		// flagged.
		if first, _, _ := strings.Cut(host, "."); dashedIPv4(first) {
			ip := net.ParseIP(strings.ReplaceAll(first, "-", "."))
			return ip == nil || ip.IsUnspecified() || isLanIP(ip)
		}
	}
	resolver := &net.Resolver{}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := resolver.LookupIP(lookupCtx, "ip", host)
	if err != nil || len(ips) == 0 {
		return true // unresolvable: assume lan, the relay attempt fails soft
	}
	for _, ip := range ips {
		if isLanIP(ip) {
			return true
		}
	}
	return false
}

// isLanIP covers the address spaces discord's media proxy cannot reach: rfc
// 1918, loopback, link-local, carrier-grade nat (tailscale & friends) andULA.
func isLanIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10
		return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
	}
	// fc00::/7
	return len(ip) == 16 && ip[0]&0xfe == 0xfc
}

// dashedIPv4 reports whether s is four 0-255 numbers joined by dashes, the
// shape plex uses for direct addresses.
func dashedIPv4(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || len(p) > 3 || n < 0 || n > 255 {
			return false
		}
	}
	return true
}

// fetchBackoff reports whether a recent artwork download for path errored, so
// a missing or broken thumb is not retried on every poll.
func (s *PlexSource) fetchBackoff(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.fetchFailed[path]
	return ok && time.Now().Before(until)
}

func (s *PlexSource) noteFetchFailed(path string) {
	s.mu.Lock()
	if len(s.fetchFailed) >= 64 {
		s.fetchFailed = make(map[string]time.Time, 64)
	}
	s.fetchFailed[path] = time.Now().Add(time.Minute)
	s.mu.Unlock()
}

// SeriesArtworkPNG returns the artwork for a plex ratingKey padded onto a
// square transparent canvas, so Discord's client-side crop shows the whole
// image. The poster (thumb) is preferred, the background (art) is the
// fallback. Every configured server is tried in order until one answers,
// ratingKeys can collide across servers, so the first hit wins. Results are
// cached per ratingKey.
func (s *PlexSource) SeriesArtworkPNG(ctx context.Context, ratingKey string) ([]byte, string, error) {
	s.mu.Lock()
	hit, cached := s.artCache[ratingKey]
	s.mu.Unlock()
	if cached {
		return hit.data, hit.ctype, nil
	}

	var lastErr error
	for _, base := range s.cfg.PlexURLList() {
		var meta plexMetadataResponse
		if err := s.getXML(ctx, base, "/library/metadata/"+ratingKey, &meta); err != nil {
			lastErr = err
			continue
		}
		path := meta.Video.Thumb
		if path == "" {
			path = meta.Video.Art
		}
		if path == "" {
			lastErr = fmt.Errorf("no artwork for plex item %s", ratingKey)
			continue
		}
		data, ctype, err := s.getImage(ctx, base, path)
		if err != nil {
			lastErr = err
			continue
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
	if lastErr == nil {
		lastErr = fmt.Errorf("no artwork for plex item %s", ratingKey)
	}
	return nil, "", lastErr
}

// getXML fetches a plex json/xml endpoint from the given server with the auth
// token and decodes the response into out.
func (s *PlexSource) getXML(ctx context.Context, base, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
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

// getImage downloads one of the relative image paths plex metadata reports
// from the given server.
func (s *PlexSource) getImage(ctx context.Context, base, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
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
