package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
		"tool-schema-decoding":            sdkToolSchemaDecoding,
		"tool-result-decoding":            sdkToolResultDecoding,
		"tool-list-redaction":             sdkToolListRedaction,
		"resource-link-rendering":         sdkResourceLinkRendering,
		"sdk-log-level":                   sdkLogLevel,
		"sdk-log-wording":                 sdkLogWording,
		"serve-handshake-revision":        sdkServeHandshakeRevision,
		"serve-cancellation":              sdkServeCancellation,
		"serve-duplicate-request-ids":     sdkServeDuplicateRequestIDs,
		"serve-requests-of-2026-07-28":    sdkServeModernRequests,
		"serve-tool-annotations":          sdkServeToolAnnotations,
		"serve-unsupported-method-texts":  sdkServeUnsupportedMethodTexts,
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
// where the status says enough. All of them still retire the client.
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
// the last line was kept and the answer was lost. A stream that ends before
// the answer fails the call in other words.
func sdkEventStreamParsing(t *testing.T) {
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
			answer := sdkResult(body, map[string]any{"content": []any{map[string]any{"type": "text", "text": "joined"}}})
			half := bytes.IndexByte(answer, ',') + 1
			fmt.Fprintf(w, "event: message\ndata: %s\ndata: %s\n\n", answer[:half], answer[half:])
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
}

// sdkSlowDeadlineEnv makes sdkSSEResponseDeadline wait out the 60 seconds
// the SDK would allow an answer over HTTP+SSE.
const sdkSlowDeadlineEnv = "OPENCODE_MCP_SDK_DEADLINE_TEST"

// An answer over HTTP+SSE may take as long as the call timeout allows. The
// SDK alone gives up after 60 seconds.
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
	if _, ok := found["golden_nullable"]; !ok {
		t.Errorf("the tool with an array type is not listed: %v", found)
	}
	x, _ := found["golden_refs"].Parameters["x"].(map[string]any)
	if x["$ref"] != "#/$defs/X" {
		t.Errorf("reference = %v, want #/$defs/X", x["$ref"])
	}
}

// A result without a content array is taken when it has structured content,
// and so is a content of null. v0.43.2 failed the call with "content is
// missing" or "content is not an array", which also retired the client of a
// remote server. A content block of an unknown type fails in other words.
func sdkToolResultDecoding(t *testing.T) {
	var result any
	srv := newWireHTTPServer(t, func(s *wireHTTPServer) {
		s.intercept = func(w http.ResponseWriter, _ *http.Request, method string, body []byte) bool {
			if method != "tools/call" {
				return false
			}
			sdkReply(w, body, result)
			return true
		}
	})
	reg := newWireRegistry(t, sdkHTTPConfig(srv))
	for _, accepted := range []any{
		map[string]any{"structuredContent": map[string]any{"a": 1}},
		map[string]any{"content": nil},
	} {
		result = accepted
		if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); resp.IsError || resp.Content != "" {
			t.Errorf("call answered with %v = %+v, want an empty result", accepted, resp)
		}
	}
	if got := sdkCount(srv.methods(), "initialize"); got != 1 {
		t.Errorf("initialize sent %d times, want 1: the client was retired", got)
	}
	result = map[string]any{"content": []any{map[string]any{"type": "mystery"}}}
	// Was: unsupported content type: mystery
	if resp := reg.CallTool(context.Background(), "golden", "echo", `{"text":"hi"}`); !resp.IsError || resp.Content != "failed to unmarshal response: unknown content type: mystery" {
		t.Errorf("call answered with an unknown content type = %+v", resp)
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

	// Every transport reports through that logger. One server at a time:
	// each registry replaces the entry "golden".
	transportOf := func(m config.MCPServer) transport.Interface {
		return sdkAcquire(t, newWireRegistry(t, m)).client.(*mcpSDKClient).GetTransport()
	}
	for name, sdkTransport := range map[string]any{
		"streamable http": transportOf(sdkHTTPConfig(newWireHTTPServer(t, nil))).(*mcpHTTPTransport).StreamableHTTP,
		"http+sse":        transportOf(config.MCPServer{Type: config.MCPSse, URL: newWireSSEServer(t, nil).url}).(*mcpSSETransport).SSE,
		"stdio":           transportOf(wireStdioConfig(filepath.Join(t.TempDir(), "stdio.jsonl"))).(*mcpStdioTransport).Stdio,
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
	wd := t.TempDir()
	manifest, err := clitool.Parse([]byte("name: say\ndescription: Echo wrapper.\ncommand: /bin/echo\npermission: allow\n"), filepath.Join(wd, "say.yaml"), wd)
	if err != nil {
		t.Fatal(err)
	}
	var out sdkSyncBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	_ = mcpserve.Serve(ctx, mcpserve.New([]*clitool.Manifest{manifest}, "0.0.0-golden"), in, &out, nil)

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

// sdkServeSlowTool starts `opencode tools serve` with the tool "nap", which
// prints "done" after two seconds, runs the handshake and starts a call of
// the tool with id 2. send writes one more line; next returns the next
// answer of the server.
func sdkServeSlowTool(t *testing.T) (send func(string), next func() map[string]any) {
	t.Helper()
	wd := t.TempDir()
	script := filepath.Join(wd, "nap.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 2\necho done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest, err := clitool.Parse([]byte("name: nap\ndescription: Sleeps.\ncommand: "+script+"\npermission: allow\n"), filepath.Join(wd, "nap.yaml"), wd)
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = mcpserve.Serve(ctx, mcpserve.New([]*clitool.Manifest{manifest}, "0.0.0-golden"), inR, outW, nil)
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
	lines := make(chan []byte, 8)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			lines <- append([]byte(nil), sc.Bytes()...)
		}
	}()
	send = func(line string) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	next = func() map[string]any {
		t.Helper()
		select {
		case line := <-lines:
			var answer map[string]any
			if err := json.Unmarshal(line, &answer); err != nil {
				t.Fatalf("the server wrote %q", line)
			}
			return answer
		case <-time.After(15 * time.Second):
			t.Fatal("no answer from the server")
			return nil
		}
	}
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
// before, in other words for two methods.
func sdkServeUnsupportedMethodTexts(t *testing.T) {
	answers := sdkServe(t,
		fmt.Sprintf(sdkServeInitialize, "2025-06-18"),
		`{"jsonrpc":"2.0","id":2,"method":"tasks/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"completion/complete","params":{"ref":{"type":"ref/prompt","name":"none"},"argument":{"name":"a","value":"b"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"server/discover"}`,
	)
	for id, want := range map[string]string{
		"2": "tasks not supported",                                             // was: Method tasks/list not found
		"3": "completions not supported",                                       // was: Method completion/complete not found
		"4": `"server/discover" requires protocol version 2026-07-28 or later`, // was: Method server/discover not found
	} {
		failure, _ := answers[id]["error"].(map[string]any)
		if failure["code"] != float64(mcp.METHOD_NOT_FOUND) || failure["message"] != want {
			t.Errorf("answer %s = %v, want -32601 %q", id, answers[id], want)
		}
	}
}
