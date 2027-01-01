package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/opencode-ai/opencode/internal/clitool"
	"github.com/opencode-ai/opencode/internal/clitool/mcpserve"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/agent/runsecrets"
	"github.com/opencode-ai/opencode/internal/llm/tools"
)

// TestMCPSDKDefaults has one case for every default of mcp-go that differs
// between v0.43.2 and v1.10.0 (MCPSDKDefaults). The case of a pinned default
// shows that the client still behaves as on v0.43.2; the case of a changed
// one shows what the client does now, which docs/mcp.md describes under "SDK
// defaults". Each case is named "<default>/pinned" or "<default>/changed".
func TestMCPSDKDefaults(t *testing.T) {
	cases := map[string]func(*testing.T){
		"handshake-revision":              sdkHandshakeRevision,
		"handshake-accepted-revisions":    sdkHandshakeAcceptedRevisions,
		"request-ids":                     sdkRequestIDs,
		"initialized-notification-params": sdkInitializedParams,
		"input-round-trips":               sdkInputRoundTrips,
		"tools-list-repeated-cursor":      sdkRepeatedCursor,
		"server-requests":                 sdkServerRequests,
		"http-redirects":                  sdkRedirects,
		"http-response-size":              sdkResponseSize,
		"http-session-delete-headers":     sdkSessionDeleteHeaders,
		"http-stream-resumption":          sdkStreamResumption,
		"http-requests-after-404":         sdkRequestsAfter404,
		"http-error-answers":              sdkErrorAnswers,
		"http-notification-204":           sdkNotification204,
		"event-stream-parsing":            sdkEventStreamParsing,
		"sse-response-deadline":           sdkSSEResponseDeadline,
		"sse-endpoint-origin":             sdkSSEEndpointOrigin,
		"sse-endpoint-repeated":           sdkSSEEndpointRepeated,
		"initialize-typed-members":        sdkInitializeTypedMembers,
		"tool-schema-decoding":            sdkToolSchemaDecoding,
		"tool-list-typed-members":         sdkToolListTypedMembers,
		"tool-result-decoding":            sdkToolResultDecoding,
		"error-answer-texts":              sdkErrorAnswerTexts,
		"tool-list-redaction":             sdkToolListRedaction,
		"resource-link-rendering":         sdkResourceLinkRendering,
		"content-meta-rendering":          sdkContentMetaRendering,
		"sdk-log-level":                   sdkLogLevel,
		"sdk-log-wording":                 sdkLogWording,
		"serve-handshake-revision":        sdkServeHandshakeRevision,
		"serve-cancellation":              sdkServeCancellation,
		"serve-duplicate-request-ids":     sdkServeDuplicateRequestIDs,
		"serve-requests-of-2026-07-28":    sdkServeModernRequests,
		"serve-tool-annotations":          sdkServeToolAnnotations,
		"serve-unsupported-method-texts":  sdkServeUnsupportedMethodTexts,
		"serve-request-validation":        sdkServeRequestValidation,
		"serve-tool-call-queue":           sdkServeToolCallQueue,
		"serve-answer-order":              sdkServeAnswerOrder,
	}
	// The stdio cases start processes and are kept in a file of their own.
	for name, run := range sdkStdioCases {
		cases[name] = run
	}

	listed := map[string]bool{}
	for _, d := range MCPSDKDefaults() {
		if listed[d.Name] {
			t.Errorf("default %q is listed twice", d.Name)
			continue
		}
		listed[d.Name] = true
		handling := "changed"
		if d.Pinned {
			handling = "pinned"
		}
		run, ok := cases[d.Name]
		if !ok {
			if runtime.GOOS == "windows" && strings.HasPrefix(d.Name, "stdio-") {
				continue
			}
			t.Errorf("default %q has no case", d.Name)
			continue
		}
		t.Run(d.Name+"/"+handling, run)
	}
	for name := range cases {
		if !listed[name] {
			t.Errorf("case %q belongs to no default in MCPSDKDefaults", name)
		}
	}
}

var sdkGoldenHeaders = map[string]string{"Authorization": "Bearer golden-token", "X-Golden-Static": "static-value"}

func sdkHTTPConfig(srv *wireHTTPServer) config.MCPServer {
	return config.MCPServer{Type: config.MCPHttp, URL: srv.url, Headers: sdkGoldenHeaders}
}

// sdkAcquire connects the client of server "golden" and returns it, for the
// cases that look at what the SDK itself returns.
func sdkAcquire(t *testing.T, reg *mcpRegistry) *mcpConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := reg.pool.acquire(ctx, "golden", config.Get().MCPServers["golden"])
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { reg.pool.release(conn, false) })
	return conn
}

// sdkTransportOf connects the client of server m and returns its transport.
// One server at a time: each registry replaces the entry "golden".
func sdkTransportOf(t *testing.T, m config.MCPServer) transport.Interface {
	t.Helper()
	return sdkAcquire(t, newWireRegistry(t, m)).client.(*mcpSDKClient).GetTransport()
}

// sdkText is a tool result of one text block.
func sdkText(text string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
}

func sdkEchoRequest() mcp.CallToolRequest {
	req := mcp.CallToolRequest{}
	req.Params.Name = "echo"
	req.Params.Arguments = map[string]any{"text": "hi"}
	return req
}

// sdkReply writes a JSON-RPC result for the request in body.
func sdkReply(w http.ResponseWriter, body []byte, result any) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(sdkResult(body, result))
}

func sdkResult(body []byte, result any) []byte {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(body, &msg)
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	return out
}

func sdkCount(methods []string, method string) int {
	n := 0
	for _, m := range methods {
		if m == method {
			n++
		}
	}
	return n
}

// The client asks for 2025-06-18 with initialize and sends nothing of the
// 2026-07-28 revision: no server/discover probe and no Mcp-Method header.
func sdkHandshakeRevision(t *testing.T) {
	srv := newWireHTTPServer(t, nil)
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	wireCall(t, reg)

	methods := srv.methods()
	if methods[0] != "initialize" {
		t.Errorf("first request is %q, want initialize", methods[0])
	}
	if slices.Contains(methods, "server/discover") {
		t.Errorf("the client probed with server/discover: %v", methods)
	}
	var first struct {
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	entries := srv.snapshot()
	_ = json.Unmarshal(entries[0].Message, &first)
	if first.Params.ProtocolVersion != "2025-06-18" {
		t.Errorf("initialize asks for %q, want 2025-06-18", first.Params.ProtocolVersion)
	}
	for _, e := range entries {
		if _, ok := e.Headers["Mcp-Method"]; ok {
			t.Errorf("%s carries an Mcp-Method header", e.HTTP)
		}
		if bytes.Contains(e.Message, []byte("io.modelcontextprotocol/")) {
			t.Errorf("a request carries metadata of the 2026-07-28 revision: %s", e.Message)
		}
	}
}

// An initialize answer that names a revision v0.43.2 did not know fails the
// connect with the same error, before notifications/initialized is sent.
func sdkHandshakeAcceptedRevisions(t *testing.T) {
	for _, revision := range []string{"2025-11-25", "2026-07-28", "1999-01-01"} {
		t.Run("refuses "+revision, func(t *testing.T) {
			srv := newWireHTTPServer(t, func(s *wireHTTPServer) { s.revision = revision })
			reg := newWireRegistry(t, sdkHTTPConfig(srv))
			resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
			want := (mcp.UnsupportedProtocolVersionError{Version: revision}).Error()
			if !resp.IsError || resp.Content != want {
				t.Errorf("call = %+v, want the error %q", resp, want)
			}
			methods := srv.methods()
			if slices.Contains(methods, "notifications/initialized") || slices.Contains(methods, "tools/call") {
				t.Errorf("the client went on after a refused revision: %v", methods)
			}
		})
	}
	for _, revision := range mcpHandshakeVersions {
		t.Run("takes "+revision, func(t *testing.T) {
			srv := newWireHTTPServer(t, func(s *wireHTTPServer) { s.revision = revision })
			reg := newWireRegistry(t, sdkHTTPConfig(srv))
			wireCall(t, reg)
		})
	}
}

// Request ids are integers that count from 1 on every connection. The SDK
// alone numbers the requests of all clients of a process in one sequence.
func sdkRequestIDs(t *testing.T) {
	for range 2 {
		srv := newWireHTTPServer(t, nil)
		reg := newWireRegistry(t, sdkHTTPConfig(srv))
		wireCall(t, reg)
		var ids []string
		for _, e := range srv.snapshot() {
			var msg struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(e.Message, &msg)
			if len(msg.ID) > 0 {
				ids = append(ids, string(msg.ID))
			}
		}
		if got := strings.Join(ids, ","); got != "1,2" {
			t.Errorf("request ids of one connection = %s, want 1,2", got)
		}
	}
}

// notifications/initialized carries an empty params object.
func sdkInitializedParams(t *testing.T) {
	srv := newWireHTTPServer(t, nil)
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	wireCall(t, reg)
	for _, e := range srv.snapshot() {
		if !bytes.Contains(e.Message, []byte(`"notifications/initialized"`)) {
			continue
		}
		if !bytes.Contains(e.Message, []byte(`"params":{}`)) {
			t.Errorf("notifications/initialized = %s, want an empty params object", e.Message)
		}
		return
	}
	t.Error("notifications/initialized was not sent")
}

// A result that asks for input is not acted on: the call is sent once. The
// SDK alone would send it again.
func sdkInputRoundTrips(t *testing.T) {
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/call" {
				return false
			}
			sdkReply(w, body, map[string]any{"resultType": "input_required", "inputRequests": map[string]any{}, "requestState": "again"})
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
	if got := sdkCount(srv.methods(), "tools/call"); got != 1 {
		t.Errorf("tools/call sent %d times, want 1", got)
	}
}

