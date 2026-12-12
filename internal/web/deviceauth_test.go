package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/settings"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

// fakeDeviceAuth is an in-memory deviceAuthClient so the device endpoints can
// be tested without touching discord. set state to change what Poll hands back.
type fakeDeviceAuth struct {
	state      string
	status     discord.DeviceStatus
	startErr   error
	pollErr    error
	startCount int
	pollCount  int
	cancelled  bool
}

func (f *fakeDeviceAuth) RequestDeviceCode(ctx context.Context) (discord.DeviceStatus, error) {
	f.startCount++
	if f.startErr != nil {
		return discord.DeviceStatus{}, f.startErr
	}
	return f.status, nil
}

func (f *fakeDeviceAuth) PollDeviceAuthorization(ctx context.Context) (discord.DeviceStatus, error) {
	f.pollCount++
	if f.pollErr != nil {
		return f.status, f.pollErr
	}
	return f.status, nil
}

func (f *fakeDeviceAuth) CancelDeviceAuthorization() { f.cancelled = true }

func newDeviceTestServer(t *testing.T, fake *fakeDeviceAuth) *Server {
	t.Helper()
	cfg := &config.Config{}
	prefs, err := settings.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, nil, nil, sources.NewJellyfin(cfg, slog.Default()), sources.NewPlex(cfg, slog.Default()), prefs, slog.Default())
	if fake != nil {
		srv.SetDeviceAuth(fake)
	}
	return srv
}

func TestDeviceEndpointsUnavailableWithoutClient(t *testing.T) {
	srv := newDeviceTestServer(t, nil)
	for _, req := range []*http.Request{
		httptest.NewRequest("POST", "/auth/discord/device", nil),
		httptest.NewRequest("GET", "/auth/discord/device/status", nil),
		httptest.NewRequest("POST", "/auth/discord/device/cancel", nil),
		httptest.NewRequest("GET", "/auth/discord/device/qr", nil),
	} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status = %d, want 503 when no device client is wired", req.Method, req.URL.Path, rec.Code)
		}
	}
}

func TestDeviceStartReturnsCodeAndLink(t *testing.T) {
	fake := &fakeDeviceAuth{status: discord.DeviceStatus{
		State:     discord.DevicePending,
		UserCode:  "BD12",
		Link:      "https://discord.com/activate?code=BD12",
		ExpiresAt: time.Now().Add(5 * time.Minute),
	}}
	srv := newDeviceTestServer(t, fake)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/auth/discord/device", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v deviceStatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != discord.DevicePending || v.UserCode != "BD12" {
		t.Errorf("bad start view: %+v", v)
	}
	if v.ExpiresAt == 0 {
		t.Error("expiry timestamp missing from the view")
	}
	if fake.startCount != 1 {
		t.Errorf("start count = %d, want 1", fake.startCount)
	}
}

func TestDeviceStartUpstreamFailure(t *testing.T) {
	fake := &fakeDeviceAuth{startErr: errors.New("discord said no")}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/auth/discord/device", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
}

func TestDeviceStatusPollsAndReports(t *testing.T) {
	fake := &fakeDeviceAuth{status: discord.DeviceStatus{
		State:     discord.DeviceAuthorized,
		UserCode:  "BD12",
		Link:      "https://discord.com/activate?code=BD12",
		ExpiresAt: time.Now().Add(time.Minute),
		UserName:  "Tester",
	}}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/auth/discord/device/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var v deviceStatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != discord.DeviceAuthorized || v.UserName != "Tester" {
		t.Errorf("bad status view: %+v", v)
	}
	if fake.pollCount != 1 {
		t.Errorf("poll count = %d, want 1", fake.pollCount)
	}
}

func TestDeviceStatusTransientError(t *testing.T) {
	fake := &fakeDeviceAuth{
		status:  discord.DeviceStatus{State: discord.DevicePending},
		pollErr: errors.New("connection refused"),
	}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/auth/discord/device/status", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
}

func TestDeviceCancelDropsSession(t *testing.T) {
	fake := &fakeDeviceAuth{}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/auth/discord/device/cancel", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !fake.cancelled {
		t.Error("cancel did not reach the device client")
	}
	var v deviceStatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != discord.DeviceIdle {
		t.Errorf("state = %q, want idle", v.State)
	}
}

func TestDeviceQRReturnsPNG(t *testing.T) {
	fake := &fakeDeviceAuth{status: discord.DeviceStatus{
		State: discord.DevicePending,
		Link:  "https://discord.com/activate?code=BD12",
	}}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/auth/discord/device/qr", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
	// png magic bytes
	if len(rec.Body.Bytes()) < 8 || rec.Body.Bytes()[0] != 0x89 || rec.Body.Bytes()[1] != 'P' {
		t.Error("body is not a png")
	}
}

func TestDeviceQRWithoutSession(t *testing.T) {
	fake := &fakeDeviceAuth{status: discord.DeviceStatus{State: discord.DeviceIdle}}
	srv := newDeviceTestServer(t, fake)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/auth/discord/device/qr", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 when there is no link yet", rec.Code)
	}
}
