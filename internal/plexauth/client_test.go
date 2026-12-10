package plexauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestCreatePinReturnsCodeAndLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/pins" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Query().Get("strong") != "true" {
			t.Errorf("strong query = %q, want true", r.URL.Query().Get("strong"))
		}
		if got := r.Header.Get("X-Plex-Client-Identifier"); got == "" {
			t.Error("missing X-Plex-Client-Identifier header")
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":42,"code":"ABCD-1234","expiresAt":"2030-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	c := NewWithBaseURL(srv.URL, "test-client-id")
	pin, err := c.CreatePin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pin.ID != 42 || pin.Code != "ABCD-1234" {
		t.Errorf("pin = %+v, want id 42 code ABCD-1234", pin)
	}
	if pin.Link == "" {
		t.Error("link missing")
	}
	// the link must carry the client id and code so plex pre-fills them
	if !strings.Contains(pin.Link, "clientID=test-client-id") || !strings.Contains(pin.Link, "code=ABCD-1234") {
		t.Errorf("link = %q, want it to carry clientID and code", pin.Link)
	}
}

func TestPollPinAuthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/pins/42" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"id":42,"code":"ABCD-1234","authToken":"tok123","expired":false}`))
	}))
	defer srv.Close()

	c := NewWithBaseURL(srv.URL, "test-client-id")
	pin, err := c.PollPin(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if pin.AuthToken != "tok123" {
		t.Errorf("authToken = %q, want tok123", pin.AuthToken)
	}
	if pin.Expired {
		t.Error("expired = true, want false")
	}
	// the ui keeps showing the auth link across polls, so the poll response
	// must rebuild it even though the api payload has none
	if !strings.Contains(pin.Link, "clientID=test-client-id") || !strings.Contains(pin.Link, "code=ABCD-1234") {
		t.Errorf("link = %q, want it to carry clientID and code", pin.Link)
	}
}

func TestPollPinGoneIsExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()

	c := NewWithBaseURL(srv.URL, "test-client-id")
	pin, err := c.PollPin(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if !pin.Expired {
		t.Error("expired = false, want true for a gone pin")
	}
}

func TestFetchUser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/user" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("X-Plex-Token"); got != "tok123" {
			t.Errorf("token header = %q, want tok123", got)
		}
		_, _ = w.Write([]byte(`{"id":1,"uuid":"abc","username":"ethan","email":"e@example.com"}`))
	}))
	defer srv.Close()

	c := NewWithBaseURL(srv.URL, "test-client-id")
	u, err := c.FetchUser(context.Background(), "tok123")
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "ethan" || u.Email != "e@example.com" {
		t.Errorf("user = %+v, want ethan / e@example.com", u)
	}
}

func TestFetchResourcesFiltersServers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/resources" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("includeHttps") != "1" || r.URL.Query().Get("includeRelay") != "1" {
			t.Errorf("query = %s, want includeHttps and includeRelay", r.URL.RawQuery)
		}
		// one server (string provides), one shared provider (list provides),
		// one non-server resource that must be filtered out. the numeric port
		// mirrors what plex.tv actually sends. a wrong port type used to fail
		// the decode of the entire list.
		_, _ = w.Write([]byte(`[
			{"name":"Home","clientIdentifier":"home-1","provides":"server","owned":true,"accessToken":"srv-tok",
			 "connections":[{"uri":"http://10.0.0.5:32400","port":32400,"local":true,"relay":false},
			               {"uri":"https://relay.plex.direct:32400","port":"32400","local":false,"relay":true}]},
			{"name":"Music","clientIdentifier":"music-1","provides":["server"],"owned":false},
			{"name":"Movies","clientIdentifier":"movies-1","provides":"movies","owned":true}
		]`))
	}))
	defer srv.Close()

	c := NewWithBaseURL(srv.URL, "test-client-id")
	servers, err := c.FetchResources(context.Background(), "acct-tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 {
		t.Fatalf("servers = %d, want 2 (only server providers)", len(servers))
	}
	if servers[0].Name != "Home" || !servers[0].Owned {
		t.Errorf("first = %+v, want owned Home", servers[0])
	}
	if servers[0].BestURI() != "http://10.0.0.5:32400" {
		t.Errorf("best uri = %q, want the local direct connection", servers[0].BestURI())
	}
	if got := servers[0].Token("acct-tok"); got != "srv-tok" {
		t.Errorf("server token = %q, want its own accessToken", got)
	}
	// a resource with no accessToken falls back to the account token
	if got := servers[1].Token("acct-tok"); got != "acct-tok" {
		t.Errorf("fallback token = %q, want acct-tok", got)
	}
}