// A server that hands out the same cursor again ends the listing with an
// error at once. On v0.43.2 the client asked again until the discovery
// budget of 30 seconds ran out. Either way the server contributes no tools.
func sdkRepeatedCursor(t *testing.T) {
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/list" {
				return false
			}
			sdkReply(w, body, map[string]any{"tools": []any{wireEchoTool}, "nextCursor": "same-again"})
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	start := time.Now()
	if found := drainLoadTools(t, reg.LoadTools(nil)); len(found) != 0 {
		t.Errorf("discovered %d tools from a listing that never ends, want 0", len(found))
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("the listing took %s; it should end at the repeated cursor", elapsed)
	}
	// Two requests show the repetition; discovery tries once more on a
	// fresh client.
	if got := sdkCount(srv.methods(), "tools/list"); got != 4 {
		t.Errorf("tools/list sent %d times, want 4", got)
	}
}

// A request from the server that the client does not support is answered
// with -32601 (method not found). On v0.43.2 it was -32603 (internal error).
// ping is answered as before.
func sdkServerRequests(t *testing.T) {
	answers := make(chan []byte, 2)
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, req *http.Request, method string, body []byte) bool {
			if method == "" && bytes.Contains(body, []byte(`"from-server-`)) {
				// The client's answer to a request of the server.
				answers <- body
				w.WriteHeader(http.StatusAccepted)
				return true
			}
			if method != "tools/call" {
				return false
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, ask := range []string{"ping", "roots/list"} {
				fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"from-server-%s\",\"method\":%q}\n\n", ask, ask)
				w.(http.Flusher).Flush()
				select {
				case <-answers:
				case <-req.Context().Done():
					return true
				case <-time.After(10 * time.Second):
					return true
				}
			}
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", sdkResult(body, map[string]any{"content": []any{map[string]any{"type": "text", "text": "asked"}}}))
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "asked" {
		t.Fatalf("call: %+v", resp)
	}
	var ping, roots struct {
		Result json.RawMessage `json:"result"`
		Error  struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	for _, e := range srv.snapshot() {
		switch {
		case bytes.Contains(e.Message, []byte(`"from-server-ping"`)):
			_ = json.Unmarshal(e.Message, &ping)
		case bytes.Contains(e.Message, []byte(`"from-server-roots/list"`)):
			_ = json.Unmarshal(e.Message, &roots)
		}
	}
	if string(ping.Result) != "{}" || ping.Error.Code != 0 {
		t.Errorf("answer to ping = %+v, want an empty result", ping)
	}
	if roots.Error.Code != mcp.METHOD_NOT_FOUND {
		t.Errorf("answer to roots/list has code %d, want %d", roots.Error.Code, mcp.METHOD_NOT_FOUND)
	}

	// Over HTTP+SSE a request of the server may carry the id of a call that
	// waits for its answer. It is passed over. On v0.43.2 it was taken for
	// the answer, and the call failed with "failed to unmarshal response:
	// unexpected end of JSON input".
	sse := newWireSSEServer(t, func(s *wireSSEServer) {
		s.post = func(body []byte) (int, []string, bool) {
			if !bytes.Contains(body, []byte(`"tools/call"`)) {
				return 0, nil, false
			}
			var call struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(body, &call)
			return 0, []string{
				wireSSEMessage([]byte(`{"jsonrpc":"2.0","id":` + string(call.ID) + `,"method":"ping"}`)),
				wireSSEMessage(sdkResult(body, sdkText("asked over sse"))),
			}, true
		}
	})
	sseReg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: sse.url})
	if resp := sseReg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "asked over sse" {
		t.Errorf("call that shares its id with a request of the server = %+v", resp)
	}
}

// sdkRedirector answers every request with a redirect to the same path on
// target, which is another origin.
func sdkRedirector(t *testing.T, target string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target+req.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// A redirect to another origin is followed, with the configured headers, as
// net/http follows it. The SDK's own HTTP client refuses one.
func sdkRedirects(t *testing.T) {
	t.Run("streamable http", func(t *testing.T) {
		srv := newWireHTTPServer(t, nil)
		via := sdkRedirector(t, strings.TrimSuffix(srv.url, "/mcp"))
		reg := newWireRegistry(t, config.MCPServer{Type: config.MCPHttp, URL: via + "/mcp", Headers: sdkGoldenHeaders})
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
		for _, e := range srv.snapshot() {
			if strings.HasPrefix(e.HTTP, "POST") && len(e.Headers["X-Golden-Static"]) == 0 {
				t.Errorf("%s arrived without the configured header", e.HTTP)
			}
		}
	})
	t.Run("http+sse", func(t *testing.T) {
		srv := newWireSSEServer(t, nil)
		via := sdkRedirector(t, strings.TrimSuffix(srv.url, "/sse"))
		reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: via + "/sse", Headers: sdkGoldenHeaders})
		wireDiscover(t, reg, 1)
		wireCall(t, reg)
	})
}

// An answer of any size arrives whole. The SDK alone refuses a message of
// more than 32 MiB.
func sdkResponseSize(t *testing.T) {
	big := func(body []byte, size int) []byte {
		return sdkResult(body, map[string]any{"content": []any{map[string]any{"type": "text", "text": strings.Repeat("x", size)}}})
	}
	check := func(t *testing.T, reg *mcpRegistry, size int) {
		t.Helper()
		conn := sdkAcquire(t, reg)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result, err := conn.client.CallTool(ctx, sdkEchoRequest())
		if err != nil {
			t.Fatalf("call: %v", err)
		}
		text, ok := result.Content[0].(mcp.TextContent)
		if !ok || len(text.Text) != size {
			t.Fatalf("the result holds %d bytes of text, want %d", len(text.Text), size)
		}
	}
	httpServer := func(t *testing.T, size int) *mcpRegistry {
		srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
			s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
				if method != "tools/call" {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(big(body, size))
				return true
			}
		})
		return newWireRegistry(t, sdkHTTPConfig(srv))
	}

	// Runs in short mode too, where the two answers past the bound are
	// skipped; an answer of 5 MiB arrives with or without the pin.
	t.Run("no bound of the SDK's own", func(t *testing.T) {
		for name, sdkTransport := range map[string]any{
			"streamable http": sdkTransportOf(t, sdkHTTPConfig(newWireHTTPServer(t, nil))).(*mcpHTTPTransport).StreamableHTTP,
			"http+sse":        sdkTransportOf(t, config.MCPServer{Type: config.MCPSse, URL: newWireSSEServer(t, nil).url}).(*mcpSSETransport).SSE,
		} {
			field := reflect.ValueOf(sdkTransport).Elem().FieldByName("maxMessageBytes")
			if !field.IsValid() || field.Kind() != reflect.Int64 {
				t.Fatalf("the SDK's %s transport keeps its size bound elsewhere now: audit its limits again", name)
			}
			if got := field.Int(); got != 0 {
				t.Errorf("the SDK's %s transport refuses a message of more than %d bytes, want no bound", name, got)
			}
		}
	})
	t.Run("5 MiB over streamable http", func(t *testing.T) {
		check(t, httpServer(t, 5<<20), 5<<20)
	})
	// Past the bound the SDK applies by default. Slow, and heavy on memory.
	const pastTheBound = 33 << 20
	t.Run("33 MiB over streamable http", func(t *testing.T) {
		if testing.Short() {
			t.Skip("allocates several times 33 MiB")
		}
		check(t, httpServer(t, pastTheBound), pastTheBound)
	})
	t.Run("33 MiB over http+sse", func(t *testing.T) {
		if testing.Short() {
			t.Skip("allocates several times 33 MiB")
		}
		srv := newWireSSEServer(t, func(s *wireSSEServer) {
			s.answer = func(body []byte) []byte {
				if !bytes.Contains(body, []byte(`"tools/call"`)) {
					return nil
				}
				return big(body, pastTheBound)
			}
		})
		reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url})
		check(t, reg, pastTheBound)
	})
}

