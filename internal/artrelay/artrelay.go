// Package artrelay publishes artwork bytes to a public pomf instance so
// discord's media proxy can fetch them. Lan-only plex servers hand out image
// urls discord cannot reach and presence then shows a placeholder; uploading
// the bytes to a throwaway host and handing discord that url works around it.
// The relay is best-effort: every failure leaves the caller to fall back to
// its own url.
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

// DefaultBase is the upload endpoint of the pomf instance the relay uses.
// Files come back on a sibling host; the response url is used as-is.
const DefaultBase = "https://pomf.lain.la"

const (
	cacheTTL = 48 * time.Hour
	failTTL  = time.Minute
)

type relayEntry struct {
	url     string
	expires time.Time
}

// Relay uploads artwork to a public temp host and caches the resulting urls.
type Relay struct {
	base   string
	client *http.Client
	log    *slog.Logger

	mu     sync.Mutex
	cache  map[string]relayEntry
	failed map[string]time.Time
}

// New builds a relay against base, or DefaultBase when base is empty.
func New(base string, log *slog.Logger) *Relay {
	if base == "" {
		base = DefaultBase
	}
	return &Relay{
		base:   base,
		client: &http.Client{Timeout: 15 * time.Second},
		log:    log,
		cache:  make(map[string]relayEntry),
		failed: make(map[string]time.Time),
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

// Publish uploads data via the pomf multipart api and returns its public url,
// caching it for cacheTTL. The instance dedupes by content hash, so repeated
// publishes of unchanged artwork hand back the same url; changed bytes get a
// fresh one that discord re-registers.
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
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="files[]"; filename=%q`, name))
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

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.base+"/upload.php", &body)
	if err != nil {
		r.markFailed(key)
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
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

	var out struct {
		Success bool `json:"success"`
		Files   []struct {
			URL string `json:"url"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		r.markFailed(key)
		return "", fmt.Errorf("artrelay decode: %w", err)
	}
	if !out.Success || len(out.Files) == 0 || out.Files[0].URL == "" {
		r.markFailed(key)
		return "", fmt.Errorf("artrelay upload: no file url in response: %s", raw)
	}
	url := out.Files[0].URL

	r.log.Debug("art relay published", "key", key, "url", url)
	r.mu.Lock()
	if len(r.cache) >= 256 {
		r.cache = make(map[string]relayEntry, 256)
	}
	r.cache[key] = relayEntry{url: url, expires: time.Now().Add(cacheTTL)}
	delete(r.failed, key)
	r.mu.Unlock()
	return url, nil
}

func (r *Relay) markFailed(key string) {
	r.mu.Lock()
	r.failed[key] = time.Now().Add(failTTL)
	r.mu.Unlock()
}

// sniffExt picks the extension from the bytes themselves; declared content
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
