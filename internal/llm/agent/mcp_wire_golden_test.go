package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/version"
)

// The wire golden files hold every request the MCP client sends to a server
// that speaks a protocol revision before 2026-07-28, as recorded on mcp-go
// v0.43.2. They are the reference for the SDK upgrade: the same requests have
// to go out in the same order, with the same params and the same headers.
//
// The servers in this file are written by hand and use nothing of the SDK, so
// a change of SDK cannot change what they record. An unknown method is
// answered with -32601, as a server of that age does.
//
// Do not record the files again to make a failure go away. A difference means
// the client sends something else than it did; setting the variable below is
// for a change of the requests that is intended and reviewed.
const (
	mcpWireGoldenDir       = "testdata/mcp_wire"
	mcpWireGoldenUpdateEnv = "OPENCODE_UPDATE_MCP_WIRE_GOLDEN"
	// mcpWireGoldenHelperEnv turns the test binary into the stdio server; its
	// value is the file the server records the received lines in.
	mcpWireGoldenHelperEnv = "OPENCODE_MCP_WIRE_GOLDEN_RECORD"
)

// wireEntry is one message as a server received it.
type wireEntry struct {
	// HTTP is the HTTP method and request URI; empty over stdio.
	HTTP string `json:"http,omitempty"`
	// Headers are the request headers as the server's net/http parsed them.
	// Content-Length is among them, so a body that grew by one byte shows.
	Headers map[string][]string `json:"headers,omitempty"`
	// Bytes is the length of a stdio line without its newline.
	Bytes int `json:"bytes,omitempty"`
	// Message is the JSON-RPC message with its keys sorted.
	Message json.RawMessage `json:"message,omitempty"`
}

// wireCanonical re-encodes a JSON-RPC message with sorted keys and exact
// numbers. Text that is not JSON is kept as a string, so it still shows.
func wireCanonical(raw []byte) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		v = map[string]any{"notJSON": string(raw)}
	}
	out, err := json.Marshal(v)
	if err != nil {
		out, _ = json.Marshal(map[string]any{"notJSON": string(raw)})
	}
	return out
}

// wireBehaviour is how a hand-written server answers.
type wireBehaviour struct {
	// revision is the protocol revision the server answers initialize with;
	// empty means 2025-06-18, the one the client asks for.
	revision string
	// paged splits tools/list into two pages.
	paged bool
}

var wireEchoTool = map[string]any{
	"name":        "echo",
	"description": "Echoes the text.",
	"inputSchema": map[string]any{
		"type":       "object",
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
		"required":   []string{"text"},
	},
}

