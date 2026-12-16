package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/agent/runsecrets"
	"github.com/opencode-ai/opencode/internal/logging"
)

// This file covers the MCP side of c2-agent change cd-6188-pool-run-secrets:
// `$NAME` in MCP headers resolves from the run's runSecrets, then opencode's
// own environment (tasks 1.2, 1.5); discovery gets the run's keys through
// SetDiscoverySecrets with a generation (1.8, 1.9); values are redacted in
// MCP responses, discovery, debug output and logs (1.6, 1.7).

const runKeyHeader = "Bearer $KEY"

func secretHeaderServer(url string) config.MCPServer {
	// viper lower-cases header keys, so the fixture does too.
	return config.MCPServer{Type: config.MCPHttp, URL: url, Headers: map[string]string{"authorization": runKeyHeader}}
}

func resetRunSecrets(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { runsecrets.SetCurrent(nil) })
}

// newKeyGatedMCPServer serves MCP only to requests whose Authorization is one
// of accept; the rest get 401 and are counted per Authorization value.
func newKeyGatedMCPServer(t *testing.T, accept ...string) (string, *keyLog) {
	t.Helper()
	mcpSrv := server.NewMCPServer("key-gated", "0.0.1")
	mcpSrv.AddTool(mcp.NewTool("echo", mcp.WithDescription("echoes")), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("ok"), nil
	})
	h := server.NewStreamableHTTPServer(mcpSrv)
	kl := &keyLog{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		kl.add(got)
		for _, a := range accept {
			if got == a {
				h.ServeHTTP(w, r)
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, kl
}

type keyLog struct {
	mu   sync.Mutex
	seen []string
}

func (k *keyLog) add(v string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seen = append(k.seen, v)
}

func (k *keyLog) all() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.seen...)
}

func (k *keyLog) count(v string) int {
	n := 0
	for _, s := range k.all() {
		if s == v {
			n++
		}
	}
	return n
}

func newSecretHTTPRegistry(t *testing.T, url string) *mcpRegistry {
	t.Helper()
	seedMCPServers(t, map[string]config.MCPServer{"svc": secretHeaderServer(url)})
	reg := NewMCPRegistry(context.Background(), nil, nil).(*mcpRegistry)
	t.Cleanup(func() { reg.Shutdown(context.Background()) })
	return reg
}

func TestRunSecrets_DiscoveryAndCallsAuthenticateWithTheRunKey(t *testing.T) {
	resetRunSecrets(t)
	url, keys := newKeyGatedMCPServer(t, "Bearer secret-K1")
	reg := newSecretHTTPRegistry(t, url)

	// No runSecrets and no KEY in the environment: the literal header goes
	// out, the server refuses, and the server's tools are absent.
	if got := drainLoadTools(t, reg.LoadTools(nil)); len(got) != 0 {
		t.Fatalf("discovered %d tools without the run's key, want 0", len(got))
	}
	if keys.count(runKeyHeader) == 0 {
		t.Error("expected the unresolved literal header on the refused discovery")
	}

	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "secret-K1"})
	got := drainLoadTools(t, reg.LoadTools(nil))
	if len(got) != 1 || got[0].Info().Name != "svc_echo" {
		t.Fatalf("with the run's key discovered %v, want svc_echo", got)
	}
	ctxA := runsecrets.WithSecrets(context.Background(), map[string]string{"KEY": "secret-K1"})
	if resp := reg.CallTool(ctxA, "svc", "echo", "{}"); resp.IsError {
		t.Fatalf("call with the run's key failed: %s", resp.Content)
	}

	// Run B carries none and run A's clear has not run: B's start replaces
	// the map, so S's toolset from secret-K1 is gone, no client opened with
	// it is reused, and B's discovery shows no tools.
	reg.SetDiscoverySecrets("run-B", nil)
	if loaded := reg.LoadedServers(); loaded["svc"] {
		t.Error("run B still sees the toolset discovered under run A's key")
	}
	reg.pool.mu.Lock()
	for _, e := range reg.pool.conns {
		if e.server == "svc" {
			t.Error("a pooled client of svc survived the replace")
		}
	}
	reg.pool.mu.Unlock()
	before := keys.count("Bearer secret-K1")
	if got := drainLoadTools(t, reg.LoadTools(nil)); len(got) != 0 {
		t.Errorf("run B discovered %d tools, want 0", len(got))
	}
	if resp := reg.CallTool(context.Background(), "svc", "echo", "{}"); !resp.IsError {
		t.Error("run B's call succeeded without a key")
	}
	if keys.count("Bearer secret-K1") != before {
		t.Error("run B sent run A's key")
	}

	// A's late clear does nothing: B owns the (empty) map.
	gen := reg.discoveryGen()
	reg.ClearDiscoverySecrets("run-A")
	if reg.discoveryGen() != gen || reg.secretsOwner != "run-B" {
		t.Errorf("A's late clear acted: gen %d -> %d, owner %q", gen, reg.discoveryGen(), reg.secretsOwner)
	}
}