// The request that ends a session carries the session id and the revision
// and none of the configured headers. The SDK alone adds them.
func sdkSessionDeleteHeaders(t *testing.T) {
	srv := newWireHTTPServer(t, nil)
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	wireCall(t, reg)
	wireShutdown(reg)
	for _, e := range srv.snapshot() {
		if !strings.HasPrefix(e.HTTP, http.MethodDelete) {
			continue
		}
		for name := range e.Headers {
			if !slices.Contains([]string{"Accept-Encoding", "User-Agent", "Mcp-Session-Id", "Mcp-Protocol-Version"}, name) {
				t.Errorf("the DELETE carries %s", name)
			}
		}
		if got := e.Headers["Mcp-Session-Id"]; len(got) != 1 || got[0] != "golden-session-1" {
			t.Errorf("the DELETE names the session %v", got)
		}
		return
	}
	t.Error("no DELETE was sent at shutdown")
}

// An answer stream that the server ends before the answer fails the call.
// The SDK alone would reopen it with a GET that carries Last-Event-ID.
func sdkStreamResumption(t *testing.T) {
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, _ []byte) bool {
			if method != "tools/call" {
				return false
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "id: early-1\nretry: 10\n\n")
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
	if !resp.IsError || !strings.Contains(resp.Content, "reopening it is not enabled") {
		t.Errorf("call = %+v, want the failure of a stream that ended early", resp)
	}
	if got := srv.count(http.MethodGet); got != 0 {
		t.Errorf("the client sent %d GET requests, want none", got)
	}
}

// After a 404 the SDK refuses further requests on that connection itself,
// with the error of a lost session. On v0.43.2 they went out without a
// session id. The registry retires the client either way; this is about a
// call that already held it.
func sdkRequestsAfter404(t *testing.T) {
	srv := newWireHTTPServer(t, nil)
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	conn := sdkAcquire(t, reg)
	srv.lose404.Store(true)
	if _, err := conn.client.CallTool(context.Background(), sdkEchoRequest()); !errors.Is(err, transport.ErrSessionTerminated) {
		t.Fatalf("the call answered with 404 failed with %v", err)
	}
	sent := len(srv.snapshot())
	_, err := conn.client.CallTool(context.Background(), sdkEchoRequest())
	if !errors.Is(err, transport.ErrSessionTerminated) || !mcpRequestNotSent(err) {
		t.Errorf("the call after the 404 failed with %v, want a lost session that counts as not sent", err)
	}
	if got := len(srv.snapshot()); got != sent {
		t.Errorf("the call after the 404 reached the server (%d requests, was %d)", got, sent)
	}
}

// Failed HTTP answers are reported in other words, and without the body
// where the status says enough, also when the body is a JSON-RPC error. A
// status other than 200 and 202 is a failure whatever the body holds. All of
// them retire the client.
func sdkErrorAnswers(t *testing.T) {
	refuse := func(t *testing.T, onMethod string, status int, contentType, body string) *mcpRegistry {
		srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
			s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, _ []byte) bool {
				if method != onMethod {
					return false
				}
				if contentType != "" {
					w.Header().Set("Content-Type", contentType)
				}
				w.WriteHeader(status)
				fmt.Fprint(w, body)
				return true
			}
		})
		return newWireRegistry(t, sdkHTTPConfig(srv))
	}
	t.Run("401", func(t *testing.T) {
		// Was: request failed with status 401: who are you
		conn := sdkAcquire(t, refuse(t, "tools/call", http.StatusUnauthorized, "text/plain", "who are you"))
		_, err := conn.client.CallTool(context.Background(), sdkEchoRequest())
		if err == nil || err.Error() != "transport error: authorization required" {
			t.Errorf("error = %v", err)
		}
		if !mcpConnBroken(context.Background(), err, true) || mcpRequestNotSent(err) {
			t.Errorf("a 401 has to retire the client and is not sent again")
		}
	})
	t.Run("4xx on initialize", func(t *testing.T) {
		// Was: request failed with status 405: no
		reg := refuse(t, "initialize", http.StatusMethodNotAllowed, "text/plain", "no")
		resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
		if !resp.IsError || resp.Content != "transport error: server returned 4xx for initialize POST, likely a legacy SSE server" {
			t.Errorf("call = %+v", resp)
		}
	})
	t.Run("401 with a JSON-RPC error", func(t *testing.T) {
		// Was the server's text: token expired
		conn := sdkAcquire(t, refuse(t, "tools/call", http.StatusUnauthorized, "application/json", `{"jsonrpc":"2.0","id":2,"error":{"code":-32001,"message":"token expired"}}`))
		_, err := conn.client.CallTool(context.Background(), sdkEchoRequest())
		if err == nil || err.Error() != "transport error: authorization required" {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("401 over http+sse", func(t *testing.T) {
		// Was: request failed with status 401: <body>
		srv := newWireSSEServer(t, func(s *wireSSEServer) {
			s.post = func(body []byte) (int, []string, bool) {
				return http.StatusUnauthorized, nil, bytes.Contains(body, []byte(`"tools/call"`))
			}
		})
		reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url})
		resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
		if !resp.IsError || resp.Content != "transport error: authorization required" {
			t.Errorf("call = %+v", resp)
		}
	})
	t.Run("4xx on initialize with a JSON-RPC error", func(t *testing.T) {
		// Was the server's text: invalid request: bad request
		reg := refuse(t, "initialize", http.StatusBadRequest, "application/json", `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"bad request"}}`)
		resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
		if !resp.IsError || resp.Content != "transport error: server returned 4xx for initialize POST, likely a legacy SSE server" {
			t.Errorf("call = %+v", resp)
		}
	})
	t.Run("another status with a result", func(t *testing.T) {
		// Was taken for the answer: the call succeeded and the client stayed.
		const answer = `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"fine"}]}}`
		for _, status := range []int{http.StatusCreated, http.StatusBadRequest} {
			conn := sdkAcquire(t, refuse(t, "tools/call", status, "application/json", answer))
			_, err := conn.client.CallTool(context.Background(), sdkEchoRequest())
			if want := fmt.Sprintf("transport error: request failed with status %d: %s", status, answer); err == nil || err.Error() != want {
				t.Errorf("error = %v, want %s", err, want)
			}
			if !mcpConnBroken(context.Background(), err, true) || mcpRequestNotSent(err) {
				t.Errorf("status %d has to retire the client and is not sent again", status)
			}
		}
	})
	t.Run("error status with JSON that is no JSON-RPC error", func(t *testing.T) {
		// Was taken for an answer, which then failed to parse.
		conn := sdkAcquire(t, refuse(t, "tools/call", http.StatusInternalServerError, "application/json", `{"message":"broken"}`))
		_, err := conn.client.CallTool(context.Background(), sdkEchoRequest())
		if err == nil || err.Error() != `transport error: request failed with status 500: {"message":"broken"}` {
			t.Errorf("error = %v", err)
		}
		if !mcpConnBroken(context.Background(), err, true) || mcpRequestNotSent(err) {
			t.Errorf("a 500 has to retire the client and is not sent again")
		}
	})
}

// A server may answer a notification with 204. On v0.43.2 only 200 and 202
// were taken, so such a server failed the connect at notifications/initialized
// with "notification failed with status 204".
func sdkNotification204(t *testing.T) {
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, _ []byte) bool {
			if method != "notifications/initialized" {
				return false
			}
			w.WriteHeader(http.StatusNoContent)
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	wireCall(t, reg)
}

// An event whose data spans several lines is put together. On v0.43.2 only
// the last line was kept and the answer was lost; over HTTP+SSE the call then
// waited for its timeout. A stream that ends before the answer fails the call
// in other words.
func sdkEventStreamParsing(t *testing.T) {
	twoLines := func(body []byte) string {
		answer := sdkResult(body, sdkText("joined"))
		half := bytes.IndexByte(answer, ',') + 1
		return fmt.Sprintf("event: message\ndata: %s\ndata: %s\n\n", answer[:half], answer[half:])
	}
	answerInTwoLines := true
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/call" {
				return false
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if !answerInTwoLines {
				fmt.Fprint(w, ": the stream ends here\n\n")
				return true
			}
			fmt.Fprint(w, twoLines(body))
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "joined" {
		t.Errorf("call = %+v", resp)
	}
	answerInTwoLines = false
	// Was: transport error: unexpected nil response
	if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); !resp.IsError || resp.Content != "transport error: SSE stream ended without a response" {
		t.Errorf("call on a stream that ends early = %+v", resp)
	}

	sse := newWireSSEServer(t, func(s *wireSSEServer) {
		s.post = func(body []byte) (int, []string, bool) {
			if !bytes.Contains(body, []byte(`"tools/call"`)) {
				return 0, nil, false
			}
			return 0, []string{twoLines(body)}, true
		}
	})
	sseReg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: sse.url})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if resp := sseReg.CallTool(ctx, "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "joined" {
		t.Errorf("call over http+sse = %+v", resp)
	}
}