// wireAnswer returns the method of one received message and what a
// hand-written server replies to it: nil for a notification and for a call of
// the tool "hang", which is never answered; a JSON-RPC response otherwise.
func wireAnswer(raw []byte, b wireBehaviour) (method string, answer []byte) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name   string `json:"name"`
			Cursor string `json:"cursor"`
		} `json:"params"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", nil
	}
	if len(msg.ID) == 0 {
		return msg.Method, nil
	}
	reply := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
	switch msg.Method {
	case "initialize":
		revision := b.revision
		if revision == "" {
			revision = "2025-06-18"
		}
		reply["result"] = map[string]any{
			"protocolVersion": revision,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "golden", "version": "1"},
		}
	case "tools/list":
		switch {
		case b.paged && msg.Params.Cursor == "":
			reply["result"] = map[string]any{"tools": []any{wireEchoTool}, "nextCursor": "page-2"}
		case b.paged:
			reply["result"] = map[string]any{"tools": []any{map[string]any{
				"name":        "second",
				"description": "Is listed on the second page.",
				"inputSchema": map[string]any{"type": "object"},
			}}}
		default:
			reply["result"] = map[string]any{"tools": []any{wireEchoTool}}
		}
	case "tools/call":
		if msg.Params.Name == "hang" {
			return msg.Method, nil
		}
		reply["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": "echoed"}}}
	default:
		reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
	}
	out, _ := json.Marshal(reply)
	return msg.Method, out
}

// wireRecorder collects the entries of one scenario.
type wireRecorder struct {
	mu      sync.Mutex
	entries []wireEntry
}

func (r *wireRecorder) add(e wireEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, e)
}

func (r *wireRecorder) addHTTP(req *http.Request, body []byte) {
	r.add(wireEntry{
		HTTP:    req.Method + " " + req.URL.RequestURI(),
		Headers: req.Header.Clone(),
		Message: wireCanonical(body),
	})
}

func (r *wireRecorder) snapshot() []wireEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]wireEntry(nil), r.entries...)
}

// wireHTTPServer is a streamable HTTP server of a pre-2026 revision: it
// hands out a session id on initialize, accepts notifications with 202 and
// has no standalone stream.
type wireHTTPServer struct {
	wireRecorder
	wireBehaviour
	url      string
	sessions atomic.Int32
	events   atomic.Int32
	// stream makes the server answer a request with an event stream whose
	// events carry ids, as a server with resumable streams does.
	stream bool
	// lose404 makes the server answer the next tools/call with 404, as it
	// does for a session it no longer knows.
	lose404 atomic.Bool
	// reject400 makes it answer the next tools/call with 400 and a JSON-RPC
	// error of an implementation-defined code, the other way servers refuse
	// an unknown session.
	reject400 atomic.Bool
	// intercept, when set, may answer a POST in its own way; it reports
	// whether it did. No golden scenario sets it.
	intercept func(w http.ResponseWriter, req *http.Request, method string, body []byte) bool
}

func newWireHTTPServer(t *testing.T, configure func(*wireHTTPServer)) *wireHTTPServer {
	t.Helper()
	s := &wireHTTPServer{}
	if configure != nil {
		configure(s)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		s.addHTTP(req, body)
		switch req.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK)
			return
		case http.MethodPost:
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		method, answer := wireAnswer(body, s.wireBehaviour)
		if s.intercept != nil && s.intercept(w, req, method, body) {
			return
		}
		if answer == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if method == "tools/call" && s.lose404.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if method == "tools/call" && s.reject400.CompareAndSwap(true, false) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"Bad Request: No valid session ID provided"}}`))
			return
		}
		if method == "initialize" {
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("golden-session-%d", s.sessions.Add(1)))
		}
		if s.stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "id: golden-event-%d\nevent: message\ndata: %s\n\n", s.events.Add(1), answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(ts.Close)
	s.url = ts.URL + "/mcp"
	return s
}

// methods returns the JSON-RPC methods of the recorded requests, in order;
// a request without a body counts under its HTTP method.
func (r *wireRecorder) methods() []string {
	var out []string
	for _, e := range r.snapshot() {
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(e.Message, &msg)
		if msg.Method == "" {
			msg.Method, _, _ = strings.Cut(e.HTTP, " ")
		}
		out = append(out, msg.Method)
	}
	return out
}

// count returns how many requests of one HTTP method the server has seen.
func (s *wireHTTPServer) count(httpMethod string) int {
	n := 0
	for _, e := range s.snapshot() {
		if strings.HasPrefix(e.HTTP, httpMethod+" ") {
			n++
		}
	}
	return n
}

// wireSSEServer is a server of the HTTP+SSE transport: a GET opens the event
// stream and names the endpoint the messages are posted to, and the answers
// come back on the stream.
type wireSSEServer struct {
	wireRecorder
	url     string
	streams atomic.Int32
	mu      sync.Mutex
	// events holds, by stream, what is still to be written to it.
	events map[string]chan string
	// endpoint, when set, replaces the endpoint the stream names for the
	// messages, and answer the answer to a message when it returns one. post
	// may take a message over altogether: it returns the status the POST is
	// answered with (0 for 202) and the events to put on the stream, as they
	// are written, and reports whether it did. No golden scenario sets any
	// of them.
	endpoint func(stream string) string
	answer   func(body []byte) []byte
	post     func(body []byte) (status int, events []string, handled bool)
}

// wireSSEMessage is the event that carries one JSON-RPC message.
func wireSSEMessage(message []byte) string {
	return fmt.Sprintf("event: message\ndata: %s\n\n", message)
}

