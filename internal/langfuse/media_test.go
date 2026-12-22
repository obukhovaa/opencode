package langfuse

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/opencode-ai/opencode/internal/config"
)

func mediaKeyFor(mime string, b []byte) mediaKey { return mediaKey{mime, sha256.Sum256(b)} }

func TestMediaUploadProtocolAndReplay(t *testing.T) {
	data := []byte("the whole file, unchanged")
	digest := sha256.Sum256(data)
	checksum := base64.StdEncoding.EncodeToString(digest[:])
	var registrations, uploads, patches atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage" {
			pk, sk, ok := r.BasicAuth()
			if !ok || pk != "pk" || sk != "sk" {
				t.Error("missing media API credentials")
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/public/media":
			registrations.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["traceId"] != "trace-1" || body["field"] != "input" || body["sha256Hash"] != checksum || body["contentType"] != "application/pdf" || body["contentLength"] != float64(len(data)) {
				t.Errorf("incorrect registration: %#v", body)
			}
			json.NewEncoder(w).Encode(map[string]any{"mediaId": "media-1", "uploadUrl": server.URL + "/storage"})
		case "PUT /storage":
			uploads.Add(1)
			b, _ := io.ReadAll(r.Body)
			if !bytes.Equal(b, data) || r.Header.Get("x-amz-checksum-sha256") != checksum || r.Header.Get("Content-Type") != "application/pdf" {
				t.Error("changed upload")
			}
			if r.Header.Get("Authorization") != "" {
				t.Error("credentials forwarded to storage")
			}
			w.WriteHeader(http.StatusOK)
		case "PATCH /api/public/media/media-1":
			patches.Add(1)
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["uploadHttpStatus"] != float64(200) || body["uploadTimeMs"] == nil || body["uploadedAt"] == nil || body["uploadHttpError"] != nil {
				t.Error("invalid completion metadata")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := newMediaClient(server.URL, "pk", "sk")
	for range 2 {
		id, err := c.ensure(context.Background(), "trace-1", mediaKeyFor("application/pdf", data), data)
		if err != nil || id != "media-1" {
			t.Fatalf("id=%q err=%v", id, err)
		}
	}
	if registrations.Load() != 1 || uploads.Load() != 1 || patches.Load() != 1 {
		t.Fatal("replay made another request")
	}
}

func TestMediaTypeAndEviction(t *testing.T) {
	var registrations, uploads atomic.Int32
	var mu sync.Mutex
	stored := map[string]bool{}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			registrations.Add(1)
			var body struct {
				Type string `json:"contentType"`
				Hash string `json:"sha256Hash"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			key := body.Type + body.Hash
			mu.Lock()
			exists := stored[key]
			stored[key] = true
			mu.Unlock()
			var uploadURL any
			if !exists {
				uploadURL = server.URL + "/storage"
			}
			json.NewEncoder(w).Encode(map[string]any{"mediaId": fmt.Sprintf("id-%s-%s", body.Type, body.Hash), "uploadUrl": uploadURL})
		case "PUT":
			uploads.Add(1)
			w.WriteHeader(200)
		case "PATCH":
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	c := newMediaClient(server.URL, "pk", "sk")
	c.capacity = 2
	data := []byte("same bytes")
	var ids []string
	for _, mime := range []string{"text/csv", "text/plain", "application/pdf", "text/csv"} {
		id, err := c.ensure(context.Background(), "trace", mediaKeyFor(mime, data), data)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if ids[0] == ids[1] || ids[0] != ids[3] {
		t.Fatal("MIME identity was lost")
	}
	if registrations.Load() != 4 || uploads.Load() != 3 || c.lru.Len() != 2 || len(c.cache) != 2 || len(c.calls) != 0 {
		t.Fatal("eviction retained bytes/registry or re-uploaded stored content")
	}
}

func TestMediaConcurrentRegistration(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		t.Run(fmt.Sprint("evicted=", evicted), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if count.Add(1) == 1 {
					close(entered)
				}
				<-release
				io.WriteString(w, `{"mediaId":"shared","uploadUrl":null}`)
			}))
			defer server.Close()
			c := newMediaClient(server.URL, "pk", "sk")
			c.capacity = 1
			key := mediaKeyFor("application/pdf", []byte("data"))
			if evicted {
				old := c.lru.PushFront(mediaEntry{key, "former"})
				c.cache[key] = old
				c.lru.Remove(old)
				delete(c.cache, key)
			}
			result := make(chan string, 2)
			go func() { id, _ := c.ensure(context.Background(), "a", key, []byte("data")); result <- id }()
			<-entered
			// A second caller must wait on the leading request without registering.
			ctx, cancel := context.WithCancel(context.Background())
			waiting := make(chan struct{})
			go func() { close(waiting); id, _ := c.ensure(ctx, "b", key, []byte("data")); result <- id }()
			<-waiting
			close(release)
			a, b := <-result, <-result
			cancel()
			if a != "shared" || b != "shared" || count.Load() != 1 {
				t.Fatalf("results %q/%q, registrations %d", a, b, count.Load())
			}
		})
	}
}

func TestMediaFailureRetryAndTimeoutWaiter(t *testing.T) {
	for _, status := range []int{400, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if count.Add(1) == 1 {
					http.Error(w, "upstream secret sentinel", status)
					return
				}
				io.WriteString(w, `{"mediaId":"retry","uploadUrl":null}`)
			}))
			defer server.Close()
			c := newMediaClient(server.URL, "pk", "sk")
			key := mediaKeyFor("image/png", []byte("data"))
			_, err := c.ensure(context.Background(), "t", key, []byte("data"))
			if err == nil || strings.Contains(err.Error(), "sentinel") {
				t.Fatal("unsafe/missing error")
			}
			if len(c.cache) != 0 || len(c.calls) != 0 {
				t.Fatal("failure cached")
			}
			id, err := c.ensure(context.Background(), "t", key, []byte("data"))
			if err != nil || id != "retry" {
				t.Fatal("failed media not retried")
			}
		})
	}
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(entered)
		<-r.Context().Done()
	}))
	defer server.Close()
	c := newMediaClient(server.URL, "pk", "sk")
	key := mediaKeyFor("image/png", []byte("data"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.ensure(ctx, "t", key, []byte("data")); done <- err }()
	<-entered
	waiter, stop := context.WithCancel(context.Background())
	stop()
	if _, err := c.ensure(waiter, "t2", key, []byte("data")); err == nil {
		t.Fatal("cancelled waiter succeeded")
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled leader succeeded")
	}
	if len(c.cache) != 0 || len(c.calls) != 0 {
		t.Fatal("timed out registration cached")
	}
}

func mediaPolicyFixture(t *testing.T, serverURL string) context.Context {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	config.Reset()
	viper.Reset()
	cfg, err := config.Load(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Telemetry = &config.TelemetryConfig{Media: &config.MediaTelemetryConfig{Enabled: true, Agents: []string{"scenario-*"}}, Generations: &config.GenerationTelemetryConfig{Enabled: true, LogInput: []string{"*"}}}
	c, _ := newTestClient()
	c.media = newMediaClient(serverURL, "pk", "sk")
	previous := globalClient
	globalClient = c
	t.Cleanup(func() { globalClient = previous; c.Shutdown(); config.Reset(); viper.Reset() })
	return c.TraceStart(context.Background(), TraceParams{Name: "media-test"})
}

func TestMediaPolicyEveryLookup(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		io.WriteString(w, `{"mediaId":"cached","uploadUrl":null}`)
	}))
	defer server.Close()
	ctx := mediaPolicyFixture(t, server.URL)
	defer EndTrace(ctx)
	file := MediaAttachment{MIMEType: "application/pdf", Data: []byte("full bytes")}
	EnsureMedia(ctx, "Scenario-Runner", []MediaAttachment{file, file})
	if requests.Load() != 1 || !strings.Contains(MediaReference("scenario-runner", "book.pdf", file.MIMEType, file.Data), "book.pdf: @@@langfuseMedia:") {
		t.Fatal("allowed agent did not render media")
	}
	if !strings.HasPrefix(MediaReference("scenario-runner", "", file.MIMEType, file.Data), "attachment:") {
		t.Fatal("unnamed fallback")
	}
	// A disallowed agent cannot render another agent's cached media or register.
	EnsureMedia(ctx, "coder", []MediaAttachment{file})
	if strings.Contains(MediaReference("coder", "book.pdf", file.MIMEType, file.Data), "langfuseMedia") || requests.Load() != 1 {
		t.Fatal("cross-agent cache disclosure")
	}
	for _, disable := range []func(){
		func() { config.Get().Telemetry.Generations.LogInput = nil },
		func() {
			config.Get().Telemetry.Generations.LogInput = []string{"*"}
			config.Get().Telemetry.Media.Enabled = false
		},
		func() { config.Get().Telemetry.Media = nil },
		func() { globalClient.enabled = false },
	} {
		disable()
		EnsureMedia(ctx, "scenario-runner", []MediaAttachment{file})
		if ShouldUploadMedia("scenario-runner") || strings.Contains(MediaReference("scenario-runner", "book.pdf", file.MIMEType, file.Data), "langfuseMedia") || requests.Load() != 1 {
			t.Fatal("policy did not close")
		}
	}
}

func TestMediaDiagnosticsAndTotalTimeout(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "RAW_ERROR_SENTINEL", 500) }))
	defer server.Close()
	ctx := mediaPolicyFixture(t, server.URL)
	defer EndTrace(ctx)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	file := MediaAttachment{MIMEType: "application/pdf", Data: []byte("FILE_BYTES_SENTINEL")}
	EnsureMedia(ctx, "scenario-runner", []MediaAttachment{file})
	output := logs.String()
	if !strings.Contains(output, "register_failed") || !strings.Contains(output, "application/pdf") || !strings.Contains(output, "status=500") {
		t.Fatal("missing safe diagnostics")
	}
	hash := sha256.Sum256(file.Data)
	for _, sentinel := range []string{"RAW_ERROR_SENTINEL", "FILE_BYTES_SENTINEL", server.URL, base64.StdEncoding.EncodeToString(hash[:])} {
		if strings.Contains(output, sentinel) {
			t.Fatalf("diagnostic leaked %q", sentinel)
		}
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer slow.Close()
	globalClient.media = newMediaClient(slow.URL, "pk", "sk")
	config.Get().Telemetry.Media.UploadTimeoutSeconds = 1
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	EnsureMedia(bounded, "scenario-runner", []MediaAttachment{file, {MIMEType: "text/csv", Data: []byte("different")}})
	if time.Since(start) > 2*time.Second {
		t.Fatal("uploads did not share configured deadline")
	}
	if len(globalClient.media.cache) != 0 {
		t.Fatal("timed-out media cached")
	}
}

func TestMediaTraceInputUsesChildObservation(t *testing.T) {
	c, sr := newTestClient()
	parent := c.TraceStart(context.Background(), TraceParams{Name: "parent", Input: "parent input"})
	child := c.TraceStart(parent, TraceParams{Name: "child", IsChild: true})
	SetTraceInput(child, "file: @@@langfuseMedia:type=text/csv|id=id|source=bytes@@@")
	c.TraceEnd(child)
	c.TraceEnd(parent)
	if got, _ := attrValue(sr.Ended(), "parent", "langfuse.trace.input"); got != "parent input" {
		t.Fatal("child overwrote parent input")
	}
	if got, _ := attrValue(sr.Ended(), "child", "langfuse.observation.input"); !strings.Contains(got, "langfuseMedia") {
		t.Fatal("child missing media input")
	}
}

func TestMediaUploadFailureReportsSafeStatus(t *testing.T) {
	var registrations, patches atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			registrations.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"mediaId": "failed", "uploadUrl": server.URL + "/signed?secret=URL_SENTINEL"})
		case "PUT":
			http.Error(w, "STORAGE_ERROR_SENTINEL", 503)
		case "PATCH":
			patches.Add(1)
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["uploadHttpStatus"] != float64(503) || body["uploadHttpError"] != "upload_failed" {
				t.Error("unsafe failure report")
			}
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	c := newMediaClient(server.URL, "pk", "sk")
	data := []byte("data")
	for range 2 {
		_, err := c.ensure(context.Background(), "t", mediaKeyFor("image/png", data), data)
		if err == nil || err.Error() != "upload_failed" {
			t.Fatalf("unexpected failure %v", err)
		}
	}
	if registrations.Load() != 2 || patches.Load() != 2 || len(c.cache) != 0 {
		t.Fatal("failed PUT cached or unreported")
	}
}

// Observing Done makes joining a single flight deterministic without sleeps.
type observedWaitContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (c *observedWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	return c.Context.Done()
}

func TestMediaLeadingFailureSharedByWaiters(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if requests.Add(1) == 1 {
			close(entered)
			<-release
			http.Error(w, "RAW_SENTINEL", 500)
			return
		}
		io.WriteString(w, `{"mediaId":"retry","uploadUrl":null}`)
	}))
	defer server.Close()
	c := newMediaClient(server.URL, "pk", "sk")
	data := []byte("data")
	key := mediaKeyFor("application/pdf", data)
	results := make(chan error, 2)
	go func() { _, err := c.ensure(context.Background(), "first", key, data); results <- err }()
	<-entered
	waiter := &observedWaitContext{Context: context.Background(), joined: make(chan struct{})}
	go func() { _, err := c.ensure(waiter, "second", key, data); results <- err }()
	<-waiter.joined
	close(release)
	for range 2 {
		if err := <-results; err == nil {
			t.Fatal("failed flight returned success")
		}
	}
	if requests.Load() != 1 || len(c.cache) != 0 || len(c.calls) != 0 {
		t.Fatal("failure was duplicated or cached")
	}
	if id, err := c.ensure(context.Background(), "next-turn", key, data); err != nil || id != "retry" || requests.Load() != 2 {
		t.Fatal("later turn did not retry")
	}
}

func TestMediaDiagnosticTypeAllowlist(t *testing.T) {
	for _, mime := range []string{"image/png", "application/pdf", "text/csv"} {
		if diagnosticMediaType(mime) != mime {
			t.Fatal("known MIME lost")
		}
	}
	for _, mime := range []string{"PRIVATE_FILE_NAME", "text/csv;filename=private", "image/png\nprivate"} {
		if diagnosticMediaType(mime) != "other" {
			t.Fatal("untrusted MIME leaked")
		}
	}
}
