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

type Gateway struct {
	oauth    *OAuth
	clientID string
	log      *slog.Logger
	debug    bool

	mu      sync.Mutex // protects current, conn, and websocket writes after identify
	current *Activity
	conn    *websocket.Conn

	wake chan struct{} // signals the Run loop to retry now

	connected atomic.Bool
	lastErr   atomic.Value // string
	user      atomic.Pointer[tokens.User]
}

func NewGateway(oauth *OAuth, clientID string, debug bool, log *slog.Logger) *Gateway {
	return &Gateway{oauth: oauth, clientID: clientID, log: log, debug: debug, wake: make(chan struct{}, 1)}
}

// Wake nudges the reconnect loop to retry immediately, e.g. right after a
// successful oauth link, instead of waiting for the poll interval.
func (g *Gateway) Wake() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// SetActivity updates the presence. nil clears it. Duplicate updates are skipped.
func (g *Gateway) SetActivity(a *Activity) {
	g.mu.Lock()
	defer g.mu.Unlock()
	newJSON, _ := json.Marshal(a)
	oldJSON, _ := json.Marshal(g.current)
	g.current = a

	if g.conn != nil && string(newJSON) != string(oldJSON) {
		if err := g.sendPresence(g.conn, a); err != nil {
			g.log.Warn("presence send failed", "error", err)
			g.conn.Close()
		}
	}
}

func (g *Gateway) Connected() bool { return g.connected.Load() }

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
	backoff := time.Second
	for ctx.Err() == nil {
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
		g.connected.Store(false)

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

func (g *Gateway) resolveGatewayURL(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/gateway", nil)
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
	wsURL, err := g.resolveGatewayURL(ctx)
	if err != nil {
		return fmt.Errorf("resolve gateway: %w", err)
	}
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return errUnauthorized
		}
		return fmt.Errorf("dial gateway: %w", err)
	}

	defer func() {
		g.mu.Lock()
		g.conn = nil
		g.connected.Store(false)
		g.mu.Unlock()
		conn.Close()
	}()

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
	hbDone := make(chan struct{})
	defer close(hbDone)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-hbDone:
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

	// send current presence right after we're ready (handled in read loop)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(interval * 3))
		var f frame
		if err := conn.ReadJSON(&f); err != nil {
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
					json.Unmarshal(f.D, &readyData)
				}
				g.mu.Lock()
				g.conn = conn
				var err error
				if g.current != nil {
					err = g.sendPresence(conn, g.current)
				}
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
	activities := []any{}
	if a != nil {
		activities = append(activities, struct {
			*Activity
			ApplicationID string `json:"application_id"`
		}{Activity: a, ApplicationID: g.clientID})
	}
	payload := map[string]any{
		"op": 3,
		"d": map[string]any{
			"since":      nil,
			"activities": activities,
			"status":     "online",
			"afk":        false,
		},
	}
	if err := writeFrame(conn, payload); err != nil {
		return err
	}
	if g.debug && a != nil {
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
