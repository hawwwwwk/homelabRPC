package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

// Activity types (gateway ActivityObject.type)
const (
	ActivityTypePlaying   = 0
	ActivityTypeListening = 2
	ActivityTypeWatching  = 3
)

type Timestamps struct {
	Start int64 `json:"start,omitempty"` // unix ms
	End   int64 `json:"end,omitempty"`   // unix ms
}

type Assets struct {
	LargeImage string `json:"large_image,omitempty"` // asset key or mp:external/ path
	LargeText  string `json:"large_text,omitempty"`
	SmallImage string `json:"small_image,omitempty"` // asset key
	SmallText  string `json:"small_text,omitempty"`
}

type Activity struct {
	Name         string      `json:"name"`
	ActivityType int         `json:"type"`
	State        string      `json:"state,omitempty"`
	Details      string      `json:"details,omitempty"`
	Timestamps   *Timestamps `json:"timestamps,omitempty"`
	Assets       *Assets     `json:"assets,omitempty"`
	ImageURL     string      `json:"-"` // browser preview only
}

var errUnauthorized = errors.New("discord gateway: unauthorized, re-link account")

type frame struct {
	Op int             `json:"op"`
	T  string          `json:"t,omitempty"`
	S  *int            `json:"s,omitempty"`
	D  json.RawMessage `json:"d,omitempty"`
}

// tokenSource is the slice of OAuth the gateway needs. an interface so tests
// can hand out tokens without a linked account.
type tokenSource interface {
	Token(ctx context.Context) (*tokens.StoredToken, error)
}

type Gateway struct {
	oauth    tokenSource
	clientID string
	log      *slog.Logger
	debug    bool

	mu      sync.Mutex // protects current, conn, connStop, status, and websocket writes
	current *Activity
	// status is the presence status published on every update. discord's
	// social-layer gateway rejects op3 without one (close code 4002), so the
	// rpc publishes the status the user picked instead of leaving it unset.
	status string
	conn   *websocket.Conn
	// connStop is closed to end the live session, whether it is still
	// handshaking or fully ready. nil when no session is armed. per session
	// on purpose: a closed channel stays closed, so one shared channel would
	// kill every later connection's heartbeat instantly.
	connStop chan struct{}

	wake chan struct{} // signals the Run loop to retry now

	connected atomic.Bool
	lastErr   atomic.Value // string
	user      atomic.Pointer[tokens.User]
}

func NewGateway(oauth tokenSource, clientID string, debug bool, log *slog.Logger) *Gateway {
	return &Gateway{
		oauth: oauth, clientID: clientID, log: log, debug: debug,
		// online until the config says otherwise; the dashboard and startup
		// apply both push the real choice through SetStatus
		status: "online",
		wake:   make(chan struct{}, 1),
	}
}

// SetStatus changes the presence status published with activity updates. When
// a session is live and an activity is published, presence is re-sent so the
// choice applies immediately. An empty status is ignored: the field is
// required, so it never falls back to unset.
func (g *Gateway) SetStatus(status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if status == "" || g.status == status {
		return
	}
	g.status = status
	if g.conn != nil && g.current != nil {
		if err := g.sendPresence(g.conn, g.current); err != nil {
			g.log.Warn("presence send failed", "error", err)
			g.conn.Close()
		}
	}
}

// Wake nudges the reconnect loop to retry immediately, e.g. right after a
// successful oauth link, instead of waiting for the poll interval.
func (g *Gateway) Wake() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// SetActivity stores the activity to publish. nil clears it. nil also ends the
// gateway session: publishing an empty activity list would otherwise keep the
// RPC online with no media playing. Duplicate updates are skipped.
func (g *Gateway) SetActivity(a *Activity) {
	g.mu.Lock()
	defer g.mu.Unlock()
	newJSON, _ := json.Marshal(a)
	oldJSON, _ := json.Marshal(g.current)
	g.current = a

	if a == nil {
		g.closeConnectionLocked()
		return
	}
	// a fresh activity may have arrived while the run loop idled: nudge it so
	// the session starts now instead of at the next idle re-check
	g.Wake()
	if g.conn != nil && string(newJSON) != string(oldJSON) {
		if err := g.sendPresence(g.conn, a); err != nil {
			g.log.Warn("presence send failed", "error", err)
			g.conn.Close()
		}
	}
}

// closeConnectionLocked ends the live session, if any: it closes the
// per-connection stop channel and detaches the conn. Run owns the join of
// the connection goroutines when it exits connectOnce.
func (g *Gateway) closeConnectionLocked() {
	if g.connStop != nil {
		close(g.connStop)
		g.connStop = nil
	}
	g.conn = nil
	g.connected.Store(false)
}

// Connected reports a ready session, not whether a token or activity exists.
func (g *Gateway) Connected() bool { return g.connected.Load() }

// HasActivity reports whether the RPC wants to publish an activity. This lets
// the dashboard distinguish intentional idleness from a failed connection.
func (g *Gateway) HasActivity() bool { return g.CurrentActivity() != nil }

