package discord

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

const deviceAuthorizeBody = `{"device_code":"dev-code","user_code":"BD12","verification_uri":"https://discord.com/activate","verification_uri_complete":"https://discord.com/activate?code=BD12","expires_in":300,"interval":1}`

func newDeviceTestOAuth(t *testing.T, secret string) (*OAuth, *tokens.Store) {
	t.Helper()
	cfg := &config.Config{
		DiscordClientID:     "app-id",
		DiscordClientSecret: secret,
		DiscordScopes:       config.DefaultScopes,
	}
	store, err := tokens.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewOAuth(cfg, store, slog.Default()), store
}

func deviceResponse(status int, body string, headers map[string]string) *http.Response {
	resp := &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
	for k, v := range headers {
		resp.Header.Set(k, v)
	}
	return resp
}

// forceDue pushes the next poll time into the past so the interval guard
// doesn't swallow the test's poll calls.
func forceDue(o *OAuth) {
	o.device.mu.Lock()
	o.device.nextPoll = time.Now().Add(-time.Second)
	o.device.mu.Unlock()
}

func TestDeviceRequestUsesPublicClientAuth(t *testing.T) {
	for _, tc := range []struct {
		name, secret string
	}{
		{name: "public"},
		{name: "confidential", secret: "custom-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oauth, _ := newDeviceTestOAuth(t, tc.secret)
			var path string
			oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				path = r.URL.Path
				if err := r.ParseForm(); err != nil {
					return nil, err
				}
				form := r.PostForm
				if form.Get("client_id") != "app-id" {
					t.Error("device authorize has wrong client ID")
				}
				if form.Get("scope") != config.DefaultScopes {
					t.Errorf("device authorize has wrong scope %q", form.Get("scope"))
				}
				if form.Has("client_secret") != (tc.secret != "") || form.Get("client_secret") != tc.secret {
					t.Error("device authorize has wrong client authentication")
				}
				return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
			})

			st, err := oauth.RequestDeviceCode(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if path != "/api/v10/oauth2/device/authorize" {
				t.Errorf("requested %q, want the device authorize endpoint", path)
			}
			if st.State != DevicePending || st.UserCode != "BD12" {
				t.Errorf("bad pending status: %+v", st)
			}
			if st.Link != "https://discord.com/activate?code=BD12" {
				t.Errorf("bad activation link %q", st.Link)
			}
			if st.Interval != time.Second {
				t.Errorf("interval = %v, want 1s", st.Interval)
			}
			if d := time.Until(st.ExpiresAt); d < 290*time.Second || d > 300*time.Second {
				t.Errorf("expiry = %v from now, want ~300s", d)
			}
		})
	}
}

func TestDeviceRequestDefaultsInterval(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return deviceResponse(http.StatusOK, `{"device_code":"dc","user_code":"X","verification_uri":"https://discord.com/activate","expires_in":600}`, nil), nil
	})
	st, err := oauth.RequestDeviceCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Interval != 5*time.Second {
		t.Errorf("interval = %v, want the rfc default 5s", st.Interval)
	}
	if d := time.Until(st.ExpiresAt); d < 590*time.Second || d > 600*time.Second {
		t.Errorf("expiry = %v from now, want ~600s", d)
	}
	// no verification_uri_complete: the plain uri is the fallback link
	if st.Link != "https://discord.com/activate" {
		t.Errorf("link = %q, want the plain verification uri", st.Link)
	}
}

func TestDevicePollRespectsInterval(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	var tokenCalls int
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v10/oauth2/device/authorize":
			return deviceResponse(http.StatusOK, strings.Replace(deviceAuthorizeBody, `"interval":1`, `"interval":60`, 1), nil), nil
		case "/api/v10/oauth2/token":
			tokenCalls++
			return deviceResponse(http.StatusBadRequest, `{"error":"authorization_pending"}`, nil), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})

	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DevicePending {
		t.Errorf("state = %q, want pending", st.State)
	}
	if tokenCalls != 0 {
		t.Fatalf("polled discord %d times inside the interval, want 0", tokenCalls)
	}
}

