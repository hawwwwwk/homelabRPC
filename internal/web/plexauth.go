package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/plexauth"
)

// plexAuthClient is the slice of plexauth the sign-in handlers need. It is an
// interface so tests can inject a fake instead of calling the real plex.tv.
type plexAuthClient interface {
	CreatePin(ctx context.Context) (*plexauth.Pin, error)
	PollPin(ctx context.Context, id int) (*plexauth.Pin, error)
	FetchUser(ctx context.Context, token string) (*plexauth.User, error)
	FetchResources(ctx context.Context, token string) ([]plexauth.Resource, error)
}

// plexSignIn holds the in-flight plex sign-in: the pending pin plus the
// account token, user and discovered servers resolved once the pin is
// authorized. Single-user state guarded by its own mutex.
type plexSignIn struct {
	mu      sync.Mutex
	pin     *plexauth.Pin
	token   string
	user    *plexauth.User
	servers []plexauth.Resource
}

// the sign-in status payload the ui polls. state is one of idle, pending,
// authorized or expired.
type plexSigninStatusView struct {
	State   string          `json:"state"`
	Code    string          `json:"code,omitempty"`
	Link    string          `json:"link,omitempty"`
	User    *plexSigninUser `json:"user,omitempty"`
	Servers []plexSigninSvc `json:"servers,omitempty"`
}

type plexSigninUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type plexSigninSvc struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URI      string `json:"uri"`
	Owned    bool   `json:"owned"`
	Selected bool   `json:"selected"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// handlePlexSigninStart creates a new pin and hands the code + link to the ui.
// any previous sign-in state is discarded so a re-start always begins fresh.
func (s *Server) handlePlexSigninStart(w http.ResponseWriter, r *http.Request) {
	if s.plexAuth == nil {
		http.Error(w, "plex sign in is not available", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	pin, err := s.plexAuth.CreatePin(ctx)
	if err != nil {
		s.log.Warn("plex create pin", "error", err)
		http.Error(w, "could not start plex sign in: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.sign.mu.Lock()
	s.sign.pin = pin
	s.sign.token = ""
	s.sign.user = nil
	s.sign.servers = nil
	s.sign.mu.Unlock()
	writeJSON(w, map[string]string{"code": pin.Code, "link": pin.Link})
}

// handlePlexSigninStatus polls the pending pin. once it is authorized the
// account and its servers are resolved and cached, so later polls return the
// ready state without hitting plex.tv again.
func (s *Server) handlePlexSigninStatus(w http.ResponseWriter, r *http.Request) {
	if s.plexAuth == nil {
		http.Error(w, "plex sign in is not available", http.StatusServiceUnavailable)
		return
	}
	s.sign.mu.Lock()
	defer s.sign.mu.Unlock()

	// already resolved: hand back the cached result
	if s.sign.token != "" {
		writePlexSigninAuthorized(w, s.sign, s.cfg.PlexURLList())
		return
	}
	if s.sign.pin == nil {
		writeJSON(w, plexSigninStatusView{State: "idle"})
		return
	}

	pin, err := s.plexAuth.PollPin(r.Context(), s.sign.pin.ID)
	if err != nil {
		s.log.Warn("plex poll pin", "error", err)
		http.Error(w, "could not check plex sign in", http.StatusBadGateway)
		return
	}
	s.sign.pin = pin
	if pin.Expired {
		writeJSON(w, plexSigninStatusView{State: "expired", Code: pin.Code})
		return
	}
	if pin.AuthToken == "" {
		writeJSON(w, plexSigninStatusView{State: "pending", Code: pin.Code, Link: pin.Link})
		return
	}

	// authorized: resolve the account and its servers. if a fetch fails the
	// token stays unset so the next poll retries against the same pin.
	user, err := s.plexAuth.FetchUser(r.Context(), pin.AuthToken)
	if err != nil {
		s.log.Warn("plex fetch user", "error", err)
		http.Error(w, "signed in, but could not load the plex account: "+err.Error(), http.StatusBadGateway)
		return
	}
	servers, err := s.plexAuth.FetchResources(r.Context(), pin.AuthToken)
	if err != nil {
		s.log.Warn("plex fetch resources", "error", err)
		http.Error(w, "signed in, but could not list plex servers: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.sign.token = pin.AuthToken
	s.sign.user = user
	s.sign.servers = servers
	writePlexSigninAuthorized(w, s.sign, s.cfg.PlexURLList())
}

// writePlexSigninAuthorized renders the resolved account + server list. owned
// servers come first, and every server whose uri matches one of the currently
// configured urls is flagged so the ui can pre-check it.
func writePlexSigninAuthorized(w http.ResponseWriter, sign *plexSignIn, currentURLs []string) {
	v := plexSigninStatusView{State: "authorized"}
	if sign.user != nil {
		name := sign.user.Username
		if name == "" {
			name = sign.user.Email
		}
		v.User = &plexSigninUser{Name: name, Email: sign.user.Email}
	}
	servers := make([]plexauth.Resource, len(sign.servers))
	copy(servers, sign.servers)
	sort.SliceStable(servers, func(i, j int) bool {
		if servers[i].Owned != servers[j].Owned {
			return servers[i].Owned
		}
		return servers[i].Name < servers[j].Name
	})
	current := make(map[string]bool, len(currentURLs))
	for _, u := range currentURLs {
		current[strings.TrimRight(u, "/")] = true
	}
	for _, svc := range servers {
		uri := svc.BestURI()
		v.Servers = append(v.Servers, plexSigninSvc{
			ID:       svc.ClientIdentifier,
			Name:     svc.Name,
			URI:      uri,
			Owned:    svc.Owned,
			Selected: uri != "" && current[strings.TrimRight(uri, "/")],
		})
	}
	writeJSON(w, v)
}

// handlePlexSigninSelect persists the chosen servers' urls and the account
// token to settings.json, then restarts so the poller picks them up. any
// number of servers can be picked, unreachable ones are dropped.
func (s *Server) handlePlexSigninSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Servers []string `json:"servers"`
		Server  string   `json:"server"` // legacy single-server pick
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "pick a server", http.StatusBadRequest)
		return
	}
	ids := req.Servers
	if len(ids) == 0 && req.Server != "" {
		ids = []string{req.Server}
	}
	if len(ids) == 0 {
		http.Error(w, "pick a server", http.StatusBadRequest)
		return
	}

	// copy the chosen resources and the account token out of the sign-in state
	s.sign.mu.Lock()
	var chosen []*plexauth.Resource
	var accountToken string
	if s.sign.token != "" {
		accountToken = s.sign.token
		for _, id := range ids {
			for i := range s.sign.servers {
				if s.sign.servers[i].ClientIdentifier == id {
					chosen = append(chosen, &s.sign.servers[i])
					break
				}
			}
		}
	}
	s.sign.mu.Unlock()

	if len(chosen) == 0 {
		http.Error(w, "sign in first, then pick a server", http.StatusBadRequest)
		return
	}

	// one token covers every server (the account token), so probe with exactly
	// that one: a server that only answers to its own token is not something
	// the poller could use either
	var urls []string
	for _, res := range chosen {
		uri := s.pickServerURI(r.Context(), *res, accountToken)
		if uri == "" {
			s.log.Warn("no reachable plex connection", "server", res.Name)
			continue
		}
		urls = append(urls, strings.TrimRight(uri, "/"))
	}
	if len(urls) == 0 {
		http.Error(w, "couldn't reach those servers from here, every address plex listed failed", http.StatusBadGateway)
		return
	}

	s.saveMu.Lock()
	merged := s.settings.Get()
	merged.General.PlexURLs = urls
	merged.General.PlexURL = urls[0]
	merged.General.PlexToken = accountToken
	err := s.settings.Set(merged)
	savedURLs := merged.General.PlexURLs
	s.saveMu.Unlock()
	if err != nil {
		s.log.Error("save plex settings", "error", err)
		http.Error(w, "could not save settings", http.StatusInternalServerError)
		return
	}

	writeJSON(w, map[string]string{"status": "saved"})
	if s.restart != nil {
		s.log.Info("plex servers selected, restarting", "urls", strings.Join(savedURLs, ", "))
		go s.restart()
	}
}

// plexProbeTimeout is how long one connection probe gets before it counts as
// unreachable.
const plexProbeTimeout = 3 * time.Second

// probePlexURI checks that a connection uri answers with the token, from this
// container's vantage point. it hits the same endpoint the poller uses, so a
// uri that passes here is one the rpc can actually poll.
func probePlexURI(ctx context.Context, uri, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(uri, "/")+"/status/sessions", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", token)
	resp, err := (&http.Client{Timeout: plexProbeTimeout}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	return nil
}

// pickServerURI probes the resource's connections in order and returns the
// first uri that answers, or "" when none do. plex's local flag can name a
// subnet that only exists on the server's own machine, so selection verifies
// reachability instead of trusting it. whichever address works, lan or relay,
// is the one worth saving.
func (s *Server) pickServerURI(ctx context.Context, r plexauth.Resource, token string) string {
	for _, uri := range r.ConnectionURIs() {
		if err := probePlexURI(ctx, uri, token); err != nil {
			s.log.Debug("plex connection probe failed", "uri", uri, "error", err)
			continue
		}
		s.log.Info("plex server reachable", "uri", uri)
		return uri
	}
	return ""
}

// handlePlexSignout clears the stored plex url and token, then restarts.
func (s *Server) handlePlexSignout(w http.ResponseWriter, r *http.Request) {
	s.saveMu.Lock()
	merged := s.settings.Get()
	merged.General.PlexToken = ""
	merged.General.PlexURL = ""
	merged.General.PlexURLs = nil
	err := s.settings.Set(merged)
	s.saveMu.Unlock()
	if err != nil {
		s.log.Error("save plex settings", "error", err)
		http.Error(w, "could not save settings", http.StatusInternalServerError)
		return
	}
	// drop any in-flight sign-in state too
	s.sign.mu.Lock()
	s.sign.pin = nil
	s.sign.token = ""
	s.sign.user = nil
	s.sign.servers = nil
	s.sign.mu.Unlock()

	writeJSON(w, map[string]string{"status": "saved"})
	if s.restart != nil {
		s.log.Info("plex signed out, restarting")
		go s.restart()
	}
}
