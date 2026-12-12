package discord

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestOAuthExchangeAndRefresh(t *testing.T) {
	// The verifier and challenge are the S256 example from RFC 7636.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

	for _, tc := range []struct {
		name, secret string
	}{
		{name: "public"},
		{name: "confidential", secret: "custom-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				DiscordClientID:     "app-id",
				DiscordClientSecret: tc.secret,
				DiscordRedirectURI:  config.DefaultRedirectURI(":8097"),
			}
			store, err := tokens.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			oauth := NewOAuth(cfg, store, slog.Default())
			authorize, err := url.Parse(oauth.AuthorizeURL("state", verifier))
			if err != nil {
				t.Fatal(err)
			}
			q := authorize.Query()
			if q.Get("code_challenge") != challenge || q.Get("code_challenge_method") != "S256" {
				t.Errorf("wrong PKCE challenge: %v", q)
			}
			if q.Has("code_verifier") || q.Has("client_secret") {
				t.Fatal("authorization URL exposes credentials")
			}

			oauth.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.String() {
				case tokenURL:
					if err := r.ParseForm(); err != nil {
						return nil, err
					}
					form := r.PostForm
					if form.Get("client_id") != cfg.DiscordClientID {
						t.Error("token request has wrong client ID")
					}
					if form.Has("client_secret") != (tc.secret != "") || form.Get("client_secret") != tc.secret {
						t.Error("token request has wrong client authentication")
					}
					switch form.Get("grant_type") {
					case "authorization_code":
						if form.Get("code_verifier") != verifier || form.Get("code") != "auth-code" ||
							form.Get("redirect_uri") != cfg.DiscordRedirectURI {
							t.Error("code exchange has wrong authorization parameters")
						}
						body = `{"access_token":"initial","refresh_token":"refresh","expires_in":1}`
					case "refresh_token":
						if form.Has("code_verifier") || form.Get("refresh_token") != "refresh" {
							t.Error("refresh has wrong authorization parameters")
						}
						body = `{"access_token":"updated","refresh_token":"rotated","expires_in":604800}`
					default:
						return nil, fmt.Errorf("unexpected token grant %q", form.Get("grant_type"))
					}
				case apiBase + "/users/@me":
					body = `{"id":"user-id","username":"user"}`
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})

			if err := oauth.HandleCallback(t.Context(), "auth-code", verifier); err != nil {
				t.Fatal(err)
			}
			token, err := oauth.Token(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if token == nil || token.AccessToken != "updated" || token.RefreshToken != "rotated" {
				t.Fatal("OAuth did not save the refreshed tokens")
			}
		})
	}
}
