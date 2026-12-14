package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/server"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/tools"
)

// The bridge peer of the calling turn reaches a server that declares a
// peerHeader, and only such a server; a static value under that name never
// survives.
func TestResolvePeerHeader(t *testing.T) {
	t.Parallel()
	peer := tools.Peer{Channel: "external", Identity: "default", PeerID: "app1:d1:c1"}
	withPeer := tools.WithPeer(context.Background(), peer)
	tests := []struct {
		name     string
		ctx      context.Context
		header   string
		static   map[string]string
		want     map[string]string
		wantSame bool
	}{
		{
			name: "no header configured", ctx: withPeer, header: "",
			static: map[string]string{"X-Env": "dev"}, want: map[string]string{"X-Env": "dev"}, wantSame: true,
		},
		{
			name: "no peer on the context", ctx: context.Background(), header: "X-Peer-Id",
			static: map[string]string{"X-Env": "dev"}, want: map[string]string{"X-Env": "dev"}, wantSame: true,
		},
		{
			name: "peer layered under the configured name", ctx: withPeer, header: "X-Peer-Id",
			static: map[string]string{"X-Env": "dev"}, want: map[string]string{"X-Env": "dev", "X-Peer-Id": "app1:d1:c1"},
		},
		{
			name: "a static value under any letter case is replaced", ctx: withPeer, header: "X-Peer-Id",
			static: map[string]string{"x-peer-id": "forged"}, want: map[string]string{"X-Peer-Id": "app1:d1:c1"},
		},
		{
			// net/http would refuse the value and fail the call.
			name:   "a peer id net/http cannot send is omitted, static value too",
			ctx:    tools.WithPeer(context.Background(), tools.Peer{Channel: "external", Identity: "default", PeerID: "app1:d1\r\nX-Evil: 1"}),
			header: "X-Peer-Id",
			static: map[string]string{"X-Env": "dev", "x-peer-id": "forged"}, want: map[string]string{"X-Env": "dev"},
		},
		{
			name:   "a tab is a valid header value",
			ctx:    tools.WithPeer(context.Background(), tools.Peer{Channel: "external", Identity: "default", PeerID: "app1\tc1"}),
			header: "X-Peer-Id",
			static: nil, want: map[string]string{"X-Peer-Id": "app1\tc1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			before := map[string]string{}
			for k, v := range tt.static {
				before[k] = v
			}
			got := resolvePeerHeader(tt.ctx, tt.header, tt.static)
			if len(got) != len(tt.want) {
				t.Fatalf("headers = %v, want %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("headers[%q] = %q, want %q", k, got[k], v)
				}
			}
			if len(tt.static) != len(before) {
				t.Fatalf("static map mutated: %v", tt.static)
			}
			for k, v := range before {
				if tt.static[k] != v {
					t.Errorf("static map mutated at %q: %q", k, tt.static[k])
				}
			}
			if tt.wantSame && len(tt.static) > 0 {
				got["probe"] = "x"
				_, shared := tt.static["probe"]
				delete(got, "probe")
				if !shared {
					t.Error("expected the static map itself back")
				}
			}
		})
	}
}

// End to end against a stub MCP server: a client started under a bridge
// turn's context sends the peer id in the configured header.
func TestPeerHeaderReachesTheServer(t *testing.T) {
	mcpSrv := server.NewMCPServer("peer-header-test", "0.0.1")
	h := server.NewStreamableHTTPServer(mcpSrv)
	var mu sync.Mutex
	seen := make(map[string]string)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Header.Get("X-Author")] = r.Header.Get("X-Peer-Id")
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	if config.Get() == nil {
		if _, err := config.Load(t.TempDir(), false); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
	}
	cfg := config.Get()
	old := cfg.MCPServers
	cfg.MCPServers = map[string]config.MCPServer{
		"scoped": {Type: config.MCPHttp, URL: ts.URL, PeerHeader: "X-Peer-Id", PeerAuthorHeader: "X-Author", Headers: map[string]string{"x-author": "forged"}},
	}
	t.Cleanup(func() { cfg.MCPServers = old })

	reg := NewMCPRegistry(context.Background(), nil, nil).(*mcpRegistry)
	t.Cleanup(func() { reg.Shutdown(context.Background()) })
	ctx := tools.WithPeer(context.Background(), tools.Peer{Channel: "external", Identity: "default", PeerID: "app1:d1:c1"})
	for _, author := range []string{"U1", "U2", ""} {
		conn, err := reg.pool.acquire(tools.WithPeerAuthor(ctx, author), "scoped", cfg.MCPServers["scoped"])
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		reg.pool.release(conn, false)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen["U1"] != "app1:d1:c1" || seen["U2"] != "app1:d1:c1" || seen[""] != "app1:d1:c1" {
		t.Fatalf("server saw author to peer mapping %q, want two authors and an anonymous call on the same peer", seen)
	}
}

// The author of the turn's inbound message reaches a server that declares a
// peerAuthorHeader; a static value under that name never survives, with or
// without an author on the turn.
func TestResolvePeerAuthorHeader(t *testing.T) {
	t.Parallel()
	withAuthor := tools.WithPeerAuthor(context.Background(), "U0123ABC")
	tests := []struct {
		name   string
		ctx    context.Context
		header string
		static map[string]string
		want   map[string]string
	}{
		{name: "no header configured", ctx: withAuthor, static: map[string]string{"X-Env": "dev"}, want: map[string]string{"X-Env": "dev"}},
		{name: "author layered under the configured name", ctx: withAuthor, header: "X-Peer-Author-Id",
			static: map[string]string{"X-Env": "dev"}, want: map[string]string{"X-Env": "dev", "X-Peer-Author-Id": "U0123ABC"}},
		{name: "a static value under any letter case is replaced", ctx: withAuthor, header: "X-Peer-Author-Id",
			static: map[string]string{"x-peer-author-id": "forged"}, want: map[string]string{"X-Peer-Author-Id": "U0123ABC"}},
		{name: "no author on the turn drops the static value", ctx: context.Background(), header: "X-Peer-Author-Id",
			static: map[string]string{"X-Env": "dev", "x-peer-author-id": "forged"}, want: map[string]string{"X-Env": "dev"}},
		{name: "an author id net/http cannot send is omitted", ctx: tools.WithPeerAuthor(context.Background(), "U1\r\nX-Evil: 1"), header: "X-Peer-Author-Id",
			static: map[string]string{"x-peer-author-id": "forged"}, want: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			size := len(tt.static)
			got := resolvePeerAuthorHeader(tt.ctx, tt.header, tt.static)
			if len(got) != len(tt.want) {
				t.Fatalf("headers = %v, want %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("headers[%q] = %q, want %q", k, got[k], v)
				}
			}
			if len(tt.static) != size {
				t.Fatalf("static map mutated: %v", tt.static)
			}
		})
	}
}
