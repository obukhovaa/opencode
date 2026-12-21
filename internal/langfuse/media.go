package langfuse

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/logging"
)

const mediaCacheCapacity = 1024

// MediaAttachment borrows bytes for the duration of EnsureMedia. The cache and
// single-flight result retain only a content key and a media ID, never bytes.
type MediaAttachment struct {
	MIMEType string
	Data     []byte
}
type mediaKey struct {
	mime   string
	digest [sha256.Size]byte
}
type mediaEntry struct {
	key mediaKey
	id  string
}
type mediaCall struct {
	done chan struct{}
	id   string
	err  error
}
type mediaClient struct {
	baseURL, publicKey, secretKey string
	http                          *http.Client
	mu                            sync.Mutex
	lru                           *list.List
	cache                         map[mediaKey]*list.Element
	calls                         map[mediaKey]*mediaCall
	capacity                      int
}

func newMediaClient(baseURL, publicKey, secretKey string) *mediaClient {
	return &mediaClient{baseURL: baseURL, publicKey: publicKey, secretKey: secretKey,
		http: &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
		lru:  list.New(), cache: make(map[mediaKey]*list.Element), calls: make(map[mediaKey]*mediaCall), capacity: mediaCacheCapacity}
}

// ShouldUploadMedia checks the current agent even for a cache hit. Sharing the
// cache must never extend another agent's permission to export bytes or tokens.
func ShouldUploadMedia(agentID string) bool {
	c := Get()
	cfg := config.Get()
	if !c.Enabled() || c.media == nil || cfg == nil || cfg.Telemetry == nil {
		return false
	}
	m := cfg.Telemetry.Media
	return m != nil && captureAllowed(&config.CaptureTelemetryConfig{Enabled: m.Enabled, LogInput: m.Agents}, agentID, captureInput) && ShouldLogGenerationInput(agentID)
}

func (c *mediaClient) cachedLocked(key mediaKey) string {
	if e := c.cache[key]; e != nil {
		c.lru.MoveToFront(e)
		return e.Value.(mediaEntry).id
	}
	return ""
}

// MediaReference returns a telemetry-only rendering. It never makes a request;
// every lookup rechecks opt-in and otherwise keeps the pre-media placeholder.
func MediaReference(agentID, name, mime string, data []byte) string {
	fallback := fmt.Sprintf("[binary attachment: %s, %d bytes]", mime, len(data))
	if !ShouldUploadMedia(agentID) {
		return fallback
	}
	c := Get().media
	key := mediaKey{mime, sha256.Sum256(data)}
	c.mu.Lock()
	id := c.cachedLocked(key)
	c.mu.Unlock()
	if id == "" {
		return fallback
	}
	if name == "" {
		name = "attachment"
	}
	return fmt.Sprintf("%s: @@@langfuseMedia:type=%s|id=%s|source=bytes@@@", name, mime, id)
}

// EnsureMedia registers all history attachments concurrently, under one total
// timeout. Failures remain placeholders and are retried by a later turn.
func EnsureMedia(ctx context.Context, agentID string, attachments []MediaAttachment) {
	if !ShouldUploadMedia(agentID) || len(attachments) == 0 {
		return
	}
	root := rootFromContext(ctx)
	if root.span == nil || !root.span.SpanContext().IsValid() {
		return
	}
	traceID := root.span.SpanContext().TraceID().String()
	cfg := config.Get().Telemetry.Media
	ctx, cancel := context.WithTimeout(ctx, cfg.UploadTimeout())
	defer cancel()
	c := Get().media
	var wg sync.WaitGroup
	seen := make(map[mediaKey]struct{}, len(attachments))
	for _, a := range attachments {
		if ctx.Err() != nil {
			break
		}
		key := mediaKey{a.MIMEType, sha256.Sum256(a.Data)}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		wg.Add(1)
		go func(a MediaAttachment, key mediaKey) {
			defer wg.Done()
			if _, err := c.ensure(ctx, traceID, key, a.Data); err != nil {
				var failure *mediaError
				if !errors.As(err, &failure) {
					failure = &mediaError{reason: "timeout"}
				}
				logging.Warn("langfuse: media unavailable", "status", failure.status, "reason", failure.reason, "media_type", diagnosticMediaType(a.MIMEType), "size", len(a.Data))
			}
		}(a, key)
	}
	// HTTP requests and single-flight waits both use ctx, so no upload holds the
	// model past the common deadline. Wait for owners to drop their byte slices.
	wg.Wait()
}

