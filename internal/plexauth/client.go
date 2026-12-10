// Package plexauth implements the plex.tv pin sign-in flow and server
// discovery, so the web ui can connect a plex account without the user
// hunting for an X-Plex-Token in devtools.
package plexauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// plexAPI is the base url of the plex.tv api. tests swap it out.
	plexAPI = "https://plex.tv"
	// product and platform identify this client to plex.tv on every call.
	product  = "homelab-rpc"
	platform = "Linux"
)

// Client talks to the plex.tv api. the clientID must be stable across runs so
// plex sees the same device. generate or load one and keep it.
type Client struct {
	baseURL  string
	clientID string
	http     *http.Client
}

// New builds a client against the real plex.tv api.
func New(clientID string) *Client {
	return &Client{baseURL: plexAPI, clientID: clientID, http: &http.Client{Timeout: 15 * time.Second}}
}

// NewWithBaseURL builds a client against a custom base url, for tests.
func NewWithBaseURL(baseURL, clientID string) *Client {
	return &Client{baseURL: baseURL, clientID: clientID, http: &http.Client{Timeout: 15 * time.Second}}
}

// setHeaders applies the identity headers plex.tv expects on every request.
func (c *Client) setHeaders(req *http.Request, token string) {
	req.Header.Set("X-Plex-Product", product)
	req.Header.Set("X-Plex-Client-Identifier", c.clientID)
	req.Header.Set("X-Plex-Platform", platform)
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
}

// Pin is a pending sign-in pin. after the user authorizes at the link, the
// authToken field fills in once the pin is polled.
type Pin struct {
	ID        int    `json:"id"`
	Code      string `json:"code"`
	AuthToken string `json:"authToken,omitempty"`
	Expired   bool   `json:"expired,omitempty"`
	// Link is the url the user opens to authorize, not part of the api payload.
	Link string `json:"-"`
}

// CreatePin starts a new strong pin and returns its code plus the link the
// user should open to authorize it.
func (c *Client) CreatePin(ctx context.Context) (*Pin, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v2/pins?strong=true", nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req, "")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, apiError("create pin", resp)
	}
	var p Pin
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&p); err != nil {
		return nil, fmt.Errorf("plex create pin: %w", err)
	}
	p.Link = c.linkURL(p.Code)
	return &p, nil
}

// PollPin checks a pin's status. the returned pin carries the authToken once
// the user has authorized, or Expired once the code has lapsed.
func (c *Client) PollPin(ctx context.Context, id int) (*Pin, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v2/pins/%d", c.baseURL, id), nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req, "")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return &Pin{ID: id, Expired: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, apiError("poll pin", resp)
	}
	var p Pin
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&p); err != nil {
		return nil, fmt.Errorf("plex poll pin: %w", err)
	}
	// the api payload carries no link, so rebuild it from the code. the ui
	// needs it on every poll, not just the one that created the pin.
	p.Link = c.linkURL(p.Code)
	return &p, nil
}

// linkURL builds the app.plex.tv auth url that pre-fills the pin code.
func (c *Client) linkURL(code string) string {
	q := url.Values{}
	q.Set("clientID", c.clientID)
	q.Set("code", code)
	return "https://app.plex.tv/auth#?" + q.Encode()
}