func TestDevicePollPendingSlowDownSuccess(t *testing.T) {
	oauth, store := newDeviceTestOAuth(t, "")
	var calls []string
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		switch r.URL.Path {
		case "/api/v10/oauth2/device/authorize":
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		case "/api/v10/oauth2/token":
			form := r.PostForm
			if form.Get("grant_type") != deviceCodeGrant {
				t.Errorf("grant type = %q, want %q", form.Get("grant_type"), deviceCodeGrant)
			}
			if form.Get("device_code") != "dev-code" || form.Get("client_id") != "app-id" {
				t.Error("token poll has wrong parameters")
			}
			calls = append(calls, "token")
			switch len(calls) {
			case 1:
				return deviceResponse(http.StatusBadRequest, `{"error":"slow_down"}`, nil), nil
			case 2:
				return deviceResponse(http.StatusBadRequest, `{"error":"authorization_pending"}`, nil), nil
			default:
				return deviceResponse(http.StatusOK, `{"access_token":"dev-access","refresh_token":"dev-refresh","token_type":"Bearer","scope":"openid","expires_in":604800}`, nil), nil
			}
		case "/api/v10/users/@me":
			calls = append(calls, "user")
			return deviceResponse(http.StatusOK, `{"id":"42","username":"tester","global_name":"Tester"}`, nil), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})

	st, err := oauth.RequestDeviceCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Interval != time.Second {
		t.Fatalf("interval = %v, want 1s", st.Interval)
	}

	// slow_down grows the interval by 5s per rfc 8628
	forceDue(oauth)
	st, err = oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DevicePending {
		t.Errorf("state after slow_down = %q, want pending", st.State)
	}
	if st.Interval != 6*time.Second {
		t.Errorf("interval after slow_down = %v, want 6s", st.Interval)
	}

	// still pending, no state change
	forceDue(oauth)
	st, err = oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DevicePending {
		t.Errorf("state = %q, want pending", st.State)
	}

	// success: tokens are saved through the normal path and the status
	// carries the linked account name
	forceDue(oauth)
	st, err = oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DeviceAuthorized {
		t.Errorf("state = %q, want authorized", st.State)
	}
	if st.UserName != "Tester" {
		t.Errorf("user name = %q, want Tester", st.UserName)
	}
	tok, ok := store.Get()
	if !ok || tok.AccessToken != "dev-access" || tok.RefreshToken != "dev-refresh" {
		t.Errorf("token store = %+v, want the device tokens", tok)
	}
	if tok.User.GlobalName != "Tester" || tok.User.ID != "42" {
		t.Errorf("stored user = %+v", tok.User)
	}

	// a terminal state stops polling entirely
	forceDue(oauth)
	before := len(calls)
	st, err = oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DeviceAuthorized || len(calls) != before {
		t.Errorf("post-success poll changed state (%q) or hit the network (%d new calls)", st.State, len(calls)-before)
	}
}

func TestDevicePollTerminalStates(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantState, wantErr string
	}{
		{name: "expired", body: `{"error":"expired_token"}`, wantState: DeviceExpired},
		{name: "denied", body: `{"error":"access_denied"}`, wantState: DeviceDenied},
		{name: "invalid grant", body: `{"error":"invalid_grant","error_description":"code consumed"}`, wantState: DeviceError, wantErr: "invalid_grant: code consumed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oauth, _ := newDeviceTestOAuth(t, "")
			oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v10/oauth2/device/authorize":
					return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
				case "/api/v10/oauth2/token":
					return deviceResponse(http.StatusBadRequest, tc.body, nil), nil
				}
				return deviceResponse(http.StatusNotFound, `{}`, nil), nil
			})
			if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
				t.Fatal(err)
			}
			forceDue(oauth)
			st, err := oauth.PollDeviceAuthorization(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if st.State != tc.wantState {
				t.Errorf("state = %q, want %q", st.State, tc.wantState)
			}
			if tc.wantErr != "" && st.Error != tc.wantErr {
				t.Errorf("error = %q, want %q", st.Error, tc.wantErr)
			}
		})
	}
}