// sdkSlowDeadlineEnv makes sdkSSEResponseDeadline wait out the 60 seconds
// the SDK would allow an answer over HTTP+SSE.
const sdkSlowDeadlineEnv = "OPENCODE_MCP_SDK_DEADLINE_TEST"

// sdkLateContext is a context whose deadline passes well before it is done.
// A context of the standard library is done an instant after its deadline.
// This one stretches the instant, so that code which goes by the deadline
// and code which waits for the context end a call at different times.
type sdkLateContext struct {
	context.Context
	deadline time.Time
	done     chan struct{}
}

func newSDKLateContext(deadline time.Time, doneAfter time.Duration) *sdkLateContext {
	c := &sdkLateContext{Context: context.Background(), deadline: deadline, done: make(chan struct{})}
	time.AfterFunc(doneAfter, func() { close(c.done) })
	return c
}

func (c *sdkLateContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c *sdkLateContext) Done() <-chan struct{}       { return c.done }

func (c *sdkLateContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// An answer over HTTP+SSE may take as long as the call timeout allows, and
// the caller's context is what ends the wait for it. The SDK alone gives up
// after 60 seconds, and under a context with a deadline it goes by that
// deadline itself and reports the end of the call in words of its own.
func sdkSSEResponseDeadline(t *testing.T) {
	srv := newWireSSEServer(t, nil)
	reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url})
	conn := sdkAcquire(t, reg)
	sse := conn.client.(*mcpSDKClient).GetTransport().(*mcpSSETransport).SSE
	field := reflect.ValueOf(sse).Elem().FieldByName("responseTimeout")
	if !field.IsValid() {
		t.Fatal("the SDK's SSE transport has no responseTimeout any more: audit its deadlines again")
	}
	if got := time.Duration(field.Int()); got != mcpNoSDKDeadline {
		t.Errorf("the SDK waits %s for an answer, want no deadline of its own", got)
	}

	// The tool "hang" is never answered.
	hang := mcp.CallToolRequest{}
	hang.Params.Name = "hang"

	// The call ends when the context is done, with the context's error,
	// however long ago the deadline passed.
	for _, c := range []struct {
		name     string
		deadline time.Duration
	}{
		{"deadline that passes during the wait", 30 * time.Millisecond},
		// The connection is open by now, so the request is still posted.
		{"deadline that passed before the request", -time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := conn.client.CallTool(context.Background(), sdkEchoRequest()); err != nil {
				t.Fatalf("call before: %v", err)
			}
			const doneAfter = 250 * time.Millisecond
			start := time.Now()
			_, err := conn.client.CallTool(newSDKLateContext(start.Add(c.deadline), doneAfter), hang)
			if err == nil || err.Error() != "transport error: context deadline exceeded" {
				t.Errorf("error = %v, want the error of the context", err)
			}
			if elapsed := time.Since(start); elapsed < doneAfter-20*time.Millisecond {
				t.Errorf("the call ended after %s, before its context was done", elapsed)
			}
		})
	}

	// What the model reads when a call runs out its timeout, time after time:
	// the SDK's timer and the context are due in the same instant.
	t.Run("call timeout", func(t *testing.T) {
		for range 20 {
			resp, _ := callMCPTool(context.Background(), conn.client, "hang", "{}", 30*time.Millisecond, -1)
			if want := `MCP tool "hang" timed out after 30ms — upstream MCP server did not respond.`; !resp.IsError || !strings.HasPrefix(resp.Content, want) {
				t.Fatalf("call = %+v, want %q", resp, want)
			}
		}
	})
	t.Run("handshake budget", func(t *testing.T) {
		withInitTimeout(t, 150*time.Millisecond)
		for range 6 {
			silent := newWireSSEServer(t, func(s *wireSSEServer) {
				s.post = func(body []byte) (int, []string, bool) {
					return 0, nil, bytes.Contains(body, []byte(`"initialize"`))
				}
			})
			silentReg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: silent.url})
			resp := silentReg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
			if want := `MCP handshake for tool "echo" did not complete within 150ms`; !resp.IsError || !strings.HasPrefix(resp.Content, want) {
				t.Fatalf("call = %+v, want %q", resp, want)
			}
		}
	})

	if os.Getenv(sdkSlowDeadlineEnv) == "" {
		t.Logf("set %s=1 to also wait 65 seconds for an answer", sdkSlowDeadlineEnv)
		return
	}
	slow := newWireSSEServer(t, func(s *wireSSEServer) {
		s.answer = func(body []byte) []byte {
			if bytes.Contains(body, []byte(`"tools/call"`)) {
				time.Sleep(65 * time.Second)
			}
			return nil
		}
	})
	slowReg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: slow.url})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if resp := slowReg.CallTool(ctx, "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "echoed" {
		t.Errorf("a call answered after 65 seconds: %+v", resp)
	}
}

// The endpoint a stream names has to have the scheme, host and port of the
// stream's URL, or the connect fails. v0.43.2 compared host and port only.
func sdkSSEEndpointOrigin(t *testing.T) {
	withInitTimeout(t, 500*time.Millisecond)
	var srv *wireSSEServer
	srv = newWireSSEServer(t, func(s *wireSSEServer) {
		s.endpoint = func(stream string) string {
			return "https://" + strings.TrimSuffix(strings.TrimPrefix(srv.url, "http://"), "/sse") + "/message?sessionId=" + stream
		}
	})
	reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url})
	resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
	if !resp.IsError || !strings.Contains(resp.Content, "handshake") {
		t.Errorf("call = %+v, want a connect that never completes", resp)
	}
	if got := srv.methods(); len(got) != 1 || got[0] != http.MethodGet {
		t.Errorf("requests = %v, want the GET of the stream alone", got)
	}
}

// A stream that names its endpoint a second time moves the messages to the
// endpoint it named last. On v0.43.2 the second event ended OpenCode with
// "panic: close of closed channel".
func sdkSSEEndpointRepeated(t *testing.T) {
	const second = "/message?sessionId=golden-stream-1&named=again"
	srv := newWireSSEServer(t, func(s *wireSSEServer) {
		s.post = func(body []byte) (int, []string, bool) {
			if !bytes.Contains(body, []byte(`"initialize"`)) {
				return 0, nil, false
			}
			_, answer := wireAnswer(body, wireBehaviour{})
			return 0, []string{"event: endpoint\ndata: " + second + "\n\n", wireSSEMessage(answer)}, true
		}
	})
	reg := newWireRegistry(t, config.MCPServer{Type: config.MCPSse, URL: srv.url})
	wireCall(t, reg)
	var posted []string
	for _, e := range srv.snapshot() {
		if strings.HasPrefix(e.HTTP, http.MethodPost) {
			posted = append(posted, strings.TrimPrefix(e.HTTP, "POST "))
		}
	}
	// initialize, then notifications/initialized and tools/call.
	if want := []string{"/message?sessionId=golden-stream-1", second, second}; !slices.Equal(posted, want) {
		t.Errorf("messages were posted to %v, want %v", posted, want)
	}
}

// An initialize answer in which a member of serverInfo that the SDK knows has
// another type than the SDK expects fails the connect. v0.43.2 knew a name
// and a version there and passed over the rest.
func sdkInitializeTypedMembers(t *testing.T) {
	for member, info := range map[string]string{
		"icons":       `{"name":"golden","version":"1","icons":[{"src":"https://example.invalid/i.png","sizes":"48x48"}]}`,
		"websiteUrl":  `{"name":"golden","version":"1","websiteUrl":{"href":"https://example.invalid"}}`,
		"description": `{"name":"golden","version":"1","description":["a"]}`,
	} {
		t.Run(member, func(t *testing.T) {
			srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
				s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
					if method != "initialize" {
						return false
					}
					sdkReply(w, body, json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":`+info+`}`))
					return true
				}
			})
			reg := newWireRegistry(t, sdkHTTPConfig(srv))
			resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
			if !resp.IsError || !strings.HasPrefix(resp.Content, "failed to unmarshal response: json: cannot unmarshal ") || !strings.Contains(resp.Content, "InitializeResult.serverInfo."+member) {
				t.Errorf("call = %+v, want a connect that fails on serverInfo.%s", resp, member)
			}
			if methods := srv.methods(); slices.Contains(methods, "notifications/initialized") || slices.Contains(methods, "tools/call") {
				t.Errorf("the client went on after an answer it could not decode: %v", methods)
			}
		})
	}
}

