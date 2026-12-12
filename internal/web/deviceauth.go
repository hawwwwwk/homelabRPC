package web

import (
	"context"
	"net/http"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/skip2/go-qrcode"
)

// deviceAuthClient is the slice of discord.OAuth the device authorization
// handlers need. It is an interface so tests can inject a fake instead of
// calling the real discord api.
type deviceAuthClient interface {
	RequestDeviceCode(ctx context.Context) (discord.DeviceStatus, error)
	PollDeviceAuthorization(ctx context.Context) (discord.DeviceStatus, error)
	CancelDeviceAuthorization()
}

// deviceStatusView is what the ui gets for the device authorization screen.
// state is one of the discord.Device* constants. ExpiresAt is unix millis so
// the countdown can tick locally between polls.
type deviceStatusView struct {
	State     string `json:"state"`
	UserCode  string `json:"userCode,omitempty"`
	Link      string `json:"link,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
	Error     string `json:"error,omitempty"`
	UserName  string `json:"userName,omitempty"`
}

func deviceView(st discord.DeviceStatus) deviceStatusView {
	v := deviceStatusView{
		State:    st.State,
		UserCode: st.UserCode,
		Link:     st.Link,
		Error:    st.Error,
		UserName: st.UserName,
	}
	if !st.ExpiresAt.IsZero() {
		v.ExpiresAt = st.ExpiresAt.UnixMilli()
	}
	return v
}

// handleDeviceStart kicks off a device authorization (rfc 8628) and hands the
// user code + activation link to the ui. any previous session is discarded so
// a re-start always begins fresh.
func (s *Server) handleDeviceStart(w http.ResponseWriter, r *http.Request) {
	if s.device == nil {
		http.Error(w, "discord device auth is not available", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	st, err := s.device.RequestDeviceCode(ctx)
	if err != nil {
		s.log.Warn("discord device authorize", "error", err)
		http.Error(w, "could not start discord sign in: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, deviceView(st))
}

// handleDeviceStatus mirrors the session state. the discord package polls the
// token endpoint on demand there, honoring the interval, so this endpoint is
// safe to hit as often as the ui likes. once the exchange succeeds the gateway
// is woken so it connects right away instead of waiting for its next retry.
func (s *Server) handleDeviceStatus(w http.ResponseWriter, r *http.Request) {
	if s.device == nil {
		http.Error(w, "discord device auth is not available", http.StatusServiceUnavailable)
		return
	}
	st, err := s.device.PollDeviceAuthorization(r.Context())
	if err != nil {
		// transient: the session survives and the ui keeps polling
		s.log.Warn("discord device poll", "error", err)
		http.Error(w, "could not check discord sign in: "+err.Error(), http.StatusBadGateway)
		return
	}
	if st.State == discord.DeviceAuthorized && s.gw != nil {
		// wake is non-blocking and idempotent, so repeat polls are fine
		s.gw.Wake()
	}
	writeJSON(w, deviceView(st))
}

// handleDeviceCancel drops the in-flight session.
func (s *Server) handleDeviceCancel(w http.ResponseWriter, r *http.Request) {
	if s.device == nil {
		http.Error(w, "discord device auth is not available", http.StatusServiceUnavailable)
		return
	}
	s.device.CancelDeviceAuthorization()
	writeJSON(w, deviceStatusView{State: discord.DeviceIdle})
}

// handleDeviceQR renders the activation link as a qr png, for phones that
// would rather scan than type the user code.
func (s *Server) handleDeviceQR(w http.ResponseWriter, r *http.Request) {
	if s.device == nil {
		http.Error(w, "discord device auth is not available", http.StatusServiceUnavailable)
		return
	}
	st, err := s.device.PollDeviceAuthorization(r.Context())
	if err != nil {
		s.log.Warn("discord device qr", "error", err)
		http.Error(w, "could not check discord sign in: "+err.Error(), http.StatusBadGateway)
		return
	}
	if st.Link == "" {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(st.Link, qrcode.Medium, 256)
	if err != nil {
		s.log.Warn("discord device qr encode", "error", err)
		http.Error(w, "could not render the qr code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}