func TestDevicePollClientSideExpiry(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	var tokenCalls int
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v10/oauth2/device/authorize":
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		case "/api/v10/oauth2/token":
			tokenCalls++
			return deviceResponse(http.StatusBadRequest, `{"error":"authorization_pending"}`, nil), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})
	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	// expire the code locally: the poll must flip to expired without asking
	oauth.device.mu.Lock()
	oauth.device.expiresAt = time.Now().Add(-time.Second)
	oauth.device.nextPoll = time.Now().Add(-time.Second)
	oauth.device.mu.Unlock()

	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DeviceExpired {
		t.Errorf("state = %q, want expired", st.State)
	}
	if tokenCalls != 0 {
		t.Errorf("expired code still polled discord %d times", tokenCalls)
	}
}

func TestDevicePollTransportErrorStaysPending(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v10/oauth2/device/authorize" {
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		}
		return nil, errors.New("connection refused")
	})
	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	forceDue(oauth)
	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err == nil {
		t.Fatal("transport failure should surface as an error")
	}
	if st.State != DevicePending {
		t.Errorf("state = %q, want the session to stay pending", st.State)
	}
	if st.Error == "" {
		t.Error("transient failure should still be reported in the status")
	}
}

func TestDevicePollRateLimitedBacksOff(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v10/oauth2/device/authorize":
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		case "/api/v10/oauth2/token":
			return deviceResponse(http.StatusTooManyRequests, `{}`, map[string]string{"Retry-After": "9"}), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})
	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	forceDue(oauth)
	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DevicePending {
		t.Errorf("state = %q, want pending", st.State)
	}
	oauth.device.mu.Lock()
	next := time.Until(oauth.device.nextPoll)
	oauth.device.mu.Unlock()
	if next < 8*time.Second || next > 9*time.Second {
		t.Errorf("next poll in %v, want the retry-after window (~9s)", next)
	}
}

func TestDeviceCancelDropsSession(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v10/oauth2/device/authorize" {
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})
	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	oauth.CancelDeviceAuthorization()
	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != DeviceIdle || st.UserCode != "" {
		t.Errorf("after cancel: %+v, want idle with no code", st)
	}
}

func TestDeviceSaveFailureIsTerminal(t *testing.T) {
	oauth, _ := newDeviceTestOAuth(t, "")
	var tokenCalls int
	oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v10/oauth2/device/authorize":
			return deviceResponse(http.StatusOK, deviceAuthorizeBody, nil), nil
		case "/api/v10/oauth2/token":
			tokenCalls++
			return deviceResponse(http.StatusOK, `{"access_token":"dev-access","refresh_token":"dev-refresh","expires_in":604800}`, nil), nil
		case "/api/v10/users/@me":
			// the exchange worked but the profile fetch fails: the device
			// code is consumed, so this must not loop
			return deviceResponse(http.StatusBadGateway, `{"message":"unknown user"}`, nil), nil
		}
		return deviceResponse(http.StatusNotFound, `{}`, nil), nil
	})
	if _, err := oauth.RequestDeviceCode(t.Context()); err != nil {
		t.Fatal(err)
	}
	forceDue(oauth)
	st, err := oauth.PollDeviceAuthorization(t.Context())
	if err == nil {
		t.Fatal("save failure should surface as an error")
	}
	if st.State != DeviceError {
		t.Errorf("state = %q, want error", st.State)
	}
	forceDue(oauth)
	if _, err := oauth.PollDeviceAuthorization(t.Context()); err != nil {
		t.Fatal(err)
	}
	if tokenCalls != 1 {
		t.Errorf("token endpoint called %d times, want 1 (terminal state must not re-poll)", tokenCalls)
	}
}