// Shutdown closes the active session immediately, including while a connection
// is still waiting for READY.
func (g *Gateway) Shutdown() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closeConnectionLocked()
}

func (g *Gateway) CurrentActivity() *Activity {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.current
}
func (g *Gateway) LastError() string {
	if v, ok := g.lastErr.Load().(string); ok {
		return v
	}
	return ""
}
func (g *Gateway) UserName() string {
	if user := g.user.Load(); user != nil {
		if user.GlobalName != "" {
			return user.GlobalName
		}
		return user.Username
	}
	return ""
}

func (g *Gateway) UserAvatar(id string) string {
	if user := g.user.Load(); user != nil && user.ID == id {
		return user.Avatar
	}
	return ""
}

// Run connects to the gateway and keeps presence in sync. Blocks until ctx is done.
func (g *Gateway) Run(ctx context.Context) {
	defer g.Shutdown()
	backoff := time.Second
	for ctx.Err() == nil {
		// Idle is the normal state, not a connection failure: never identify
		// without an activity, and wake as soon as playback starts.
		if !g.HasActivity() {
			g.connected.Store(false)
			select {
			case <-ctx.Done():
				return
			case <-g.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		tok, err := g.oauth.Token(ctx)
		if err != nil {
			g.log.Warn("token fetch failed", "error", err)
		}
		if tok == nil {
			g.connected.Store(false)
			select {
			case <-ctx.Done():
				return
			case <-g.wake:
			case <-time.After(5 * time.Second):
			}
			continue
		}

		err = g.connectOnce(ctx, tok)
		if ctx.Err() != nil {
			return
		}
		g.mu.Lock()
		g.closeConnectionLocked()
		stopped := g.current == nil
		g.mu.Unlock()
		if stopped {
			// No activity anymore. Skip the reconnect backoff and the
			// "connection lost" error; the next playback starts a fresh run.
			g.setErr("")
			continue
		}

		if errors.Is(err, errUnauthorized) {
			g.setErr("discord token rejected, re-link your account")
			g.log.Warn("gateway rejected token, will retry in 60s (re-link via the web ui)")
			select {
			case <-ctx.Done():
				return
			case <-time.After(60 * time.Second):
			}
			backoff = time.Second
			continue
		}
		if err != nil {
			g.setErr(err.Error())
			g.log.Warn("gateway connection lost", "error", err)
		} else {
			g.setErr("")
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (g *Gateway) setErr(s string) { g.lastErr.Store(s) }

// gatewayAPIBase is the api root used to resolve the gateway url. tests
// point it at a local fake.
var gatewayAPIBase = apiBase

func (g *Gateway) resolveGatewayURL(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gatewayAPIBase+"/gateway", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("empty gateway url")
	}
	return out.URL + "/?v=10&encoding=json", nil
}

func (g *Gateway) connectOnce(ctx context.Context, tok *tokens.StoredToken) error {
	// arm the per-session stop channel before anything else: SetActivity(nil)
	// or Shutdown closing it ends this attempt, even mid-handshake.
	stop := make(chan struct{})
	g.mu.Lock()
	g.connStop = stop
	g.mu.Unlock()

	var conn *websocket.Conn
	var hbDone chan struct{} // closed once the heartbeat writer has exited
	defer func() {
		g.mu.Lock()
		g.closeConnectionLocked()
		g.mu.Unlock()
		if conn != nil {
			conn.Close()
		}
		if hbDone != nil {
			<-hbDone // heartbeat writer has exited before the connection is closed
		}
	}()

	wsURL, err := g.resolveGatewayURL(ctx)
	if err != nil {
		return fmt.Errorf("resolve gateway: %w", err)
	}
	dialed, resp, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return errUnauthorized
		}
		return fmt.Errorf("dial gateway: %w", err)
	}
	conn = dialed

	// wait for hello
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	var hello struct {
		Op int `json:"op"`
		D  struct {
			HeartbeatInterval float64 `json:"heartbeat_interval"`
		} `json:"d"`
	}
	if err := conn.ReadJSON(&hello); err != nil {
		return fmt.Errorf("read hello: %w", err)
	}
	if hello.Op != 10 {
		return fmt.Errorf("expected hello, got op %d", hello.Op)
	}
	_ = conn.SetReadDeadline(time.Time{})

	interval := time.Duration(hello.D.HeartbeatInterval) * time.Millisecond
	if interval <= 0 {
		interval = 45 * time.Second
	}

	// identify with the oauth access token (bearer-prefixed, no intents,
	// device set to the app id, matches the social layer rpc requirements)
	device := g.clientID
	if device == "" {
		device = "homelabRPC"
	}
	bearer := tok.AccessToken
	if !strings.HasPrefix(bearer, "Bearer ") {
		bearer = "Bearer " + bearer
	}
	id := map[string]any{
		"op": 2,
		"d": map[string]any{
			"token":   bearer,
			"intents": 0,
			"properties": map[string]string{
				"os":      "linux",
				"browser": "homelabRPC",
				"device":  device,
			},
			"compress": false,
		},
	}
	if err := writeFrame(conn, id); err != nil {
		return fmt.Errorf("identify: %w", err)
	}
	g.log.Info("gateway: identify sent, waiting for ready")

	// heartbeat + ack tracking
	var (
		hbMu       sync.Mutex
		lastSeq    *int
		missedAcks int
	)
	hbDone = make(chan struct{})
	go func() {
		defer close(hbDone)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-hbDone:
				return
			case <-stop:
				conn.Close()
				return
			case <-ctx.Done():
				conn.Close()
				return
			case <-t.C:
				hbMu.Lock()
				missedAcks++
				missed := missedAcks
				seq := lastSeq
				hbMu.Unlock()
				payload := map[string]any{"op": 1, "d": seq}
				if g.debug {
					g.log.Debug("gateway: sending heartbeat", "missed", missed)
				}
				g.mu.Lock()
				err := writeFrame(conn, payload)
				g.mu.Unlock()
				if err != nil {
					conn.Close()
					return
				}
				if missed >= 3 {
					g.log.Warn("gateway: heartbeat acks missed, reconnecting")
					conn.Close()
					return
				}
			}
		}
	}()

	// send current activity right after we're ready (handled in read loop)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(interval * 3))
		var f frame
		if err := conn.ReadJSON(&f); err != nil {
			g.mu.Lock()
			stopped := g.connStop == nil
			g.mu.Unlock()
			if stopped && ctx.Err() == nil {
				g.log.Info("gateway: presence session closed, nothing playing")
				return nil
			}
			if ce, ok := err.(*websocket.CloseError); ok {
				g.log.Warn("gateway: connection closed", "code", ce.Code, "reason", string(ce.Text))
				if websocket.IsCloseError(err,
					websocket.CloseNormalClosure,
					websocket.CloseGoingAway,
				) {
					return nil
				}
				if ce.Code == 4004 {
					return errUnauthorized
				}
				return fmt.Errorf("read: %w", err)
			}
			return fmt.Errorf("read: %w", err)
		}
		if g.debug {
			g.log.Debug("gateway: frame", "op", f.Op, "t", f.T)
		}
		if f.S != nil {
			hbMu.Lock()
			lastSeq = f.S
			hbMu.Unlock()
		}

		switch f.Op {
		case 0: // dispatch
			switch f.T {
			case "READY":
				var readyData struct {
					User tokens.User `json:"user"`
				}
				if len(f.D) > 0 {
					if err := json.Unmarshal(f.D, &readyData); err != nil {
						return fmt.Errorf("read ready: %w", err)
					}
				}
				g.mu.Lock()
				// Activity may have ended while identifying. Do not attach
				// a connection to a session we've already shut down.
				if g.current == nil || g.connStop == nil {
					g.mu.Unlock()
					return nil
				}
				g.conn = conn
				var err error
				err = g.sendPresence(conn, g.current)
				g.mu.Unlock()
				if err != nil {
					return fmt.Errorf("initial presence: %w", err)
				}
				g.user.Store(&readyData.User)
				g.connected.Store(true)
				g.setErr("")
				g.log.Info("gateway: connected", "user", g.UserName())
			case "RESUMED":
				g.log.Info("gateway: session resumed")
			}
		case 1: // server wants a heartbeat now
			hbMu.Lock()
			seq := lastSeq
			missedAcks = 0
			hbMu.Unlock()
			g.mu.Lock()
			err := writeFrame(conn, map[string]any{"op": 1, "d": seq})
			g.mu.Unlock()
			if err != nil {
				return fmt.Errorf("heartbeat: %w", err)
			}
		case 7: // reconnect
			return errors.New("gateway: server requested reconnect")
		case 9: // invalid session
			return errors.New("gateway: invalid session")
		case 11: // heartbeat ack
			hbMu.Lock()
			missedAcks = 0
			hbMu.Unlock()
		}
	}
}

func (g *Gateway) sendPresence(conn *websocket.Conn, a *Activity) error {
	if a == nil {
		return nil
	}
	activities := []any{struct {
		*Activity
		ApplicationID string `json:"application_id"`
	}{Activity: a, ApplicationID: g.clientID}}
	status := g.status
	if status == "" {
		status = "online"
	}
	payload := map[string]any{
		"op": 3,
		"d": map[string]any{
			"since":      nil,
			"activities": activities,
			// Discord requires a status on every presence update (missing
			// it closes the connection with 4002), so each update carries
			// the one the user picked from the dashboard.
			"status": status,
			"afk":    false,
		},
	}
	if err := writeFrame(conn, payload); err != nil {
		return err
	}
	if g.debug {
		g.log.Debug("gateway: presence sent", "has_artwork", a.Assets != nil, "timestamps", a.Timestamps)
	}
	return nil
}

func writeFrame(conn *websocket.Conn, payload any) error {
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return conn.WriteJSON(payload)
}