// User is the slice of the plex account profile the ui shows.
type User struct {
	ID       int    `json:"id"`
	UUID     string `json:"uuid"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Thumb    string `json:"thumb"`
}

// FetchUser returns the account profile for a token.
func (c *Client) FetchUser(ctx context.Context, token string) (*User, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v2/user", nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req, token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, apiError("fetch user", resp)
	}
	var u User
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&u); err != nil {
		return nil, fmt.Errorf("plex fetch user: %w", err)
	}
	return &u, nil
}

// Connection is one published address of a plex server. plex returns port as
// a number on some endpoints and a string on others, hence flexPort: a wrong
// type here fails the decode of the whole resources list.
type Connection struct {
	URI      string   `json:"uri"`
	Protocol string   `json:"protocol"`
	Address  string   `json:"address"`
	Port     flexPort `json:"port"`
	Local    bool     `json:"local"`
	Relay    bool     `json:"relay"`
}

// flexPort decodes a json port that arrives either as a number or as a quoted
// number. an empty or unparseable value decodes to 0.
type flexPort int

func (p *flexPort) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*p = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			*p = 0
			return nil
		}
		*p = flexPort(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*p = flexPort(n)
	return nil
}

// flexStrings decodes a json field that plex returns either as a string or a
// list of strings (provides is the main offender).
type flexStrings []string

func (f *flexStrings) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = nil
		return nil
	}
	if b[0] == '[' {
		var s []string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = s
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		*f = nil
		return nil
	}
	*f = strings.Split(s, ",")
	return nil
}

// Resource is a plex.tv resource (a media server, or other shared service).
type Resource struct {
	Name             string       `json:"name"`
	ClientIdentifier string       `json:"clientIdentifier"`
	Provides         flexStrings  `json:"provides"`
	Owned            bool         `json:"owned"`
	AccessToken      string       `json:"accessToken"`
	Connections      []Connection `json:"connections"`
}

// FetchResources returns the account's plex media servers, filtered to
// resources that provide "server". includeHttps and includeRelay make plex
// list every connection it knows about.
func (c *Client) FetchResources(ctx context.Context, token string) ([]Resource, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v2/resources?includeHttps=1&includeRelay=1", nil)
	if err != nil {
		return nil, err
	}
	c.setHeaders(req, token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, apiError("fetch resources", resp)
	}
	var resources []Resource
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&resources); err != nil {
		return nil, fmt.Errorf("plex fetch resources: %w", err)
	}
	servers := make([]Resource, 0, len(resources))
	for _, r := range resources {
		if r.ownsServer() {
			servers = append(servers, r)
		}
	}
	return servers, nil
}

// ownsServer reports whether the resource provides a plex media server.
func (r Resource) ownsServer() bool {
	for _, p := range r.Provides {
		if strings.EqualFold(strings.TrimSpace(p), "server") {
			return true
		}
	}
	return false
}

// BestURI returns the connection uri most likely reachable from this container:
// a direct local connection first, then any direct one, then a relay. returns
// "" when the resource lists no usable connections.
func (r Resource) BestURI() string {
	var localDirect, anyDirect, relay string
	for _, conn := range r.Connections {
		if conn.URI == "" {
			continue
		}
		if conn.Relay {
			if relay == "" {
				relay = conn.URI
			}
			continue
		}
		if anyDirect == "" {
			anyDirect = conn.URI
		}
		if conn.Local && localDirect == "" {
			localDirect = conn.URI
		}
	}
	switch {
	case localDirect != "":
		return localDirect
	case anyDirect != "":
		return anyDirect
	default:
		return relay
	}
}

// ConnectionURIs returns the resource's connection uris in probe order: local
// direct first, then other direct, then relays, each listed once. plex's local
// flag is not trustworthy across hosts (two docker networks happily share the
// same subnet, so a "local" address can name a bridge that only exists on the
// server's machine), so callers must verify a uri actually answers before
// trusting it.
func (r Resource) ConnectionURIs() []string {
	var local, direct, relay []string
	seen := make(map[string]bool)
	add := func(dst *[]string, uri string) {
		if uri == "" || seen[uri] {
			return
		}
		seen[uri] = true
		*dst = append(*dst, uri)
	}
	for _, conn := range r.Connections {
		switch {
		case conn.Relay:
			add(&relay, conn.URI)
		case conn.Local:
			add(&local, conn.URI)
		default:
			add(&direct, conn.URI)
		}
	}
	return append(append(local, direct...), relay...)
}

// Token returns the token to use against this server: its own accessToken when
// plex handed one out (owned servers), otherwise the account token.
func (r Resource) Token(accountToken string) string {
	if r.AccessToken != "" {
		return r.AccessToken
	}
	return accountToken
}

// apiError builds a readable error from a non-ok plex response.
func apiError(what string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("plex %s: %s: %s", what, resp.Status, strings.TrimSpace(string(body)))
}