// Tool schemas are decoded more leniently, and one kind of reference is
// rewritten.
func sdkToolSchemaDecoding(t *testing.T) {
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/list" {
				return false
			}
			sdkReply(w, body, map[string]any{"tools": []any{
				// A type given as an array. v0.43.2 failed the whole listing.
				map[string]any{"name": "nullable", "inputSchema": map[string]any{
					"type":       []string{"object", "null"},
					"properties": map[string]any{"a": map[string]any{"type": "string"}},
				}},
				// The same in an output schema.
				map[string]any{"name": "nullable_output", "inputSchema": map[string]any{"type": "object"}, "outputSchema": map[string]any{
					"type": []string{"object", "null"},
				}},
				// Draft-07 definitions without a $schema. v0.43.2 kept the
				// reference as it was written.
				map[string]any{"name": "refs", "inputSchema": map[string]any{
					"type":        "object",
					"properties":  map[string]any{"x": map[string]any{"$ref": "#/definitions/X"}},
					"definitions": map[string]any{"X": map[string]any{"type": "string"}},
				}},
			}})
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	found := map[string]tools.ToolInfo{}
	for _, tool := range drainLoadTools(t, reg.LoadTools(nil)) {
		found[tool.Info().Name] = tool.Info()
	}
	for _, name := range []string{"golden_nullable", "golden_nullable_output"} {
		if _, ok := found[name]; !ok {
			t.Errorf("%s, a tool with an array type, is not listed: %v", name, found)
		}
	}
	x, _ := found["golden_refs"].Parameters["x"].(map[string]any)
	if x["$ref"] != "#/$defs/X" {
		t.Errorf("reference = %v, want #/$defs/X", x["$ref"])
	}
}