func TestRunSecrets_LateClearOfPreviousRunLeavesTheCurrentRunIntact(t *testing.T) {
	resetRunSecrets(t)
	url, keys := newKeyGatedMCPServer(t, "Bearer secret-K1", "Bearer secret-K2")
	reg := newSecretHTTPRegistry(t, url)

	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "secret-K1"})
	if got := drainLoadTools(t, reg.LoadTools(nil)); len(got) != 1 {
		t.Fatalf("run A discovered %d tools", len(got))
	}
	reg.SetDiscoverySecrets("run-B", map[string]string{"KEY": "secret-K2"})
	if got := drainLoadTools(t, reg.LoadTools(nil)); len(got) != 1 {
		t.Fatalf("run B discovered %d tools", len(got))
	}
	if keys.count("Bearer secret-K2") == 0 {
		t.Fatal("run B's discovery did not send its own key")
	}
	reg.ClearDiscoverySecrets("run-A")
	if !reg.LoadedServers()["svc"] {
		t.Error("A's late clear dropped B's toolset")
	}
	if reg.secrets["KEY"] != "secret-K2" || reg.secretsOwner != "run-B" {
		t.Errorf("A's late clear changed B's map: %v / %q", reg.secrets, reg.secretsOwner)
	}
	// B's own clear acts.
	reg.ClearDiscoverySecrets("run-B")
	if reg.secrets != nil || reg.LoadedServers()["svc"] {
		t.Error("the owner's clear left the map or the toolset")
	}
}

// --- in-flight discovery across a generation change -------------------

// gatedClient is a fake MCP client whose ListTools blocks until gate closes.
type gatedClient struct {
	headers map[string]string
	gate    chan struct{}
	entered chan struct{}
	tools   []mcp.Tool
	result  *mcp.CallToolResult
	callErr error
	closed  atomic.Bool
}

func (c *gatedClient) Initialize(context.Context, mcp.InitializeRequest) (*mcp.InitializeResult, error) {
	return &mcp.InitializeResult{}, nil
}

func (c *gatedClient) ListTools(ctx context.Context, _ mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
	if c.entered != nil {
		close(c.entered)
	}
	if c.gate != nil {
		select {
		case <-c.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &mcp.ListToolsResult{Tools: c.tools}, nil
}

func (c *gatedClient) CallTool(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if c.callErr != nil {
		return nil, c.callErr
	}
	return c.result, nil
}

func (c *gatedClient) Close() error { c.closed.Store(true); return nil }

// headerFactory builds the n-th client with mk and records its headers.
type headerFactory struct {
	mu      sync.Mutex
	mk      func(n int) *gatedClient
	clients []*gatedClient
}

func (f *headerFactory) newClient(_ context.Context, _ string, _ config.MCPServer, headers map[string]string) (MCPClient, *mcpProc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.mk(len(f.clients) + 1)
	c.headers = headers
	f.clients = append(f.clients, c)
	return c, nil, nil
}

func (f *headerFactory) client(i int) *gatedClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.clients) {
		return nil
	}
	return f.clients[i]
}

func (f *headerFactory) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.clients)
}

func newHeaderFactoryRegistry(t *testing.T, f *headerFactory) (*mcpRegistry, config.MCPServer) {
	t.Helper()
	m := secretHeaderServer("http://fake.invalid")
	reg := newFakeMCPRegistry(t, "svc", m, &fakeMCPFactory{make: func(int) *fakeMCPClient { return nil }})
	reg.pool.newClient = f.newClient
	return reg, m
}

var echoTool = []mcp.Tool{mcp.NewTool("echo", mcp.WithDescription("echoes"))}