func (c *mediaClient) ensure(ctx context.Context, traceID string, key mediaKey, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", &mediaError{reason: "timeout"}
	}
	c.mu.Lock()
	if id := c.cachedLocked(key); id != "" {
		c.mu.Unlock()
		return id, nil
	}
	if call := c.calls[key]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.id, call.err
		case <-ctx.Done():
			return "", &mediaError{reason: "timeout"}
		}
	}
	call := &mediaCall{done: make(chan struct{})}
	c.calls[key] = call
	c.mu.Unlock()
	id, err := c.upload(ctx, traceID, key, data)
	c.mu.Lock()
	if err == nil && ctx.Err() != nil {
		id, err = "", &mediaError{reason: "timeout"}
	}
	if err == nil {
		c.cache[key] = c.lru.PushFront(mediaEntry{key, id})
		if c.lru.Len() > c.capacity {
			old := c.lru.Back()
			delete(c.cache, old.Value.(mediaEntry).key)
			c.lru.Remove(old)
		}
	}
	call.id, call.err = id, err
	delete(c.calls, key)
	close(call.done)
	c.mu.Unlock()
	return id, err
}

// A media error contains only diagnostics safe for operational logs. Never
// retain an upstream body, transport error, presigned URL or attachment hash.
type mediaError struct {
	reason string
	status int
}

func (e *mediaError) Error() string { return e.reason }

func mediaFailure(ctx context.Context, reason string, status int) error {
	if ctx.Err() != nil {
		reason = "timeout"
	}
	return &mediaError{reason: reason, status: status}
}

func (c *mediaClient) jsonRequest(ctx context.Context, method, path string, body any, result any, reason string) error {
	b, err := json.Marshal(body)
	if err != nil {
		return mediaFailure(ctx, reason, 0)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(b))
	if err != nil {
		return mediaFailure(ctx, reason, 0)
	}
	req.SetBasicAuth(c.publicKey, c.secretKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return mediaFailure(ctx, reason, 0)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mediaFailure(ctx, reason, resp.StatusCode)
	}
	if result != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(result); err != nil {
			return mediaFailure(ctx, reason, resp.StatusCode)
		}
	}
	return nil
}

func (c *mediaClient) upload(ctx context.Context, traceID string, key mediaKey, data []byte) (string, error) {
	digest := base64.StdEncoding.EncodeToString(key.digest[:])
	var registered struct {
		MediaID   string  `json:"mediaId"`
		UploadURL *string `json:"uploadUrl"`
	}
	err := c.jsonRequest(ctx, http.MethodPost, "/api/public/media", map[string]any{
		"traceId": traceID, "contentType": key.mime, "contentLength": len(data), "sha256Hash": digest, "field": "input",
	}, &registered, "register_failed")
	if err != nil {
		return "", err
	}
	if registered.MediaID == "" || strings.ContainsAny(registered.MediaID, "|@\r\n") {
		return "", mediaFailure(ctx, "register_failed", 0)
	}
	if registered.UploadURL == nil {
		return registered.MediaID, nil
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, *registered.UploadURL, bytes.NewReader(data))
	if err != nil {
		return "", mediaFailure(ctx, "upload_failed", 0)
	}
	// No Langfuse credentials are sent to the presigned storage host.
	req.Header.Set("Content-Type", key.mime)
	req.Header.Set("x-amz-checksum-sha256", digest)
	status := 0
	resp, uploadErr := c.http.Do(req)
	if resp != nil {
		status = resp.StatusCode
		resp.Body.Close()
	}
	patch := map[string]any{"uploadedAt": time.Now().UTC().Format(time.RFC3339Nano), "uploadHttpStatus": status, "uploadTimeMs": time.Since(start).Milliseconds()}
	failed := uploadErr != nil || status < 200 || status >= 300
	if failed {
		patch["uploadHttpError"] = "upload_failed"
	}
	patchErr := c.jsonRequest(ctx, http.MethodPatch, "/api/public/media/"+url.PathEscape(registered.MediaID), patch, nil, "upload_failed")
	if failed {
		return "", mediaFailure(ctx, "upload_failed", status)
	}
	if patchErr != nil {
		return "", patchErr
	}
	return registered.MediaID, nil
}

func diagnosticMediaType(value string) string {
	switch value {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf", "text/csv":
		return value
	default:
		return "other"
	}
}
