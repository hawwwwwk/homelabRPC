package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/tokens"
)

const (
	authorizeURL = "https://discord.com/oauth2/authorize"
	tokenURL     = "https://discord.com/api/oauth2/token"
	apiBase      = "https://discord.com/api/v10"
)

type OAuth struct {
	cfg    *config.Config
	store  *tokens.Store
	client *http.Client
	log    *slog.Logger

	mu          sync.Mutex
	lastRefresh time.Time
}

func NewOAuth(cfg *config.Config, store *tokens.Store, log *slog.Logger) *OAuth {
	return &OAuth{
		cfg:    cfg,
		store:  store,
		client: &http.Client{Timeout: 15 * time.Second},
		log:    log,
	}
}

func (o *OAuth) AuthorizeURL(state string) string {
	q := url.Values{}
	q.Set("client_id", o.cfg.DiscordClientID)
	q.Set("redirect_uri", o.cfg.DiscordRedirectURI)
	q.Set("response_type", "code")
	q.Set("scope", o.cfg.DiscordScopes)
	q.Set("state", state)
	q.Set("prompt", "consent")
	return authorizeURL + "?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

type discordUser struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
}

// HandleCallback exchanges an authorization code and persists the tokens.
func (o *OAuth) HandleCallback(ctx context.Context, code string) error {
	form := url.Values{}
	form.Set("client_id", o.cfg.DiscordClientID)
	form.Set("client_secret", o.cfg.DiscordClientSecret)
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", o.cfg.DiscordRedirectURI)

	tr, err := o.postForm(ctx, form)
	if err != nil {
		return err
	}
	return o.saveToken(ctx, tr)
}

// Token returns a valid access token, refreshing if close to expiry.
func (o *OAuth) Token(ctx context.Context) (*tokens.StoredToken, error) {
	t, ok := o.store.Get()
	if !ok {
		return nil, nil
	}
	// refresh if expiring within 5 minutes, but at most once per minute
	if time.Until(t.ExpiresAt) > 5*time.Minute {
		return t, nil
	}
	o.mu.Lock()
	if time.Since(o.lastRefresh) < time.Minute {
		o.mu.Unlock()
		return t, nil
	}
	o.lastRefresh = time.Now()
	o.mu.Unlock()

	if t.RefreshToken == "" {
		return t, nil
	}
	form := url.Values{}
	form.Set("client_id", o.cfg.DiscordClientID)
	form.Set("client_secret", o.cfg.DiscordClientSecret)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", t.RefreshToken)

	tr, err := o.postForm(ctx, form)
	if err != nil {
		o.log.Warn("token refresh failed, using existing token", "error", err)
		return t, nil
	}
	if err := o.saveToken(ctx, tr); err != nil {
		return nil, err
	}
	updated, _ := o.store.Get()
	return updated, nil
}

func (o *OAuth) saveToken(ctx context.Context, tr *tokenResponse) error {
	user, err := o.fetchUser(ctx, tr.AccessToken)
	if err != nil {
		return err
	}
	t := &tokens.StoredToken{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		TokenType:    tr.TokenType,
		Scope:        tr.Scope,
		ExpiresAt:    time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
		User: tokens.User{
			ID:         user.ID,
			Username:   user.Username,
			GlobalName: user.GlobalName,
		},
	}
	if err := o.store.Set(t); err != nil {
		return err
	}
	o.log.Info("discord account linked", "user", t.User.GlobalName+" (@"+t.User.Username+")")
	return nil
}

func (o *OAuth) fetchUser(ctx context.Context, accessToken string) (*discordUser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/users/@me", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("fetch user: %s: %s", resp.Status, body)
	}
	var u discordUser
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return nil, err
	}
	return &u, nil
}

// ResolveExternalAsset registers a public image URL with Discord's media proxy.
// An empty result with no error means there is no linked account yet.
func (o *OAuth) ResolveExternalAsset(ctx context.Context, imageURL string) (string, error) {
	tok, err := o.Token(ctx)
	if err != nil || tok == nil {
		return "", err
	}

	body, err := json.Marshal(map[string][]string{"urls": {imageURL}})
	if err != nil {
		return "", err
	}
	endpoint := apiBase + "/applications/" + o.cfg.DiscordClientID + "/external-assets"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("discord external assets: %s", resp.Status)
	}

	var assets []struct {
		Path string `json:"external_asset_path"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&assets); err != nil {
		return "", fmt.Errorf("decode discord external asset: %w", err)
	}
	if len(assets) == 0 || !strings.HasPrefix(assets[0].Path, "external/") {
		return "", fmt.Errorf("discord external assets: missing proxy path")
	}
	return "mp:" + assets[0].Path, nil
}

func (o *OAuth) postForm(ctx context.Context, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, err
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, fmt.Errorf("token endpoint: %s: %s", resp.Status, body)
	}
	if tr.Error != "" {
		return nil, fmt.Errorf("token endpoint: %s: %s", tr.Error, tr.Description)
	}
	if tr.AccessToken == "" {
		return nil, fmt.Errorf("token endpoint: no access token in response")
	}
	return &tr, nil
}

func (o *OAuth) Logout() {
	o.store.Clear()
	o.log.Info("discord account unlinked")
}
