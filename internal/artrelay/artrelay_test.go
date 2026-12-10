package artrelay

import (
	"context"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const fakePomfURL = "https://pomf.test/f/pzbj9gal.png"

// pomfServer answers like the real instance: a multipart upload in, a json
// result out. It checks the request shape and returns fakePomfURL.
func pomfServer(t *testing.T, wantBody string) (*httptest.Server, *int) {
	t.Helper()
	var uploads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads++
		if r.Method != http.MethodPost || r.URL.Path != "/upload.php" {
			http.NotFound(w, r)
			return
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || params["boundary"] == "" {
			t.Errorf("content type = %q; want multipart with boundary", r.Header.Get("Content-Type"))
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		part, err := mr.NextPart()
		if err != nil {
			t.Errorf("multipart parse: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if part.FormName() != "files[]" {
			t.Errorf("form name = %q; want files[]", part.FormName())
		}
		if !strings.HasPrefix(part.FileName(), "cover-") {
			t.Errorf("file name = %q; want a cover- name", part.FileName())
		}
		body, _ := io.ReadAll(part)
		if wantBody != "" && string(body) != wantBody {
			t.Errorf("body = %q; want %q", body, wantBody)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"files":[{"url":"` + fakePomfURL + `"}]}`))
	}))
	return srv, &uploads
}

func TestRelayPublishAndCache(t *testing.T) {
	srv, uploads := pomfServer(t, "fake-image-bytes")
	defer srv.Close()

	r := New("", srv.URL, slog.Default())
	const key = "/library/items/12/poster.jpg"
	url, err := r.Publish(context.Background(), key, []byte("fake-image-bytes"), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if url != fakePomfURL {
		t.Errorf("url = %q; want %q", url, fakePomfURL)
	}
	if *uploads != 1 {
		t.Errorf("uploads = %d; want 1", *uploads)
	}

	cached, ok := r.Cached(key)
	if !ok || cached != fakePomfURL {
		t.Errorf("Cached = %q (ok %t); want %q", cached, ok, fakePomfURL)
	}
	if _, ok := r.Cached("/other"); ok {
		t.Error("Cached hit for an unknown key")
	}

	// a publish after the cache expires hits the instance again; the real one
	// dedupes by content hash and hands back the same url for unchanged art
	if u2, err := r.Publish(context.Background(), key, []byte("fake-image-bytes"), "image/jpeg"); err != nil || u2 != fakePomfURL {
		t.Errorf("re-publish = %q (err %v); want %q", u2, err, fakePomfURL)
	}
	if *uploads != 2 {
		t.Errorf("uploads = %d; want 2", *uploads)
	}
}

func TestRelayFailureBackoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	r := New("", srv.URL, slog.Default())
	if _, err := r.Publish(context.Background(), "k", []byte("x"), "image/png"); err == nil {
		t.Fatal("expected an error from a failing host")
	}
	if !r.Failed("k") {
		t.Error("Failed = false after an error; want true")
	}
	if _, ok := r.Cached("k"); ok {
		t.Error("Cached hit after a failed publish")
	}
	// empty payloads never leave the process
	if _, err := r.Publish(context.Background(), "k", nil, "image/png"); err == nil {
		t.Error("expected an error for an empty payload")
	}
}

func TestRelayBadResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"success":false}`))
	}))
	defer srv.Close()

	r := New("", srv.URL, slog.Default())
	if _, err := r.Publish(context.Background(), "k", []byte("x"), "image/png"); err == nil {
		t.Error("expected an error for an unsuccessful response")
	}
	if !r.Failed("k") {
		t.Error("Failed = false after a bad response; want true")
	}
}

const fakeLitterboxURL = "https://files.catbox.moe/pzbj9gal.png"