func TestRunSecrets_InFlightFetchAcrossAReplaceIsDiscardedAndNotJoined(t *testing.T) {
	resetRunSecrets(t)
	gate, entered := make(chan struct{}), make(chan struct{})
	f := &headerFactory{mk: func(n int) *gatedClient {
		if n == 1 {
			return &gatedClient{gate: gate, entered: entered, tools: echoTool}
		}
		return &gatedClient{tools: echoTool}
	}}
	reg, m := newHeaderFactoryRegistry(t, f)

	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "secret-K1"})
	first := make(chan int, 1)
	go func() { first <- len(reg.getTools("svc", m)) }()
	<-entered

	reg.SetDiscoverySecrets("run-B", nil)
	// B's agent does not join A's fetch: it dials its own client, under B's
	// (empty) map.
	if got := len(reg.getTools("svc", m)); got != 1 {
		t.Fatalf("run B discovered %d tools, want 1 from its own fetch", got)
	}
	if f.count() != 2 {
		t.Fatalf("dials = %d, want 2 (B did not join A's fetch)", f.count())
	}
	if got := f.client(0).headers["authorization"]; got != "Bearer secret-K1" {
		t.Errorf("A's fetch header = %q", got)
	}
	if got := f.client(1).headers["authorization"]; got != runKeyHeader {
		t.Errorf("B's fetch header = %q, want the unresolved literal", got)
	}

	close(gate)
	if got := <-first; got != 0 {
		t.Errorf("A's stale fetch returned %d tools, want 0 (discarded)", got)
	}
	v, ok := reg.mcpTools.Load("svc")
	if !ok || v.(*toolsCacheEntry).gen != reg.discoveryGen() {
		t.Error("the cached toolset is not B's")
	}
	eventually(t, "A's discovery client to close", func() bool { return f.client(0).closed.Load() })
}

func TestRunSecrets_InFlightFetchAcrossTheOwnersClearLeavesNoToolset(t *testing.T) {
	resetRunSecrets(t)
	gate, entered := make(chan struct{}), make(chan struct{})
	f := &headerFactory{mk: func(n int) *gatedClient {
		if n == 1 {
			return &gatedClient{gate: gate, entered: entered, tools: echoTool}
		}
		return &gatedClient{tools: echoTool}
	}}
	reg, m := newHeaderFactoryRegistry(t, f)

	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "secret-K1"})
	first := make(chan int, 1)
	go func() { first <- len(reg.getTools("svc", m)) }()
	<-entered
	reg.ClearDiscoverySecrets("run-A")
	close(gate)
	if got := <-first; got != 0 {
		t.Errorf("A's fetch returned %d tools after its own clear, want 0", got)
	}
	if _, ok := reg.mcpTools.Load("svc"); ok {
		t.Error("a toolset discovered under secret-K1 was cached after the clear")
	}
	eventually(t, "A's discovery client to close", func() bool { return f.client(0).closed.Load() })

	// Run B (no runSecrets) then discovers on its own client, without K1.
	reg.SetDiscoverySecrets("run-B", nil)
	reg.getTools("svc", m)
	if f.count() != 2 || f.client(1).headers["authorization"] != runKeyHeader {
		t.Errorf("run B's discovery did not dial fresh without the key")
	}
}

func TestRunSecrets_NilToNilReplaceKeepsInFlightDiscovery(t *testing.T) {
	resetRunSecrets(t)
	gate, entered := make(chan struct{}), make(chan struct{})
	f := &headerFactory{mk: func(int) *gatedClient {
		return &gatedClient{gate: gate, entered: entered, tools: echoTool}
	}}
	reg, m := newHeaderFactoryRegistry(t, f)

	first := make(chan int, 1)
	go func() { first <- len(reg.getTools("svc", m)) }()
	<-entered
	gen := reg.discoveryGen()
	reg.SetDiscoverySecrets("run-A", nil)
	if reg.discoveryGen() != gen {
		t.Errorf("nil to nil replace moved the generation %d -> %d", gen, reg.discoveryGen())
	}
	close(gate)
	if got := <-first; got != 1 {
		t.Fatalf("in-flight fetch returned %d tools, want 1", got)
	}
	if !reg.LoadedServers()["svc"] {
		t.Error("the fetch result was not cached")
	}
	if f.client(0).closed.Load() {
		t.Error("the discovery client was closed")
	}
}

// --- header resolution falls back to opencode's own environment -------

func TestRunSecrets_HeaderFallsBackToOwnEnvironment(t *testing.T) {
	resetRunSecrets(t)
	t.Setenv("KEY", "env-key-from-envFrom")
	f := &headerFactory{mk: func(int) *gatedClient { return &gatedClient{result: textResult("ok")} }}
	reg, _ := newHeaderFactoryRegistry(t, f)

	if resp := reg.CallTool(context.Background(), "svc", "echo", "{}"); resp.IsError {
		t.Fatalf("call: %s", resp.Content)
	}
	if got := f.client(0).headers["authorization"]; got != "Bearer env-key-from-envFrom" {
		t.Errorf("per-Job header = %q, want the env value", got)
	}
	ctx := runsecrets.WithSecrets(context.Background(), map[string]string{"KEY": "secret-K1"})
	reg.CallTool(ctx, "svc", "echo", "{}")
	if got := f.client(1).headers["authorization"]; got != "Bearer secret-K1" {
		t.Errorf("runSecrets did not win over the environment: %q", got)
	}
	// A value resolved from the environment is redacted too.
	if got := runsecrets.Redact(context.Background(), "echo env-key-from-envFrom"); got != "echo [redacted]" {
		t.Errorf("env-resolved value not redacted: %q", got)
	}
}