func newWireSSEServer(t *testing.T, configure func(*wireSSEServer)) *wireSSEServer {
	t.Helper()
	s := &wireSSEServer{events: map[string]chan string{}}
	if configure != nil {
		configure(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, req *http.Request) {
		s.addHTTP(req, nil)
		id := fmt.Sprintf("golden-stream-%d", s.streams.Add(1))
		events := make(chan string, 8)
		s.mu.Lock()
		s.events[id] = events
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		endpoint := "/message?sessionId=" + id
		if s.endpoint != nil {
			endpoint = s.endpoint(id)
		}
		fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", endpoint)
		w.(http.Flusher).Flush()
		for {
			select {
			case event := <-events:
				fmt.Fprint(w, event)
				w.(http.Flusher).Flush()
			case <-req.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		s.addHTTP(req, body)
		s.mu.Lock()
		events := s.events[req.URL.Query().Get("sessionId")]
		s.mu.Unlock()
		if s.post != nil {
			if status, own, handled := s.post(body); handled {
				for _, event := range own {
					if events != nil {
						events <- event
					}
				}
				if status == 0 {
					status = http.StatusAccepted
				}
				w.WriteHeader(status)
				return
			}
		}
		_, answer := wireAnswer(body, wireBehaviour{})
		if s.answer != nil {
			if own := s.answer(body); own != nil {
				answer = own
			}
		}
		if answer != nil && events != nil {
			events <- wireSSEMessage(answer)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})
	s.url = ts.URL + "/sse"
	return s
}

// TestMCPWireGoldenStdioHelper is not a test. TestMCPWireGolden re-executes
// the test binary with mcpWireGoldenHelperEnv set, and it serves MCP over
// stdio by hand, appending every line it receives to the named file.
func TestMCPWireGoldenStdioHelper(t *testing.T) {
	path := os.Getenv(mcpWireGoldenHelperEnv)
	if path == "" {
		t.Skip("helper process for TestMCPWireGolden")
	}
	record, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for in.Scan() {
		line := in.Bytes()
		if _, err := record.Write(append(append([]byte(nil), line...), '\n')); err != nil {
			os.Exit(2)
		}
		if _, answer := wireAnswer(line, wireBehaviour{}); answer != nil {
			if _, err := os.Stdout.Write(append(answer, '\n')); err != nil {
				os.Exit(2)
			}
		}
	}
	os.Exit(0)
}

// wireStdioConfig is the server entry that runs the stdio helper, which
// records the lines it receives in the file record.
func wireStdioConfig(record string) config.MCPServer {
	return config.MCPServer{
		Type:    config.MCPStdio,
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPWireGoldenStdioHelper$"},
		Env:     []string{mcpWireGoldenHelperEnv + "=" + record},
	}
}

// wireStdioEntries reads what the stdio helper recorded.
func wireStdioEntries(t *testing.T, path string) []wireEntry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the stdio record: %v", err)
	}
	var entries []wireEntry
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		entries = append(entries, wireEntry{Bytes: len(line), Message: wireCanonical([]byte(line))})
	}
	return entries
}

// checkWireGolden compares entries with the golden file name, or writes the
// file when mcpWireGoldenUpdateEnv is set.
func checkWireGolden(t *testing.T, name string, entries []wireEntry) {
	t.Helper()
	got, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join(mcpWireGoldenDir, name+".golden.json")
	if os.Getenv(mcpWireGoldenUpdateEnv) != "" {
		if err := os.MkdirAll(mcpWireGoldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s", path)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the client no longer sends what %s holds.\n--- sent now\n%s--- recorded\n%s", path, got, want)
	}
}

// newWireRegistry returns a registry with the one server "golden". The client
// version is fixed, because initialize carries it.
func newWireRegistry(t *testing.T, m config.MCPServer) *mcpRegistry {
	t.Helper()
	prev := version.Version
	version.Version = "0.0.0-golden"
	t.Cleanup(func() { version.Version = prev })
	seedMCPServers(t, map[string]config.MCPServer{"golden": m})
	reg := NewMCPRegistry(context.Background(), nil, nil).(*mcpRegistry)
	t.Cleanup(func() { wireShutdown(reg) })
	return reg
}

func wireShutdown(reg *mcpRegistry) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reg.Shutdown(ctx)
}

// wireDiscover runs discovery and checks the tools the server offers.
func wireDiscover(t *testing.T, reg *mcpRegistry, want int) {
	t.Helper()
	found := drainLoadTools(t, reg.LoadTools(nil))
	if len(found) != want {
		t.Fatalf("discovered %d tools, want %d", len(found), want)
	}
	for _, tool := range found {
		info := tool.Info()
		if info.Name != "golden_echo" {
			continue
		}
		if info.Description != "Echoes the text." {
			t.Errorf("description = %q", info.Description)
		}
		if _, ok := info.Parameters["text"]; !ok || len(info.Required) != 1 || info.Required[0] != "text" {
			t.Errorf("tool schema = %v, required %v", info.Parameters, info.Required)
		}
		return
	}
	t.Errorf("golden_echo is not among the discovered tools")
}

