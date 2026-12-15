package discord

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

// fakeTokens hands out a canned token so the gateway never needs a real
// linked account.
type fakeTokens struct{}

func (fakeTokens) Token(context.Context) (*tokens.StoredToken, error) {
	return &tokens.StoredToken{AccessToken: "fake-access-token", TokenType: "Bearer"}, nil
}

// fakeGateway is a local stand-in for the discord gateway. it serves the
// /gateway url resolver endpoint, upgrades the websocket, sends a hello, and
// answers identify with a READY. everything the client sends is recorded.
type fakeGateway struct {
	upgrader websocket.Upgrader

	mu     sync.Mutex
	frames []frame // frames received from the client, in order
	conns  int     // websocket connections accepted
	closed int     // connections whose read loop has exited

	ready    chan struct{} // signaled when an identify is answered
	connGone chan struct{} // signaled once per closed connection
}

func newFakeGateway(t *testing.T) (*fakeGateway, *Gateway) {
	t.Helper()
	f := &fakeGateway{
		upgrader: websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }},
		ready:    make(chan struct{}, 32),
		connGone: make(chan struct{}, 32),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/gateway", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// the client appends /?v=10&encoding=json to whatever url we hand out
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws://" + r.Host + "/ws"})
	})
	// trailing slash matters: the client appends /?v=10&encoding=json to the
	// url we hand out, so the dial lands on /ws/ and ServeMux would 301 a
	// bare /ws registration, breaking the handshake
	mux.HandleFunc("/ws/", f.handleWS)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	oldBase := gatewayAPIBase
	gatewayAPIBase = ts.URL
	t.Cleanup(func() { gatewayAPIBase = oldBase })

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw := NewGateway(fakeTokens{}, "test-app-id", false, log)
	return f, gw
}

func (f *fakeGateway) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := f.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.conns++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.closed++
		f.mu.Unlock()
		select {
		case f.connGone <- struct{}{}:
		default:
		}
		conn.Close()
	}()

	if err := conn.WriteJSON(map[string]any{
		"op": 10,
		"d":  map[string]any{"heartbeat_interval": 45000},
	}); err != nil {
		return
	}
	for {
		var fr frame
		if err := conn.ReadJSON(&fr); err != nil {
			return
		}
		f.mu.Lock()
		f.frames = append(f.frames, fr)
		f.mu.Unlock()
		if fr.Op == 2 {
			select {
			case f.ready <- struct{}{}:
			default:
			}
			err := conn.WriteJSON(map[string]any{
				"op": 0, "t": "READY", "s": 1,
				"d": map[string]any{
					"v": 1,
					"user": map[string]any{
						"id": "1234", "username": "tester", "global_name": "Tester",
					},
				},
			})
			if err != nil {
				return
			}
		}
	}
}

func (f *fakeGateway) stats() (conns, closed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns, f.closed
}

func (f *fakeGateway) framesCopy() []frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]frame(nil), f.frames...)
}

func (f *fakeGateway) op3s() []frame {
	var out []frame
	for _, fr := range f.framesCopy() {
		if fr.Op == 3 {
			out = append(out, fr)
		}
	}
	return out
}

