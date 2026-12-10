// Package artrelay publishes artwork bytes to a public temp file host so
// discord's media proxy can fetch them. Lan-only plex servers hand out image
// urls discord cannot reach and presence then shows a placeholder. uploading
// the bytes to a throwaway host and handing discord that url works around it.
// The relay is best-effort: every failure leaves the caller to fall back to
// its own url.
//
// Two backends are supported: pomf instances (default) and litterbox, catbox's
// temporary host. litterbox deletes files on its own after the retention
// window, which suits artwork that only needs to survive the presence cache.
package artrelay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"time"
)

// Backend names accepted by New.
const (
	BackendPomf      = "pomf"
	BackendLitterbox = "litterbox"
)

// DefaultBase is the upload endpoint of the pomf instance the relay uses.
// Files come back on a sibling host, the response url is used as-is.
const DefaultBase = "https://pomf.lain.la"

const (
	cacheTTL = 48 * time.Hour
	failTTL  = time.Minute

	// litterboxEndpoint is catbox's temporary host api. base overrides can
	// point at a mirror. litterboxRetention is the longest window it offers
	// and comfortably outlives the url cache.
	litterboxEndpoint  = "https://litterbox.catbox.moe/resources/internals/api.php"
	litterboxRetention = "72h"
	// userAgent rides along on every upload: litterbox sits behind cloudflare,
	// which turns away the default go http client user agent.
	userAgent = "homelabRPC art relay"
)

type relayEntry struct {
	url     string
	expires time.Time
}

// Relay uploads artwork to a public temp host and caches the resulting urls.
type Relay struct {
	backend string
	base    string
	client  *http.Client
	log     *slog.Logger

	mu     sync.Mutex
	cache  map[string]relayEntry
	failed map[string]time.Time
}

// New builds a relay for the given backend ("pomf" or "litterbox", anything
// else, empty included, falls back to pomf). base overrides the endpoint: the
// instance root for pomf (the /upload.php path is appended), the full api url
// for litterbox. Empty bases pick the shipped defaults.
func New(backend, base string, log *slog.Logger) *Relay {
	if backend != BackendLitterbox {
		backend = BackendPomf
		if base == "" {
			base = DefaultBase
		}
	} else if base == "" {
		base = litterboxEndpoint
	}
	return &Relay{
		backend: backend,
		base:    base,
		client:  &http.Client{Timeout: 15 * time.Second},
		log:     log,
		cache:   make(map[string]relayEntry),
		failed:  make(map[string]time.Time),
	}
}

// Cached returns a published url for key that is still fresh.
func (r *Relay) Cached(key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cache[key]
	if !ok || !time.Now().Before(e.expires) {
		return "", false
	}
	return e.url, true
}

// Failed reports whether publishing for key errored recently, so callers can
// back off instead of retrying on every poll.
func (r *Relay) Failed(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.failed[key]
	return ok && time.Now().Before(until)
}

// Publish uploads data to the backend and returns its public url, caching it
// for cacheTTL. The pomf instance dedupes by content hash, so repeated
// publishes of unchanged artwork hand back the same url. changed bytes get a
// fresh one that discord re-registers. litterbox has no dedupe, so unchanged
// art can come back under a new url, but the cache still spares repeat uploads.
func (r *Relay) Publish(ctx context.Context, key string, data []byte, ctype string) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("artrelay: empty payload for %q", key)
	}
	if ctype == "" {
		ctype = "image/jpeg"
	}
	name := fmt.Sprintf("cover-%s.%s", shortHash(string(data), 8), sniffExt(data, ctype))

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fileField := "files[]"
	if r.backend == BackendLitterbox {
		// litterbox wants two plain fields next to the file part
		for _, f := range []struct{ k, v string }{
			{"reqtype", "fileupload"},
			{"time", litterboxRetention},
		} {
			if err := mw.WriteField(f.k, f.v); err != nil {
				return "", err
			}
		}
		fileField = "fileToUpload"
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, fileField, name))
	h.Set("Content-Type", ctype)
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	endpoint := r.base
	if r.backend == BackendPomf {
		endpoint = r.base + "/upload.php"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		r.markFailed(key)
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		r.markFailed(key)
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		r.markFailed(key)
		return "", fmt.Errorf("artrelay upload: %s: %s", resp.Status, raw)
	}

	url, err := r.parseURL(raw)
	if err != nil {
		r.markFailed(key)
		return "", err
	}

	r.log.Debug("art relay published", "key", key, "url", url, "backend", r.backend)
	r.mu.Lock()
	if len(r.cache) >= 256 {
		r.cache = make(map[string]relayEntry, 256)
	}
	r.cache[key] = relayEntry{url: url, expires: time.Now().Add(cacheTTL)}
	delete(r.failed, key)
	r.mu.Unlock()
	return url, nil
}

// parseURL pulls the published url out of a backend's response. pomf answers
// with json. litterbox answers with the bare url as plain text, and reports
// errors as 200 with an error sentence, so the shape check is the real gate.
func (r *Relay) parseURL(raw []byte) (string, error) {
	if r.backend == BackendLitterbox {
		pub := strings.TrimSpace(string(raw))
		if pub == "" || len(pub) > 512 || !strings.HasPrefix(pub, "http") {
			return "", fmt.Errorf("artrelay upload: unexpected response: %q", raw)
		}
		return pub, nil
	}
	var out struct {
		Success bool `json:"success"`
		Files   []struct {
			URL string `json:"url"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("artrelay decode: %w", err)
	}
	if !out.Success || len(out.Files) == 0 || out.Files[0].URL == "" {
		return "", fmt.Errorf("artrelay upload: no file url in response: %s", raw)
	}
	return out.Files[0].URL, nil
}

func (r *Relay) markFailed(key string) {
	r.mu.Lock()
	r.failed[key] = time.Now().Add(failTTL)
	r.mu.Unlock()
}

// sniffExt picks the extension from the bytes themselves, declared content
// types have been wrong often enough that ctype is only the fallback.
func sniffExt(data []byte, ctype string) string {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "jpg"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "webp"
	case len(data) >= 3 && string(data[:3]) == "GIF":
		return "gif"
	}
	return extFor(ctype)
}

// extFor maps an image content type to a file extension.
func extFor(ctype string) string {
	ctype = strings.ToLower(strings.TrimSpace(strings.SplitN(ctype, ";", 2)[0]))
	switch ctype {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "img"
	}
}

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}