// litterboxServer answers like the real api: the multipart upload in, a bare
// url as plain text out. It checks the request shape and only answers on the
// base path, so a backend that appended /upload.php would 404 here.
func litterboxServer(t *testing.T, wantBody string) (*httptest.Server, *int) {
	t.Helper()
	var uploads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads++
		if r.Method != http.MethodPost || r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || params["boundary"] == "" {
			t.Errorf("content type = %q; want multipart with boundary", r.Header.Get("Content-Type"))
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		var fileName, body string
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			data, _ := io.ReadAll(p)
			if p.FileName() == "" {
				fields[p.FormName()] = string(data)
			} else {
				fileName = p.FileName()
				body = string(data)
			}
		}
		if fields["reqtype"] != "fileupload" {
			t.Errorf("reqtype = %q; want fileupload", fields["reqtype"])
		}
		if fields["time"] != "72h" {
			t.Errorf("time = %q; want 72h", fields["time"])
		}
		if fileName == "" {
			t.Error("no file part in the upload")
		} else if !strings.HasPrefix(fileName, "cover-") {
			t.Errorf("file name = %q; want a cover- name", fileName)
		}
		if wantBody != "" && body != wantBody {
			t.Errorf("body = %q; want %q", body, wantBody)
		}
		w.Write([]byte(fakeLitterboxURL))
	}))
	return srv, &uploads
}

func TestRelayLitterboxPublishAndCache(t *testing.T) {
	srv, uploads := litterboxServer(t, "fake-image-bytes")
	defer srv.Close()

	r := New(BackendLitterbox, srv.URL, slog.Default())
	const key = "/library/items/12/poster.jpg"
	url, err := r.Publish(context.Background(), key, []byte("fake-image-bytes"), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if url != fakeLitterboxURL {
		t.Errorf("url = %q; want %q", url, fakeLitterboxURL)
	}
	if *uploads != 1 {
		t.Errorf("uploads = %d; want 1", *uploads)
	}
	cached, ok := r.Cached(key)
	if !ok || cached != fakeLitterboxURL {
		t.Errorf("Cached = %q (ok %t); want %q", cached, ok, fakeLitterboxURL)
	}
}

func TestRelayLitterboxErrorResponse(t *testing.T) {
	// litterbox reports failures as 200 with an error sentence, so the
	// shape check on the response is what keeps garbage out of the cache
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("Error: invalid file type"))
	}))
	defer srv.Close()

	r := New(BackendLitterbox, srv.URL, slog.Default())
	if _, err := r.Publish(context.Background(), "k", []byte("x"), "image/png"); err == nil {
		t.Error("expected an error for a non-url response")
	}
	if !r.Failed("k") {
		t.Error("Failed = false after a bad response; want true")
	}
	if _, ok := r.Cached("k"); ok {
		t.Error("Cached hit after a failed publish")
	}
}

func TestRelayCacheExpiry(t *testing.T) {
	r := New("", "", slog.Default())
	r.mu.Lock()
	r.cache["k"] = relayEntry{url: "http://example.invalid/k", expires: time.Now().Add(-time.Hour)}
	r.mu.Unlock()
	if _, ok := r.Cached("k"); ok {
		t.Error("an expired entry was reported fresh")
	}
}

func TestSniffExt(t *testing.T) {
	cases := []struct {
		data  []byte
		ctype string
		want  string
	}{
		{[]byte("\x89PNG\r\n\x1a\nrest"), "image/jpeg", "png"}, // sniff beats the declared type
		{[]byte{0xff, 0xd8, 0xff, 0xe0}, "", "jpg"},
		{[]byte("RIFF\x00\x00\x00\x00WEBPxx"), "", "webp"},
		{[]byte("GIF89a...."), "", "gif"},
		{[]byte("nonsense"), "image/png", "png"}, // falls back to the declared type
		{[]byte("nonsense"), "", "img"},
	}
	for _, c := range cases {
		if got := sniffExt(c.data, c.ctype); got != c.want {
			t.Errorf("sniffExt(%q..., %q) = %q; want %q", c.data[:min(4, len(c.data))], c.ctype, got, c.want)
		}
	}
}

func TestExtFor(t *testing.T) {
	cases := map[string]string{
		"image/png":                 "png",
		"image/jpeg":                "jpg",
		"IMAGE/JPEG; charset=utf-8": "jpg",
		"image/webp":                "webp",
		"image/gif":                 "gif",
		"application/octet-stream":  "img",
		"":                          "img",
	}
	for ctype, want := range cases {
		if got := extFor(ctype); got != want {
			t.Errorf("extFor(%q) = %q; want %q", ctype, got, want)
		}
	}
}
