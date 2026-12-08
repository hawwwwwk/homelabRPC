package web

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/hawwwwwk/homelabRPC/internal/config"
	"github.com/hawwwwwk/homelabRPC/internal/discord"
	"github.com/hawwwwwk/homelabRPC/internal/sources"
)

//go:embed index.html assets/7.css
var pages embed.FS

type Server struct {
	cfg   *config.Config
	oauth *discord.OAuth
	gw    *discord.Gateway
	jelly *sources.Source
	log   *slog.Logger
	tmpl  *template.Template
}

func New(cfg *config.Config, oauth *discord.OAuth, gw *discord.Gateway, jelly *sources.Source, log *slog.Logger) *Server {
	tmpl, err := template.ParseFS(pages, "index.html")
	if err != nil {
		panic(err)
	}
	return &Server{cfg: cfg, oauth: oauth, gw: gw, jelly: jelly, log: log, tmpl: tmpl}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /assets/7.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, pages, "assets/7.css")
	})
	mux.HandleFunc("GET /auth/discord", s.handleLogin)
	mux.HandleFunc("GET /auth/discord/callback", s.handleCallback)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	return mux
}

type viewData struct {
	Linked        bool
	UserName      string
	GatewayUp     bool
	LastError     string
	JellyfinOK    bool
	JellyfinURL   string
	ActivityName  string
	ActivityLine  string
	ActivityImage string
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	d := viewData{
		JellyfinOK:   s.jelly.Healthy(),
		JellyfinURL:  s.cfg.JellyfinURL,
		ActivityName: s.cfg.ActivityName,
	}
	if t, err := s.oauth.Token(r.Context()); err == nil && t != nil {
		d.Linked = true
		d.UserName = t.User.GlobalName
		if d.UserName == "" {
			d.UserName = t.User.Username
		}
	}
	d.GatewayUp = s.gw.Connected()
	d.LastError = s.gw.LastError()
	if a := s.gw.CurrentActivity(); a != nil {
		kind := "Watching"
		if a.ActivityType == discord.ActivityTypeListening {
			kind = "Listening"
		}
		d.ActivityLine = kind + " · " + a.Details
		if a.State != "" {
			d.ActivityLine += " (" + a.State + ")"
		}
		if a.Assets != nil {
			d.ActivityImage = a.Assets.LargeImage
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.Execute(w, d); err != nil {
		s.log.Error("template render", "error", err)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		return
	}
	state := hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Path:     "/",
		Expires:  time.Now().Add(10 * time.Minute),
	})
	http.Redirect(w, r, s.oauth.AuthorizeURL(state), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("oauth_state")
	if err != nil || cookie.Value == "" || cookie.Value != state {
		have := "<none>"
		if err == nil {
			have = cookie.Value
		}
		s.log.Warn("oauth state mismatch", "got", state, "cookie", have)
		http.Error(w, "bad or missing state, try linking again", http.StatusBadRequest)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		desc := r.URL.Query().Get("error_description")
		http.Error(w, "discord returned an error: "+e+" "+desc, http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing code", http.StatusBadRequest)
		return
	}
	if err := s.oauth.HandleCallback(r.Context(), code); err != nil {
		s.log.Error("oauth callback failed", "error", err)
		http.Error(w, "discord login failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "oauth_state", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.oauth.Logout()
	s.gw.SetActivity(nil)
	http.Redirect(w, r, "/", http.StatusFound)
}