// A tool list in which a member that the SDK knows has another type than the
// SDK expects is refused whole, and the server contributes no tools. v0.43.2
// read the members it used and passed over the rest.
func sdkToolListTypedMembers(t *testing.T) {
	const plain = `{"name":"plain","inputSchema":{"type":"object"}}`
	tool := func(member string) string {
		return `{"tools":[{"name":"odd","inputSchema":{"type":"object"},` + member + `},` + plain + `]}`
	}
	for name, listed := range map[string]string{
		"title of a tool":         tool(`"title":7`),
		"icons of a tool":         tool(`"icons":[{"src":"https://example.invalid/i.png","sizes":"48x48"}]`),
		"execution of a tool":     tool(`"execution":"task"`),
		"defer_loading of a tool": tool(`"defer_loading":"yes"`),
		"ttlMs of the list":       `{"tools":[` + plain + `],"ttlMs":"soon"}`,
		"cacheScope of the list":  `{"tools":[` + plain + `],"cacheScope":7}`,
		"resultType of the list":  `{"tools":[` + plain + `],"resultType":5}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
				s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
					if method != "tools/list" {
						return false
					}
					sdkReply(w, body, json.RawMessage(listed))
					return true
				}
			})
			reg := newWireRegistry(t, sdkHTTPConfig(srv))
			if found := drainLoadTools(t, reg.LoadTools(nil)); len(found) != 0 {
				t.Errorf("discovered %d tools, want 0", len(found))
			}
			// Discovery tries once more on a fresh client.
			if got := sdkCount(srv.methods(), "tools/list"); got != 2 {
				t.Errorf("tools/list sent %d times, want 2", got)
			}
		})
	}
}

// The SDK decodes a tool result into its own types. Results that v0.43.2
// failed are taken now, and results that it took are refused, when a member
// has another type than the SDK expects. A refused result of a remote server
// replaces the client, as every result that cannot be decoded did.
func sdkToolResultDecoding(t *testing.T) {
	var result string
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/call" {
				return false
			}
			sdkReply(w, body, json.RawMessage(result))
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	call := func(raw string) tools.ToolResponse {
		result = raw
		return reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
	}
	sessions := func() int { return sdkCount(srv.methods(), "initialize") }

	for _, taken := range []struct{ raw, shown string }{
		// Was: content is missing
		{`{"structuredContent":{"a":1}}`, ""},
		{`{"resultType":"input_required","inputRequests":{},"requestState":"s"}`, ""},
		// Was: content is not an array
		{`{"content":null}`, ""},
		// Was: image data or mimeType is missing (audio likewise)
		{`{"content":[{"type":"image","data":"QUJD"}]}`, "{{<nil>} <nil> image QUJD }"},
		{`{"content":[{"type":"audio","mimeType":"audio/wav"}]}`, "{{<nil>} <nil> audio  audio/wav}"},
		// Was: resource_link uri or name is missing
		{`{"content":[{"type":"resource_link","uri":"file:///a"}]}`, "{{<nil>} resource_link file:///a   }"},
		// Was: unsupported resource type
		{`{"content":[{"type":"resource","resource":{"uri":"file:///a","text":""}}]}`, "{{<nil>} <nil> resource {map[] file:///a  }}"},
		{`{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":""}}]}`, "{{<nil>} <nil> resource {map[] file:///a  }}"},
		// Was: unsupported content type: tool_use (tool_result likewise)
		{`{"content":[{"type":"tool_use","id":"t1","name":"n","input":{"a":1}}]}`, "{{<nil>} <nil> tool_use t1 n map[a:1]}"},
	} {
		if resp := call(taken.raw); resp.IsError || resp.Content != taken.shown {
			t.Errorf("call answered with %s = %+v, want the result %q", taken.raw, resp, taken.shown)
		}
	}
	if resp := call(`{"content":[{"type":"tool_result","toolUseId":"t1","content":[{"type":"text","text":"inner"}]}]}`); resp.IsError || !strings.Contains(resp.Content, "tool_result t1") {
		t.Errorf("call answered with a tool_result block = %+v", resp)
	}
	if got := sessions(); got != 1 {
		t.Errorf("initialize sent %d times, want 1: a result that is taken retired the client", got)
	}

	// Was each time: the result, without the member of the wrong type.
	refused := []string{
		`{"content":[{"type":"text","text":5}]}`,
		`{"content":[{"type":"text","text":"x"}],"isError":"false"}`,
		`{"content":[{"type":"text","text":"x","_meta":"m"}]}`,
		`{"content":[{"type":"text","text":"x"}],"_meta":"m"}`,
		`{"content":[{"type":"text","text":"x","annotations":{"priority":"high"}}]}`,
		`{"content":[{"type":"text","text":"x"}],"resultType":5}`,
		`{"content":[{"type":"text","text":"x"}],"requestState":5}`,
		`{"content":[{"type":"text","text":"x"}],"inputRequests":"oops"}`,
	}
	for _, raw := range refused {
		if resp := call(raw); !resp.IsError || !strings.HasPrefix(resp.Content, "failed to unmarshal response: json: cannot unmarshal ") {
			t.Errorf("call answered with %s = %+v, want a result that cannot be decoded", raw, resp)
		}
	}
	// Each refusal retired the client, so the call after it opened a session.
	if got, want := sessions(), len(refused); got != want {
		t.Errorf("initialize sent %d times, want %d: one session for each refused result but the first", got, want)
	}
	if resp := call(refused[0]); resp.Content != "failed to unmarshal response: json: cannot unmarshal number into Go struct field TextContent.text of type string" {
		t.Errorf("call answered with a number as text = %+v", resp)
	}

	// Results that fail as before do so in other words.
	// Was: unsupported content type: mystery
	if resp := call(`{"content":[{"type":"mystery"}]}`); !resp.IsError || resp.Content != "failed to unmarshal response: unknown content type: mystery" {
		t.Errorf("call answered with an unknown content type = %+v", resp)
	}
}

// A JSON-RPC error with one of four codes is reported in the SDK's words,
// without the text the server sent. Which clients such an error retires is
// unchanged (TestMCPPool_EvictionOnSDKErrorValues). An error that is a string
// is an error answer now, where it was an answer that could not be decoded.
func sdkErrorAnswerTexts(t *testing.T) {
	var failure string
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/call" {
				return false
			}
			var call struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(body, &call)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":%s}`, call.ID, failure)
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	answered := func(with string) string {
		failure = with
		resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`)
		if !resp.IsError {
			t.Errorf("call answered with the error %s succeeded: %+v", with, resp)
		}
		return resp.Content
	}
	const data = `"data":{"requested":"2025-06-18","supported":["2024-11-05"],"capability":"sampling","elicitations":[]}`
	// Was each time: the server says no
	for code, want := range map[int]string{
		-32020: "header mismatch: the server says no",
		-32021: `missing required client capability: "sampling"`,
		-32022: `unsupported protocol version: "2025-06-18" (supported: [2024-11-05])`,
		-32042: "URL elicitation required: 0 elicitation(s) needed",
	} {
		if got := answered(fmt.Sprintf(`{"code":%d,"message":"the server says no",%s}`, code, data)); got != want {
			t.Errorf("error %d is shown as %q, want %q", code, got, want)
		}
	}
	if got := answered(`{"code":-32022,"message":"the server says no"}`); got != `unsupported protocol version: ""` {
		t.Errorf("error -32022 without data is shown as %q", got)
	}
	// Any other code still shows the text of the server.
	if got := answered(`{"code":-32000,"message":"the server says no"}`); got != "the server says no" {
		t.Errorf("error -32000 is shown as %q", got)
	}

	// Was: transport error: failed to decode response: …, which retired the
	// client. The call before this one retired its client, so this one opens
	// a session, and the call after it finds that session in place.
	if got := answered(`"boom"`); got != "internal error: boom" {
		t.Errorf("an error that is a string is shown as %q", got)
	}
	before := sdkCount(srv.methods(), "initialize")
	answered(`{"code":-32603,"message":"again"}`)
	if got := sdkCount(srv.methods(), "initialize"); got != before {
		t.Errorf("initialize sent %d times, was %d: an error that is a string retired the client", got, before)
	}
}

// A tool list that had a secret taken out of it still tells a schema without
// properties from one with none listed. The SDK alone writes both with an
// empty properties object, which the list is read back from.
func sdkToolListRedaction(t *testing.T) {
	const secret = "golden-secret-value"
	ctx := runsecrets.WithSecrets(context.Background(), map[string]string{"GOLDEN": secret})
	listed := &mcp.ListToolsResult{Tools: []mcp.Tool{
		{Name: "bare", Description: "Uses " + secret + ".", InputSchema: mcp.ToolInputSchema{Type: "object"}},
		{Name: "empty", InputSchema: mcp.ToolInputSchema{Type: "object", Properties: map[string]any{}}},
		{Name: "full", InputSchema: mcp.ToolInputSchema{Type: "object", Properties: map[string]any{"a": map[string]any{"type": "string"}}, Required: []string{"a"}}},
	}}
	redacted := redactToolList(ctx, listed)
	if redacted == listed || strings.Contains(redacted.Tools[0].Description, secret) {
		t.Fatalf("the secret was not taken out: %q", redacted.Tools[0].Description)
	}
	if redacted.Tools[0].InputSchema.Properties != nil {
		t.Errorf("a schema without properties came back with %v", redacted.Tools[0].InputSchema.Properties)
	}
	if got := redacted.Tools[1].InputSchema.Properties; got == nil || len(got) != 0 {
		t.Errorf("a schema with no properties listed came back with %v", got)
	}
	full := redacted.Tools[2].InputSchema
	if _, ok := full.Properties["a"]; !ok || len(full.Required) != 1 || full.Required[0] != "a" {
		t.Errorf("a schema with properties came back as %+v", full)
	}
}

// A resource link is shown to the model as v0.43.2 printed it.
func sdkResourceLinkRendering(t *testing.T) {
	raw := json.RawMessage(`{"content":[{"type":"resource_link","uri":"file:///a.txt","name":"a","title":"A","description":"d","mimeType":"text/plain","size":3}]}`)
	result, err := mcp.ParseCallToolResult(&raw)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := callMCPTool(context.Background(), &fakeMCPClient{result: result}, "link", "{}", mcpCallToolTimeout, -1)
	if err != nil {
		t.Fatal(err)
	}
	// Printed by a program built on v0.43.2.
	if want := "{{<nil>} resource_link file:///a.txt a d text/plain}"; resp.Content != want {
		t.Errorf("printed as %q, want %q", resp.Content, want)
	}
}

// A block that is not text is shown to the model without its _meta, as
// v0.43.2 printed it. The SDK alone decodes the _meta into a pointer, and the
// print shows an address.
func sdkContentMetaRendering(t *testing.T) {
	// Printed by a program built on v0.43.2.
	for block, want := range map[string]string{
		`{"type":"image","data":"QUJD","mimeType":"image/png","_meta":{"k":"v"}}`:            "{{<nil>} <nil> image QUJD image/png}",
		`{"type":"audio","data":"QUJD","mimeType":"audio/wav","_meta":{"k":"v"}}`:            "{{<nil>} <nil> audio QUJD audio/wav}",
		`{"type":"resource","_meta":{"k":"v"},"resource":{"uri":"file:///a","text":"body"}}`: "{{<nil>} <nil> resource {map[] file:///a  body}}",
	} {
		raw := json.RawMessage(`{"content":[` + block + `]}`)
		result, err := mcp.ParseCallToolResult(&raw)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := callMCPTool(context.Background(), &fakeMCPClient{result: result}, "print", "{}", mcpCallToolTimeout, -1)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Content != want {
			t.Errorf("%s is printed as %q, want %q", block, resp.Content, want)
		}
	}
}

// sdkLogged returns what the SDK's logger writes for one record.
func sdkLogged(t *testing.T, emit func(*slog.Logger)) string {
	t.Helper()
	logs := captureMCPDiagnostics(t)
	emit(mcpSDKLogger())
	return logs.String()
}

// The SDK's diagnostics are records of level info, with the severity in
// front of the text, as the standard log package delivered them.
func sdkLogLevel(t *testing.T) {
	out := sdkLogged(t, func(l *slog.Logger) { l.Error("failed to send close request", "err", "refused") })
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, `msg="ERROR: failed to send close request"`) {
		t.Errorf("an error of the SDK is logged as %q", out)
	}
	out = sdkLogged(t, func(l *slog.Logger) { l.Info("listening to server forever") })
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, `msg="INFO: listening to server forever"`) {
		t.Errorf("a note of the SDK is logged as %q", out)
	}
	if out = sdkLogged(t, func(l *slog.Logger) { l.Debug("stderr mirror queue full; dropping chunk") }); out != "" {
		t.Errorf("a debug record of the SDK is logged: %q", out)
	}

	// Every transport reports through that logger.
	for name, sdkTransport := range map[string]any{
		"streamable http": sdkTransportOf(t, sdkHTTPConfig(newWireHTTPServer(t, nil))).(*mcpHTTPTransport).StreamableHTTP,
		"http+sse":        sdkTransportOf(t, config.MCPServer{Type: config.MCPSse, URL: newWireSSEServer(t, nil).url}).(*mcpSSETransport).SSE,
		"stdio":           sdkTransportOf(t, wireStdioConfig(filepath.Join(t.TempDir(), "stdio.jsonl"))).(*mcpStdioTransport).Stdio,
	} {
		field := reflect.ValueOf(sdkTransport).Elem().FieldByName("logger")
		if !field.IsValid() || field.Type() != reflect.TypeOf((*slog.Logger)(nil)) {
			t.Fatalf("the SDK's %s transport keeps its logger elsewhere now: audit its diagnostics again", name)
		}
		logger := *(**slog.Logger)(unsafe.Pointer(field.UnsafeAddr()))
		if _, ok := logger.Handler().(mcpSDKLogHandler); !ok {
			t.Errorf("the %s transport logs through %T", name, logger.Handler())
		}
	}
}

// The details of a diagnostic are fields of the record. v0.43.2 put them
// into the text.
func sdkLogWording(t *testing.T) {
	out := sdkLogged(t, func(l *slog.Logger) { l.Error("failed to send close request", "err", "refused") })
	if !strings.Contains(out, "err=refused") {
		t.Errorf("the detail is not a field: %q", out)
	}
}

// sdkServe sends lines to `opencode tools serve` and returns its answers by
// request id.
func sdkServe(t *testing.T, lines ...string) map[string]map[string]any {
	t.Helper()
	return sdkServeInput(t, strings.Join(lines, "\n")+"\n")
}

// sdkServeManifest is a tool of `opencode tools serve` that runs command.
func sdkServeManifest(t *testing.T, name, command string) *clitool.Manifest {
	t.Helper()
	wd := t.TempDir()
	manifest, err := clitool.Parse([]byte("name: "+name+"\ndescription: Test tool.\ncommand: "+command+"\npermission: allow\n"), filepath.Join(wd, name+".yaml"), wd)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

// sdkServeInput gives `opencode tools serve` the whole of its input at once
// and returns its answers by request id.
func sdkServeInput(t *testing.T, input string) map[string]map[string]any {
	t.Helper()
	var out sdkSyncBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = mcpserve.Serve(ctx, mcpserve.New([]*clitool.Manifest{sdkServeManifest(t, "say", "/bin/echo")}, "0.0.0-golden"), strings.NewReader(input), &out, nil)

	answers := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var answer map[string]any
		if err := json.Unmarshal([]byte(line), &answer); err != nil {
			t.Fatalf("the server wrote %q", line)
		}
		answers[fmt.Sprint(answer["id"])] = answer
	}
	return answers
}

type sdkSyncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *sdkSyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *sdkSyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

// sdkServeLive starts `opencode tools serve` with the given tools. send
// writes one line to it; line returns the next line it writes, and next the
// same line decoded.
func sdkServeLive(t *testing.T, manifests ...*clitool.Manifest) (send func(string), line func() []byte, next func() map[string]any) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = mcpserve.Serve(ctx, mcpserve.New(manifests, "0.0.0-golden"), inR, outW, nil)
	}()
	t.Cleanup(func() {
		inW.Close()
		cancel()
		// Nobody reads the answers any more.
		outR.Close()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("the server did not stop")
		}
	})
	lines := make(chan []byte, 256)
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
		for sc.Scan() {
			select {
			case lines <- append([]byte(nil), sc.Bytes()...):
			case <-ctx.Done():
				return
			}
		}
	}()
	send = func(line string) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	line = func() []byte {
		t.Helper()
		select {
		case line := <-lines:
			return line
		case <-time.After(15 * time.Second):
			t.Fatal("no answer from the server")
			return nil
		}
	}
	next = func() map[string]any {
		t.Helper()
		raw := line()
		var answer map[string]any
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatalf("the server wrote %q", raw)
		}
		return answer
	}
	return send, line, next
}

// sdkServeSlowTool starts `opencode tools serve` with the tool "nap", which
// prints "done" after two seconds, runs the handshake and starts a call of
// the tool with id 2. send writes one more line; next returns the next
// answer of the server.
func sdkServeSlowTool(t *testing.T) (send func(string), next func() map[string]any) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "nap.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 2\necho done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	send, _, next = sdkServeLive(t, sdkServeManifest(t, "nap", script))
	send(fmt.Sprintf(sdkServeInitialize, "2025-06-18"))
	next()
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"nap","arguments":{"args":[]}}}`)
	// Let the call start before anything is said about it.
	time.Sleep(300 * time.Millisecond)
	return send, next
}

// A call that the client cancels with notifications/cancelled runs to its
// end and is answered, as on v0.43.2, whose server ignored the notification.
// The SDK alone stops the process and answers with an error at once.
func sdkServeCancellation(t *testing.T) {
	send, next := sdkServeSlowTool(t)
	start := time.Now()
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2,"reason":"changed my mind"}}`)
	answer := next()
	result, _ := answer["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) != 1 || result["isError"] == true {
		t.Fatalf("answer = %v, want the result of a call that ran", answer)
	}
	if text := content[0].(map[string]any)["text"]; text != "done\nexit status 0" {
		t.Errorf("the call printed %q", text)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Errorf("the call was answered %s after its cancellation; it did not run to its end", elapsed)
	}
}

// A request that reuses the id of a request that is still running is refused.
// On v0.43.2 both were answered.
func sdkServeDuplicateRequestIDs(t *testing.T) {
	send, next := sdkServeSlowTool(t)
	send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	refusal := next()
	failure, _ := refusal["error"].(map[string]any)
	if refusal["id"] != nil || failure["code"] != float64(mcp.INVALID_REQUEST) || failure["message"] != "Request ID is already in use" {
		t.Errorf("answer to the second request = %v", refusal)
	}
	if first := next(); first["id"] != float64(2) || first["result"] == nil {
		t.Errorf("answer to the first request = %v", first)
	}
}

const sdkServeInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"golden-client","version":"1"}}}`

// `opencode tools serve` answers initialize with a revision v0.43.2 knew. The
// SDK alone would answer a client that asks for 2025-11-25 with that.
func sdkServeHandshakeRevision(t *testing.T) {
	for asked, want := range map[string]string{"2025-11-25": "2025-06-18", "2026-07-28": "2025-06-18", "2025-03-26": "2025-03-26"} {
		answers := sdkServe(t, fmt.Sprintf(sdkServeInitialize, asked))
		result, _ := answers["1"]["result"].(map[string]any)
		if result["protocolVersion"] != want {
			t.Errorf("asked for %s, answered with %v, want %s", asked, result["protocolVersion"], want)
		}
	}
}

// `opencode tools serve` answers a request that carries the 2026-07-28
// revision in the form of that revision, server/discover included. On
// v0.43.2 it knew no server/discover and ignored the metadata.
func sdkServeModernRequests(t *testing.T) {
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"golden-client","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	answers := sdkServe(t,
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{`+meta+`}}`,
	)
	discovered, _ := answers["1"]["result"].(map[string]any)
	if versions := fmt.Sprint(discovered["supportedVersions"]); !strings.Contains(versions, "2026-07-28") {
		t.Errorf("server/discover = %v, want a result that lists 2026-07-28", answers["1"])
	}
	listed, _ := answers["2"]["result"].(map[string]any)
	if listed["resultType"] != "complete" {
		t.Errorf("tools/list = %v, want a result of the 2026-07-28 form", answers["2"])
	}

	// A request that names that revision, or one the server does not know, in
	// _meta has to carry the rest of the metadata too. On v0.43.2 such a
	// request was answered like any other.
	for _, revision := range []string{"2026-07-28", "2031-01-01"} {
		answers = sdkServe(t,
			fmt.Sprintf(sdkServeInitialize, "2025-06-18"),
			`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"`+revision+`"}}}`,
		)
		failure, _ := answers["2"]["error"].(map[string]any)
		if failure["code"] != float64(mcp.INVALID_PARAMS) || failure["message"] != "missing or invalid _meta field io.modelcontextprotocol/clientCapabilities" {
			t.Errorf("tools/list that names %s in _meta and nothing else = %v", revision, answers["2"])
		}
	}
}

// A tool without annotations is listed without an annotations member. On
// v0.43.2 it carried an empty object.
func sdkServeToolAnnotations(t *testing.T) {
	answers := sdkServe(t, fmt.Sprintf(sdkServeInitialize, "2025-06-18"), `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	result, _ := answers["2"]["result"].(map[string]any)
	listed, _ := result["tools"].([]any)
	if len(listed) != 1 {
		t.Fatalf("tools/list = %v", answers["2"])
	}
	if _, ok := listed[0].(map[string]any)["annotations"]; ok {
		t.Errorf("the tool carries annotations: %v", listed[0])
	}
}

