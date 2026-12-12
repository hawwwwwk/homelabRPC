package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Device authorization (RFC 8628). Discord's oauth metadata doesn't advertise
// the device grant, but the endpoints work for public clients: client_id goes
// in the form body and no secret is needed. verified live against the shared
// app on 2026-12-11.
const (
	deviceAuthorizeURL = apiBase + "/oauth2/device/authorize"
	deviceTokenURL     = apiBase + "/oauth2/token"
	// deviceCodeGrant is the rfc 8628 grant type for the device flow.
	deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// slowDownStep is how much the poll interval grows when discord asks us
	// to slow down (rfc 8628 section 3.5).
	slowDownStep = 5 * time.Second
)

// Device flow states reported to the ui.
const (
	DeviceIdle       = "idle"       // no session in flight
	DevicePending    = "pending"    // waiting for the user to approve
	DeviceAuthorized = "authorized" // tokens exchanged and saved
	DeviceExpired    = "expired"    // the user code timed out
	DeviceDenied     = "denied"     // the user explicitly denied the request
	DeviceError      = "error"      // terminal protocol error
)

// DeviceCode is the payload of the device authorization request (rfc 8628
// section 3.2).
type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// DeviceStatus is a snapshot of the in-flight device authorization, ready to
// serialize for the ui. Error carries a terminal or transient message.
type DeviceStatus struct {
	State     string
	UserCode  string
	Link      string
	ExpiresAt time.Time
	Interval  time.Duration
	Error     string
	UserName  string // set once the state is authorized
}

// deviceSession is the server-side state of one device authorization attempt,
// guarded by its own mutex. The web layer polls it; the polling itself lives
// here so the interval and expiry semantics stay in one place.
type deviceSession struct {
	mu       sync.Mutex
	started  bool
	code     string
	userCode string
	link     string
	// expiresAt is when the user code dies, interval the current poll delay
	// (it grows on slow_down), nextPoll the earliest next token request.
	expiresAt time.Time
	interval  time.Duration
	nextPoll  time.Time
	state     string
	errMsg    string
}