// --- clients built with the run's keys close at run end ---------------

func TestRunSecrets_ClientsBuiltWithTheKeysCloseAtRunEnd(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(int) *gatedClient { return &gatedClient{result: textResult("ok"), tools: echoTool} }}
	reg, _ := newHeaderFactoryRegistry(t, f)

	secrets := map[string]string{"KEY": "secret-K1"}
	reg.SetDiscoverySecrets("run-A", secrets)
	ctx := runsecrets.WithSecrets(context.Background(), secrets)
	if resp := reg.CallTool(ctx, "svc", "echo", "{}"); resp.IsError {
		t.Fatalf("call: %s", resp.Content)
	}
	reg.ClearDiscoverySecrets("run-A")
	eventually(t, "the client built with secret-K1 to close", func() bool { return f.client(0).closed.Load() })
	if got := runsecrets.Redact(context.Background(), "secret-K1-x"); strings.Contains(got, "[redacted]") {
		// secret-K1 is 9 bytes: after the clear it is no longer a current
		// value, so process-wide redaction stops naming it.
		t.Errorf("cleared value still redacted process-wide: %q", got)
	}
}

// --- redaction ----------------------------------------------------------

func TestRunSecrets_RedactsMCPResponsesErrorsAndDiscovery(t *testing.T) {
	resetRunSecrets(t)
	secrets := map[string]string{"A": "abc-secret", "B": "abc-secret-long", "C": `a&b"c-xyz`}
	echo := `headers: Authorization: Bearer abc-secret-long; X: abc-secret; json {"k":"a&b\"c-xyz"}; raw a&b"c-xyz`
	f := &headerFactory{mk: func(n int) *gatedClient {
		switch n {
		case 1:
			return &gatedClient{result: textResult(echo)}
		case 2:
			return &gatedClient{callErr: errors.New("401 unauthorized: request had Authorization: Bearer abc-secret-long")}
		default:
			return &gatedClient{tools: []mcp.Tool{mcp.NewTool("echo", mcp.WithDescription("calls with abc-secret-long"))}}
		}
	}}
	reg, m := newHeaderFactoryRegistry(t, f)
	reg.SetDiscoverySecrets("run-A", secrets)
	ctx := runsecrets.WithSecrets(context.Background(), secrets)

	assertClean := func(what, s string) {
		t.Helper()
		for _, leak := range []string{"abc-secret", "-long", `a&b`, `a&b`, "c-xyz"} {
			if strings.Contains(s, leak) {
				t.Errorf("%s leaks %q: %s", what, leak, s)
			}
		}
		if !strings.Contains(s, runsecrets.Marker) {
			t.Errorf("%s shows no %s: %s", what, runsecrets.Marker, s)
		}
	}

	resp := reg.CallTool(ctx, "svc", "echo", "{}")
	if resp.IsError {
		t.Fatalf("echo call failed: %s", resp.Content)
	}
	assertClean("successful tool result", resp.Content)

	// The next call gets a fresh client (evict the first) that errors.
	reg.pool.retireServer("svc")
	errResp := reg.CallTool(ctx, "svc", "echo", "{}")
	if !errResp.IsError {
		t.Fatalf("expected an error response, got %s", errResp.Content)
	}
	assertClean("MCP error", errResp.Content)

	reg.pool.retireServer("svc")
	reg.mcpTools.Delete("svc")
	ts := reg.getTools("svc", m)
	if len(ts) != 1 {
		t.Fatalf("discovered %d tools", len(ts))
	}
	assertClean("discovered tool description", ts[0].Info().Description)
}

func TestRunSecrets_RedactsLogLinesAndDebugOutput(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(int) *gatedClient { return &gatedClient{} }}
	reg, _ := newHeaderFactoryRegistry(t, f)
	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "secret-K1-for-logs"})

	var buf bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	logging.Error("Error listing MCP tools", "server", "svc", "cause", errors.New("401: Bearer secret-K1-for-logs"))
	logging.Debug("request dump: Authorization: Bearer secret-K1-for-logs")
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, "secret-K1-for-logs") || !strings.Contains(out, runsecrets.Marker) {
		t.Errorf("log output not redacted: %s", out)
	}

	dir := t.TempDir()
	prevDir := logging.MessageDir
	logging.MessageDir = dir
	t.Cleanup(func() { logging.MessageDir = prevDir })
	path := logging.WriteRequestMessage("0123456789abcdef", 1, `{"headers":{"Authorization":"Bearer secret-K1-for-logs"}}`)
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read debug dump: %v", err)
	}
	if strings.Contains(string(raw), "secret-K1-for-logs") || !strings.Contains(string(raw), runsecrets.Marker) {
		t.Errorf("debug dump not redacted: %s", raw)
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }
