package tokens

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type User struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
	Avatar     string `json:"avatar,omitempty"`
}

type StoredToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	Scope        string    `json:"scope"`
	ExpiresAt    time.Time `json:"expires_at"`
	User         User      `json:"user"`
}

type Store struct {
	path string
	mu   sync.Mutex
	t    *StoredToken
}

func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "tokens.json")}
	if data, err := os.ReadFile(s.path); err == nil {
		var t StoredToken
		if json.Unmarshal(data, &t) == nil && t.AccessToken != "" {
			s.t = &t
		}
	}
	return s, nil
}

func (s *Store) Get() (*StoredToken, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.t == nil {
		return nil, false
	}
	cp := *s.t
	return &cp, true
}

func (s *Store) Set(t *StoredToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t = t
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t = nil
	os.Remove(s.path)
}