// RequestDeviceCode starts a new device authorization and installs it as the
// active session, discarding any previous one. Public clients authenticate
// with the client id alone, no secret involved.
func (o *OAuth) RequestDeviceCode(ctx context.Context) (DeviceStatus, error) {
	form := url.Values{}
	form.Set("client_id", o.cfg.DiscordClientID)
	form.Set("scope", o.cfg.DiscordScopes)
	if o.cfg.DiscordClientSecret != "" {
		form.Set("client_secret", o.cfg.DiscordClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, deviceAuthorizeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return DeviceStatus{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.client.Do(req)
	if err != nil {
		return DeviceStatus{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return DeviceStatus{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return DeviceStatus{}, fmt.Errorf("device authorize: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var dc DeviceCode
	if err := json.Unmarshal(body, &dc); err != nil {
		return DeviceStatus{}, fmt.Errorf("device authorize: %s: %s", resp.Status, body)
	}
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return DeviceStatus{}, fmt.Errorf("device authorize: incomplete response")
	}

	interval := time.Duration(dc.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second // rfc 8628 default when the server omits it
	}
	expires := time.Duration(dc.ExpiresIn) * time.Second
	if expires <= 0 {
		expires = 5 * time.Minute
	}
	link := dc.VerificationURIComplete
	if link == "" {
		link = dc.VerificationURI
	}

	s := &o.device
	s.mu.Lock()
	s.started = true
	s.code = dc.DeviceCode
	s.userCode = dc.UserCode
	s.link = link
	s.expiresAt = time.Now().Add(expires)
	s.interval = interval
	s.nextPoll = time.Now().Add(interval) // wait one full interval before the first poll
	s.state = DevicePending
	s.errMsg = ""
	st := o.deviceStatus(s)
	s.mu.Unlock()
	return st, nil
}

// PollDeviceAuthorization exchanges the device code for tokens, honoring
// discord's poll interval: calls that arrive sooner than the interval since
// the last request return the cached state without touching the network.
//
// Terminal outcomes (expired, denied, protocol errors) become the session
// state. Transport failures return the error while the session stays pending,
// so the caller can simply retry later.
func (o *OAuth) PollDeviceAuthorization(ctx context.Context) (DeviceStatus, error) {
	s := &o.device
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started {
		return DeviceStatus{State: DeviceIdle}, nil
	}
	if s.state != DevicePending {
		return o.deviceStatus(s), nil
	}
	now := time.Now()
	if !now.Before(s.expiresAt) {
		s.state = DeviceExpired
		return o.deviceStatus(s), nil
	}
	if now.Before(s.nextPoll) {
		return o.deviceStatus(s), nil
	}

	form := url.Values{}
	form.Set("grant_type", deviceCodeGrant)
	form.Set("device_code", s.code)
	form.Set("client_id", o.cfg.DiscordClientID)
	if o.cfg.DiscordClientSecret != "" {
		form.Set("client_secret", o.cfg.DiscordClientSecret)
	}
	// reschedule before the request so even transport failures back off by
	// one interval instead of hammering on every ui poll
	s.nextPoll = now.Add(s.interval)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, deviceTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		s.errMsg = "discord unreachable, will retry"
		return o.deviceStatus(s), err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.client.Do(req)
	if err != nil {
		s.errMsg = "discord unreachable, will retry"
		return o.deviceStatus(s), err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		s.errMsg = "discord unreachable, will retry"
		return o.deviceStatus(s), err
	}

	// 429 / 5xx: retryable. honor retry-after when present
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		wait := s.interval
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				wait = time.Duration(secs) * time.Second
			}
		}
		s.nextPoll = time.Now().Add(wait)
		s.errMsg = fmt.Sprintf("discord rate limited (%s), will retry", resp.Status)
		return o.deviceStatus(s), nil
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		s.errMsg = fmt.Sprintf("device token endpoint: %s", resp.Status)
		return o.deviceStatus(s), fmt.Errorf("device token endpoint: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	switch tr.Error {
	case "":
		if tr.AccessToken == "" {
			s.errMsg = "device token endpoint: no access token in response"
			return o.deviceStatus(s), fmt.Errorf("device token endpoint: no access token in response")
		}
		// success: persist through the same path the pkce callback uses. a
		// failure here is terminal because the device code is single use
		if err := o.saveToken(ctx, &tr); err != nil {
			s.state = DeviceError
			s.errMsg = "signed in, but could not save the account: " + err.Error()
			return o.deviceStatus(s), fmt.Errorf("save device token: %w", err)
		}
		s.state = DeviceAuthorized
		s.errMsg = ""
		return o.deviceStatus(s), nil
	case "authorization_pending":
		// keep waiting, nextPoll already accounts for the interval
		return o.deviceStatus(s), nil
	case "slow_down":
		s.interval += slowDownStep
		s.nextPoll = time.Now().Add(s.interval)
		return o.deviceStatus(s), nil
	case "expired_token":
		s.state = DeviceExpired
		return o.deviceStatus(s), nil
	case "access_denied":
		s.state = DeviceDenied
		return o.deviceStatus(s), nil
	default:
		// any other error code is terminal per rfc 8628 section 4.2
		s.state = DeviceError
		s.errMsg = tr.Error
		if tr.Description != "" {
			s.errMsg += ": " + tr.Description
		}
		return o.deviceStatus(s), nil
	}
}

// CancelDeviceAuthorization drops the in-flight session, if any. The mutex
// itself is left alone (assigning over it would unlock it from under us), so
// the fields are cleared one by one.
func (o *OAuth) CancelDeviceAuthorization() {
	s := &o.device
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = false
	s.code = ""
	s.userCode = ""
	s.link = ""
	s.expiresAt = time.Time{}
	s.interval = 0
	s.nextPoll = time.Time{}
	s.state = ""
	s.errMsg = ""
}

// deviceStatus snapshots the session for the ui, plus the linked account
// name once the exchange succeeded. The caller holds s.mu; the store has its
// own lock.
func (o *OAuth) deviceStatus(s *deviceSession) DeviceStatus {
	st := DeviceStatus{
		State:     s.state,
		UserCode:  s.userCode,
		Link:      s.link,
		ExpiresAt: s.expiresAt,
		Interval:  s.interval,
		Error:     s.errMsg,
	}
	if s.state == DeviceAuthorized {
		if t, ok := o.store.Get(); ok {
			st.UserName = t.User.GlobalName
			if st.UserName == "" {
				st.UserName = t.User.Username
			}
		}
	}
	return st
}