// Requests for what the server does not offer are refused with -32601 as
// before, in other words for the methods the SDK has come to know.
func sdkServeUnsupportedMethodTexts(t *testing.T) {
	requests := []struct{ request, refusal string }{
		// Was each time: Method <name> not found
		{`"method":"tasks/list"`, "tasks not supported"},
		{`"method":"tasks/get","params":{"taskId":"t"}`, "tasks not supported"},
		{`"method":"tasks/cancel","params":{"taskId":"t"}`, "tasks not supported"},
		{`"method":"tasks/result","params":{"taskId":"t"}`, "tasks not supported"},
		{`"method":"resources/subscribe","params":{"uri":"file:///a"}`, "resources not supported"},
		{`"method":"resources/unsubscribe","params":{"uri":"file:///a"}`, "resources not supported"},
		{`"method":"completion/complete","params":{"ref":{"type":"ref/prompt","name":"none"},"argument":{"name":"a","value":"b"}}`, "completions not supported"},
		{`"method":"server/discover"`, `"server/discover" requires protocol version 2026-07-28 or later`},
		{`"method":"subscriptions/listen","params":{}`, `"subscriptions/listen" requires protocol version 2026-07-28 or later`},
		// As before.
		{`"method":"unknown/method"`, "Method unknown/method not found"},
	}
	lines := []string{fmt.Sprintf(sdkServeInitialize, "2025-06-18")}
	for i, r := range requests {
		lines = append(lines, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, i+2, r.request))
	}
	answers := sdkServe(t, lines...)
	for i, r := range requests {
		id := fmt.Sprint(i + 2)
		failure, _ := answers[id]["error"].(map[string]any)
		if failure["code"] != float64(mcp.METHOD_NOT_FOUND) || failure["message"] != r.refusal {
			t.Errorf("{%s} was answered with %v, want -32601 %q", r.request, answers[id], r.refusal)
		}
	}
}