func (f *fakeGateway) waitReady(t *testing.T) {
	t.Helper()
	select {
	case <-f.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the client to identify")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestGatewayIdleLifecycle covers the whole fix: idle means no session at
// all, playback opens exactly one, clearing closes it gracefully with no
// reconnect and no empty presence, and starting playback again works.
func TestGatewayIdleLifecycle(t *testing.T) {
	f, gw := newFakeGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go gw.Run(ctx)

	// idle is the default state: no activity means no session, not a failure
	time.Sleep(1200 * time.Millisecond) // spans two idle re-checks
	if conns, _ := f.stats(); conns != 0 {
		t.Fatalf("idle gateway dialed discord %d times, want 0", conns)
	}
	if gw.Connected() {
		t.Error("connected = true while idle with no activity")
	}
	if gw.HasActivity() {
		t.Error("has activity = true with nothing set")
	}

	// playback starts: the session comes up and publishes exactly one presence
	gw.SetActivity(&Activity{Name: "Severance", ActivityType: ActivityTypeWatching, State: "S01E01"})
	f.waitReady(t)
	waitFor(t, "gateway connected", gw.Connected)

	if conns, _ := f.stats(); conns != 1 {
		t.Errorf("connections = %d, want 1", conns)
	}
	p3 := f.op3s()
	if len(p3) != 1 {
		t.Fatalf("presence updates = %d, want 1", len(p3))
	}
	var pd struct {
		Since      *json.RawMessage `json:"since"`
		Activities []struct {
			Name          string `json:"name"`
			Type          int    `json:"type"`
			ApplicationID string `json:"application_id"`
		} `json:"activities"`
		Status *string `json:"status"`
	}
	if err := json.Unmarshal(p3[0].D, &pd); err != nil {
		t.Fatalf("decode presence: %v", err)
	}
	if pd.Status == nil || *pd.Status != "online" {
		t.Errorf("presence status = %v, want online (the shipped default)", pd.Status)
	}
	if len(pd.Activities) != 1 || pd.Activities[0].Name != "Severance" {
		t.Errorf("activities = %+v, want the one set activity", pd.Activities)
	}
	if pd.Activities[0].ApplicationID != "test-app-id" {
		t.Errorf("application id = %q, want test-app-id", pd.Activities[0].ApplicationID)
	}

	// a duplicate update changes nothing on the wire
	gw.SetActivity(&Activity{Name: "Severance", ActivityType: ActivityTypeWatching, State: "S01E01"})
	time.Sleep(200 * time.Millisecond)
	if n := len(f.op3s()); n != 1 {
		t.Errorf("presence updates after duplicate = %d, want 1", n)
	}

	// a changed activity goes out as a new presence update
	gw.SetActivity(&Activity{Name: "Severance", ActivityType: ActivityTypeWatching, State: "S01E02"})
	waitFor(t, "updated presence", func() bool { return len(f.op3s()) == 2 })

	// playback ends: the session closes gracefully, stays closed, and never
	// publishes an empty presence that would keep the rpc online
	gw.SetActivity(nil)
	waitFor(t, "session close", func() bool { _, closed := f.stats(); return closed == 1 })
	waitFor(t, "gateway disconnected", func() bool { return !gw.Connected() })
	time.Sleep(1200 * time.Millisecond) // a broken loop would reconnect here
	if conns, _ := f.stats(); conns != 1 {
		t.Errorf("connections after idle = %d, want 1 (no reconnect while idle)", conns)
	}
	for _, fr := range f.framesCopy() {
		if fr.Op != 3 {
			continue
		}
		var d struct {
			Activities []json.RawMessage `json:"activities"`
		}
		_ = json.Unmarshal(fr.D, &d)
		if len(d.Activities) == 0 {
			t.Error("empty presence update sent; that keeps the rpc online")
		}
	}
	if err := gw.LastError(); err != "" {
		t.Errorf("last error = %q, want none after an intentional idle", err)
	}

	// playback starts again after idling: the fresh session must work. this
	// is where a reused, already-closed stop channel would kill the new
	// connection's heartbeat instantly
	gw.SetActivity(&Activity{Name: "Arknights", ActivityType: ActivityTypeListening})
	f.waitReady(t)
	waitFor(t, "gateway reconnected", gw.Connected)
	if conns, _ := f.stats(); conns != 2 {
		t.Errorf("connections = %d, want 2", conns)
	}
	if n := len(f.op3s()); n != 3 {
		t.Errorf("presence updates = %d, want 3", n)
	}
}

// TestGatewayStopsOnContextCancel checks the shutdown path: cancelling the
// run context closes the live session and nothing reconnects afterwards.
func TestGatewayStopsOnContextCancel(t *testing.T) {
	f, gw := newFakeGateway(t)
	gw.SetActivity(&Activity{Name: "Arknights", ActivityType: ActivityTypeListening})
	ctx, cancel := context.WithCancel(context.Background())
	go gw.Run(ctx)
	f.waitReady(t)
	waitFor(t, "gateway connected", gw.Connected)

	cancel()
	waitFor(t, "session close on shutdown", func() bool { _, closed := f.stats(); return closed == 1 })
	time.Sleep(300 * time.Millisecond)
	if conns, _ := f.stats(); conns != 1 {
		t.Errorf("connections after cancel = %d, want 1", conns)
	}
	if gw.Connected() {
		t.Error("still connected after context cancel")
	}
}

// TestSetStatusLiveResends checks that changing the status re-sends presence
// on a live session, that an empty status never reaches the wire, and that a
// status change while idle does not dial discord.
func TestSetStatusLiveResends(t *testing.T) {
	f, gw := newFakeGateway(t)
	gw.SetActivity(&Activity{Name: "Severance", ActivityType: ActivityTypeWatching})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go gw.Run(ctx)
	f.waitReady(t)
	waitFor(t, "gateway connected", gw.Connected)

	gw.SetStatus("dnd")
	waitFor(t, "presence resent with the new status", func() bool { return len(f.op3s()) == 2 })
	var d struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(f.op3s()[1].D, &d); err != nil {
		t.Fatalf("decode resent presence: %v", err)
	}
	if d.Status != "dnd" {
		t.Errorf("resent status = %q, want dnd", d.Status)
	}

	// an empty status is ignored: op3 always carries one, discord rejects it
	// without
	gw.SetStatus("")
	time.Sleep(200 * time.Millisecond)
	if n := len(f.op3s()); n != 2 {
		t.Errorf("presence updates after an empty status = %d, want 2", n)
	}

	// with no activity set a status change stays local
	gw.SetActivity(nil)
	waitFor(t, "session close", func() bool { _, closed := f.stats(); return closed == 1 })
	gw.SetStatus("idle")
	time.Sleep(200 * time.Millisecond)
	if n := len(f.op3s()); n != 2 {
		t.Errorf("presence updates while idle = %d, want 2", n)
	}
}

// TestSetActivityWithoutSession checks the no-session paths do not panic:
// clearing before anything was armed, and clearing a pending activity.
func TestSetActivityWithoutSession(t *testing.T) {
	_, gw := newFakeGateway(t)
	gw.SetActivity(nil) // must not panic with no session armed
	gw.SetActivity(&Activity{Name: "Severance"})
	gw.SetActivity(nil) // no run loop, so nothing to close
	if gw.Connected() || gw.HasActivity() {
		t.Error("gateway should be idle after clearing")
	}
}