func wireCall(t *testing.T, reg *mcpRegistry) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp := reg.CallTool(ctx, "golden", "echo", `{"text":"hi"}`)
	if resp.IsError || resp.Content != "echoed" {
		t.Fatalf("tool call: %+v", resp)
	}
}

func TestMCPWireGolden(t *testing.T) {
	// Static headers of both kinds: one that names the caller and one the
	// server entry adds for its own reasons.
	headers := map[string]string{"Authorization": "Bearer golden-token", "X-Golden-Static": "static-value"}
	httpServer := func(srv *wireHTTPServer) config.MCPServer {
		return config.MCPServer{Type: config.MCPHttp, URL: srv.url, Headers: headers}
	}

	// Discovery, one call and shutdown over streamable HTTP.
	t.Run("http", func(t *testing.T) {
		srv := newWireHTTPServer(t, nil)
		reg := newWireRegistry(t, httpServer(srv))
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "http", srv.snapshot())
	})

	// The same against a server that answers with event streams whose events
	// carry ids.
	t.Run("http_stream", func(t *testing.T) {
		srv := newWireHTTPServer(t, func(s *wireHTTPServer) { s.stream = true })
		reg := newWireRegistry(t, httpServer(srv))
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "http_stream", srv.snapshot())
	})

	// The server lists its tools on two pages.
	t.Run("http_paged", func(t *testing.T) {
		srv := newWireHTTPServer(t, func(s *wireHTTPServer) { s.paged = true })
		reg := newWireRegistry(t, httpServer(srv))
		wireDiscover(t, reg, 2)
		wireShutdown(reg)
		checkWireGolden(t, "http_paged", srv.snapshot())
	})

	// The server answers initialize with an older revision than it was asked
	// for; the requests after it name that revision.
	t.Run("http_older_revision", func(t *testing.T) {
		srv := newWireHTTPServer(t, func(s *wireHTTPServer) { s.revision = "2025-03-26" })
		reg := newWireRegistry(t, httpServer(srv))
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "http_older_revision", srv.snapshot())
	})

	// The server forgets the session between two calls: the second call is
	// answered with 404 and goes out again on a new session.
	t.Run("http_session_lost", func(t *testing.T) {
		srv := newWireHTTPServer(t, nil)
		reg := newWireRegistry(t, httpServer(srv))
		wireCall(t, reg)
		srv.lose404.Store(true)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "http_session_lost", srv.snapshot())
	})

	// The server refuses the session with a JSON-RPC error instead: the call
	// fails and is not sent again, the client is closed, and the next call
	// opens a new session.
	t.Run("http_session_rejected", func(t *testing.T) {
		srv := newWireHTTPServer(t, nil)
		reg := newWireRegistry(t, httpServer(srv))
		wireCall(t, reg)
		srv.reject400.Store(true)
		if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); !resp.IsError {
			t.Fatalf("the refused call succeeded: %+v", resp)
		}
		// The retired client closes in the background; its DELETE has to be
		// in before the next call, or the order of the record is open.
		eventually(t, "the retired client to end its session", func() bool { return srv.count(http.MethodDelete) == 1 })
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "http_session_rejected", srv.snapshot())
	})

	// Discovery, one call and shutdown over stdio.
	t.Run("stdio", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "stdio.jsonl")
		reg := newWireRegistry(t, wireStdioConfig(record))
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "stdio", wireStdioEntries(t, record))
	})

	// A stdio call the caller gives up on: nothing follows the request, and
	// the server is stopped by closing its stdin. The notification the SDK
	// would send for such a call mostly loses to that close, so this record
	// alone does not show that none is sent: the case stdio-cancellation of
	// TestMCPSDKDefaults does, on a client that stays open.
	t.Run("stdio_call_abandoned", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "stdio.jsonl")
		reg := newWireRegistry(t, wireStdioConfig(record))
		// Connect first: the caller's patience below is shorter than a
		// process start.
		wireCall(t, reg)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if resp := reg.CallTool(ctx, "golden", "hang", "{}"); !resp.IsError {
			t.Fatalf("the abandoned call succeeded: %+v", resp)
		}
		wireShutdown(reg)
		checkWireGolden(t, "stdio_call_abandoned", wireStdioEntries(t, record))
	})

	// Discovery and one call over HTTP+SSE, which opens a stream per use.
	t.Run("sse", func(t *testing.T) {
		srv := newWireSSEServer(t, nil)
		reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url, Headers: headers})
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		wireShutdown(reg)
		checkWireGolden(t, "sse", srv.snapshot())
	})
}