func TestFlexStringsDecodesBothShapes(t *testing.T) {
	type wrap struct {
		Provides flexStrings `json:"provides"`
	}
	var w wrap
	if err := json.Unmarshal([]byte(`{"provides":"server,music"}`), &w); err != nil {
		t.Fatal(err)
	}
	if want := []string{"server", "music"}; !reflect.DeepEqual([]string(w.Provides), want) {
		t.Errorf("string form = %v, want %v", []string(w.Provides), want)
	}
	if err := json.Unmarshal([]byte(`{"provides":["server"]}`), &w); err != nil {
		t.Fatal(err)
	}
	if want := []string{"server"}; !reflect.DeepEqual([]string(w.Provides), want) {
		t.Errorf("list form = %v, want %v", []string(w.Provides), want)
	}
}

func TestFlexPortDecodesBothShapes(t *testing.T) {
	type wrap struct {
		Port flexPort `json:"port"`
	}
	var w wrap
	if err := json.Unmarshal([]byte(`{"port":32400}`), &w); err != nil {
		t.Fatal(err)
	}
	if w.Port != 32400 {
		t.Errorf("number form = %d, want 32400", w.Port)
	}
	if err := json.Unmarshal([]byte(`{"port":"32400"}`), &w); err != nil {
		t.Fatal(err)
	}
	if w.Port != 32400 {
		t.Errorf("string form = %d, want 32400", w.Port)
	}
	if err := json.Unmarshal([]byte(`{"port":null}`), &w); err != nil {
		t.Fatal(err)
	}
	if w.Port != 0 {
		t.Errorf("null = %d, want 0", w.Port)
	}
}

func TestBestURIPrefersLocalThenDirectThenRelay(t *testing.T) {
	relayOnly := Resource{Connections: []Connection{{URI: "https://r:32400", Relay: true}}}
	if got := relayOnly.BestURI(); got != "https://r:32400" {
		t.Errorf("relay only = %q, want the relay", got)
	}
	mixed := Resource{Connections: []Connection{
		{URI: "https://relay:32400", Relay: true},
		{URI: "http://public:32400"},
		{URI: "http://local:32400", Local: true},
	}}
	if got := mixed.BestURI(); got != "http://local:32400" {
		t.Errorf("mixed = %q, want the local direct connection", got)
	}
	empty := Resource{}
	if got := empty.BestURI(); got != "" {
		t.Errorf("empty = %q, want empty", got)
	}
}

func TestConnectionURIsOrdersAndDedupes(t *testing.T) {
	r := Resource{Connections: []Connection{
		// relay first in the wire order, but relays go last in probe order
		{URI: "https://relay:32400", Relay: true},
		{URI: "http://direct:32400"},
		// duplicate uri and an empty one, both must collapse out
		{URI: "http://direct:32400"},
		{URI: ""},
		{URI: "http://local:32400", Local: true},
	}}
	want := []string{"http://local:32400", "http://direct:32400", "https://relay:32400"}
	got := r.ConnectionURIs()
	if len(got) != len(want) {
		t.Fatalf("uris = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("uris[%d] = %q, want %q (full: %q)", i, got[i], want[i], got)
		}
	}
}

func TestLoadOrCreateClientIDStable(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateClientID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 {
		t.Errorf("client id = %q, want 32 hex chars", first)
	}
	second, err := LoadOrCreateClientID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Errorf("client id changed between loads: %q then %q", first, second)
	}
}