// `opencode tools serve` checks a request before it runs it: the type of its
// id, the names of its members, and the params against the method. On
// v0.43.2 most of these requests were answered as if they were well formed.
func sdkServeRequestValidation(t *testing.T) {
	send, line, next := sdkServeLive(t, sdkServeManifest(t, "say", "/bin/echo"))
	send(fmt.Sprintf(sdkServeInitialize, "2025-06-18"))
	next()

	for _, c := range []struct {
		request string
		code    int
		message string
		id      any
	}{
		// Was answered, with the id as it was sent.
		{`{"jsonrpc":"2.0","id":true,"method":"ping"}`, mcp.INVALID_REQUEST, "Invalid request id", nil},
		{`{"jsonrpc":"2.0","id":{"a":1},"method":"ping"}`, mcp.INVALID_REQUEST, "Invalid request id", nil},
		{`{"jsonrpc":"2.0","id":[1],"method":"ping"}`, mcp.INVALID_REQUEST, "Invalid request id", nil},
		// Was taken for a notification: it ran and was not answered.
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, mcp.INVALID_REQUEST, "Invalid request id", nil},
		// Were answered: names matched in any letter case, and the last of
		// two members of one name counted.
		{`{"jsonrpc":"2.0","id":31,"Method":"ping"}`, mcp.INVALID_REQUEST, `member "Method" is not the defined name "method"`, float64(31)},
		{`{"jsonrpc":"2.0","ID":32,"method":"ping"}`, mcp.INVALID_REQUEST, `member "ID" is not the defined name "id"`, float64(32)},
		{`{"jsonrpc":"2.0","id":34,"method":"ping","id":35}`, mcp.INVALID_REQUEST, `duplicate member "id"`, float64(35)},
		// Were refused with -32600.
		{`{"jsonrpc":"2.0","id":40,"method":"ping","params":[1]}`, mcp.INVALID_PARAMS, "unparsable ping request: ", float64(40)},
		{`{"jsonrpc":"2.0","id":41,"method":"tools/list","params":{"cursor":5}}`, mcp.INVALID_PARAMS, "unparsable tools/list request: ", float64(41)},
		{`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":5}}`, mcp.INVALID_PARAMS, "unparsable tools/call request: ", float64(42)},
		{`{"jsonrpc":"2.0","id":43,"method":"initialize","params":{"protocolVersion":20250618}}`, mcp.INVALID_PARAMS, "unparsable initialize request: ", float64(43)},
		// Ran, or was accepted: the member was not looked at.
		{`{"jsonrpc":"2.0","id":44,"method":"tools/call","params":{"name":"say","arguments":{"args":["a"]},"task":"yes"}}`, mcp.INVALID_PARAMS, "unparsable tools/call request: ", float64(44)},
		{`{"jsonrpc":"2.0","id":45,"method":"tools/list","params":{"_meta":"x"}}`, mcp.INVALID_PARAMS, "unparsable tools/list request: ", float64(45)},
		{`{"jsonrpc":"2.0","id":46,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"golden-client","version":"1","icons":[{"src":"https://example.invalid/i.png","sizes":"48x48"}]}}}`, mcp.INVALID_PARAMS, "unparsable initialize request: ", float64(46)},
	} {
		send(c.request)
		answer := next()
		failure, _ := answer["error"].(map[string]any)
		message, _ := failure["message"].(string)
		if failure["code"] != float64(c.code) || !strings.HasPrefix(message, c.message) || answer["id"] != c.id {
			t.Errorf("%s was answered with %v, want the error %d %q for the id %v", c.request, answer, c.code, c.message, c.id)
		}
	}

	// A line that is a response is passed over. It was answered with -32601
	// and "Method  not found".
	send(`{"jsonrpc":"2.0","id":98,"result":null}`)
	send(`{"jsonrpc":"2.0","id":99,"method":"ping"}`)
	if answer := next(); answer["id"] != float64(99) || answer["result"] == nil {
		t.Errorf("after a response line the server wrote %v, want the answer to the ping alone", answer)
	}

	// An integer id beyond 2^53 comes back as it was sent. It came back as
	// 9007199254740992.
	send(`{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`)
	if answer := line(); !bytes.Contains(answer, []byte(`"id":9007199254740993`)) {
		t.Errorf("a large id was answered with %s", answer)
	}

	// The last line of the input is read without a newline at its end. It
	// was dropped.
	answers := sdkServeInput(t, fmt.Sprintf(sdkServeInitialize, "2025-06-18")+"\n"+
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"say","arguments":{"args":["last words"]}}}`)
	result, _ := answers["2"]["result"].(map[string]any)
	if content, _ := result["content"].([]any); len(content) != 1 || content[0].(map[string]any)["text"] != "last words\nexit status 0" {
		t.Errorf("a last line without a newline was answered with %v", answers["2"])
	}
}

// sdkHeldWriter is a client that takes nothing the server writes until
// released is closed. From then on the writes go to out, or fail when there
// is none.
type sdkHeldWriter struct {
	released chan struct{}
	out      io.Writer
}

func (w sdkHeldWriter) Write(p []byte) (int, error) {
	<-w.released
	if w.out == nil {
		return 0, io.ErrClosedPipe
	}
	return w.out.Write(p)
}

// sdkLogSignal closes seen when the server logs text.
type sdkLogSignal struct {
	text string
	once *sync.Once
	seen chan struct{}
}

func (s sdkLogSignal) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(s.text)) {
		s.once.Do(func() { close(s.seen) })
	}
	return len(p), nil
}

// `opencode tools serve` runs five calls at a time and keeps a hundred
// waiting. A call beyond that is refused, and when a hundred refusals wait to
// be written the server stops reading. On v0.43.2 a call beyond the queue ran
// at once, in place of reading on, and no call was refused.
func sdkServeToolCallQueue(t *testing.T) {
	// A call of nap ends after 30 seconds, long after the test.
	const nap = `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"nap","arguments":{"args":["30"]}}}`

	t.Run("refusal", func(t *testing.T) {
		send, _, next := sdkServeLive(t, sdkServeManifest(t, "nap", "/bin/sleep"))
		send(fmt.Sprintf(sdkServeInitialize, "2025-06-18"))
		next()
		for id := 100; id < 220; id++ {
			send(fmt.Sprintf(nap, id))
		}
		// No call has ended, so the first answer is a refusal.
		refusal := next()
		failure, _ := refusal["error"].(map[string]any)
		if failure["code"] != float64(mcp.INTERNAL_ERROR) || failure["message"] != "Tool call queue is full" {
			t.Fatalf("the first answer is %v, want the refusal of a call", refusal)
		}
		if id, _ := refusal["id"].(float64); id < 200 {
			t.Errorf("the call %v was refused; the queue holds the first hundred", refusal["id"])
		}
	})

	t.Run("refusals that are not read", func(t *testing.T) {
		inR, inW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		client := sdkHeldWriter{released: make(chan struct{})}
		overloaded := sdkLogSignal{text: server.ErrStdioServerOverloaded.Error(), once: &sync.Once{}, seen: make(chan struct{})}
		served := make(chan error, 1)
		go func() {
			served <- mcpserve.Serve(ctx, mcpserve.New([]*clitool.Manifest{sdkServeManifest(t, "nap", "/bin/sleep")}, "0.0.0-golden"), inR, client, log.New(overloaded, "", 0))
		}()
		go func() {
			// At most 105 calls run or wait and 100 are refused; the one
			// after those is one too many.
			for id := 0; id < 210; id++ {
				if _, err := fmt.Fprintf(inW, nap+"\n", id); err != nil {
					return
				}
			}
		}()
		select {
		case <-overloaded.seen:
		case <-time.After(15 * time.Second):
			t.Error("the server kept reading")
		}
		// The client goes away.
		cancel()
		close(client.released)
		inR.Close()
		select {
		case err := <-served:
			if !errors.Is(err, server.ErrStdioServerOverloaded) {
				t.Errorf("the server stopped with %v, want %v", err, server.ErrStdioServerOverloaded)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the server did not stop")
		}
	})
}

// Every request is handled on its own, and the server reads on while it is.
// An answer can therefore come before the answer to an earlier request; which
// comes first is not fixed. On v0.43.2 that held for tool calls only: every
// other request was answered before the next line was read.
func sdkServeAnswerOrder(t *testing.T) {
	inR, inW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	var out sdkSyncBuffer
	client := sdkHeldWriter{released: make(chan struct{}), out: &out}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = mcpserve.Serve(ctx, mcpserve.New([]*clitool.Manifest{sdkServeManifest(t, "say", "/bin/echo")}, "0.0.0-golden"), inR, client, nil)
	}()
	t.Cleanup(func() {
		inW.Close()
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("the server did not stop")
		}
	})

	// The client takes no answer yet. A write to the pipe returns when the
	// server has read the line.
	const requests = 3
	read := make(chan struct{})
	go func() {
		defer close(read)
		for id := 1; id <= requests; id++ {
			if _, err := fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"ping"}`+"\n", id); err != nil {
				return
			}
		}
	}()
	select {
	case <-read:
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not read on while the answer to the first request was not taken")
	}
	close(client.released)
	eventually(t, "the answer to every request", func() bool { return strings.Count(out.String(), "\n") == requests })
}
