package agent

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/llm/agent/runsecrets"

	"github.com/mark3labs/mcp-go/mcp"
)

// Signal when awaitCacheEntry starts waiting, after the fetch has started.
type discoveryWaitContext struct {
	context.Context
	armed   atomic.Bool
	waiting chan struct{}
}

func (c *discoveryWaitContext) Done() <-chan struct{} {
	if c.armed.CompareAndSwap(true, false) {
		close(c.waiting)
	}
	return c.Context.Done()
}

func TestDiscoveryWaiterCannotSwitchRuns(t *testing.T) {
	resetRunSecrets(t)
	gate, entered := make(chan struct{}), make(chan struct{})
	f := &headerFactory{mk: func(n int) *gatedClient {
		if n == 1 {
			return &gatedClient{gate: gate, entered: entered, tools: []mcp.Tool{mcp.NewTool("from_A")}}
		}
		return &gatedClient{tools: []mcp.Tool{mcp.NewTool("from_B")}}
	}}
	reg, m := newHeaderFactoryRegistry(t, f)
	event := &discoveryWaitContext{Context: reg.baseCtx, waiting: make(chan struct{})}
	reg.baseCtx = event
	reg.SetDiscoverySecrets("run-A", map[string]string{"KEY": "synthetic-A"})
	first := make(chan int, 1)
	go func() { first <- len(reg.getTools("svc", m)) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("fetch did not start")
	}
	event.armed.Store(true)
	waiter := make(chan string, 1)
	go func() {
		got := reg.getTools("svc", m)
		if len(got) > 0 {
			waiter <- got[0].Info().Name
			return
		}
		waiter <- ""
	}()
	select {
	case <-event.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("old waiter did not attach")
	}
	reg.SetDiscoverySecrets("run-B", map[string]string{"KEY": "synthetic-B"})
	if got := reg.getTools("svc", m); len(got) != 1 || got[0].Info().Name != "svc_from_B" {
		t.Fatal("B did not get B's tools")
	}
	cached, ok := reg.mcpTools.Load("svc")
	if !ok {
		t.Fatal("replacement fetch was not cached")
	}
	close(gate)
	if n := <-first; n != 0 {
		t.Errorf("old fetch owner got %d tools", n)
	}
	if got := <-waiter; got != "" {
		t.Errorf("old waiter received %q from new generation", got)
	}
	if cur, _ := reg.mcpTools.Load("svc"); cur != cached {
		t.Errorf("old waiter evicted B's successful cache entry")
	}
}

func TestCancelledRunCannotReopenClient(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(n int) *gatedClient { return &gatedClient{result: textResult("ok")} }}
	reg, _ := newHeaderFactoryRegistry(t, f)
	secrets := map[string]string{"KEY": "synthetic-A"}
	reg.SetDiscoverySecrets("run-A", secrets)
	ctx, cancel := context.WithCancel(runsecrets.WithSecrets(context.Background(), secrets))
	defer cancel()
	if r := reg.CallTool(ctx, "svc", "echo", "{}"); r.IsError {
		t.Fatal("first call failed")
	}
	cancel()
	reg.ClearDiscoverySecrets("run-A")
	reg.SetDiscoverySecrets("run-B", nil)
	if !reg.CallTool(ctx, "svc", "echo", "{}").IsError {
		t.Error("cancelled call succeeded")
	}
	reg.pool.mu.Lock()
	defer reg.pool.mu.Unlock()
	if n := len(reg.pool.conns); n != 0 {
		t.Errorf("stale caller reinserted %d clients after cancellation and generation change", n)
	}
}

// A discovery already scheduled by an earlier call can run in the handoff
// between these two setters. It must not publish the old authorization's tools.
func TestDiscoveryAuthChangeInvalidatesIntermediateEntry(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(n int) *gatedClient { return &gatedClient{tools: echoTool} }}
	reg, m := newHeaderFactoryRegistry(t, f)
	reg.SetDiscoverySecrets("run-A", nil)
	reg.SetDiscoveryAuth(map[string]string{"svc": "Bearer synthetic-A"})
	reg.SetDiscoverySecrets("run-B", map[string]string{"KEY": "synthetic-B"})
	_ = reg.getTools("svc", m)
	reg.SetDiscoveryAuth(nil)
	if got := reg.getTools("svc", m); len(got) != 1 {
		t.Fatal("B missing its tools")
	}
	if f.count() != 2 || f.client(1).headers["authorization"] != "Bearer synthetic-B" {
		t.Error("B reused a discovery entry fetched under A's old auth override during replacement")
	}
}

func TestDiscoveryIdentityPreservesOverridePrecedenceAndOwner(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(int) *gatedClient { return &gatedClient{tools: echoTool} }}
	reg, m := newHeaderFactoryRegistry(t, f)
	t.Setenv("KEY", "synthetic-env")
	verify := func(header, value string) {
		t.Helper()
		n := f.count()
		if got := reg.getTools("svc", m); len(got) != 1 {
			t.Fatal("missing tools")
		}
		c := f.client(n)
		if c == nil || len(c.headers) != 1 || c.headers[header] != value {
			t.Fatal("expected a new client with only the current authorization")
		}
	}
	reg.SetDiscoveryIdentity("one", map[string]string{"KEY": "synthetic-A"}, map[string]string{"svc": "Bearer synthetic-token"})
	verify("Authorization", "Bearer synthetic-token")
	reg.SetDiscoveryIdentity("two", map[string]string{"KEY": "synthetic-B"}, nil)
	reg.ClearDiscoveryIdentity("one")
	verify("authorization", "Bearer synthetic-B")
	reg.ClearDiscoveryIdentity("two")
	verify("authorization", "Bearer synthetic-env")
}

func TestDiscoverySnapshotCannotDialAfterReplacement(t *testing.T) {
	resetRunSecrets(t)
	f := &headerFactory{mk: func(int) *gatedClient { return &gatedClient{tools: echoTool} }}
	reg, m := newHeaderFactoryRegistry(t, f)
	reg.SetDiscoveryIdentity("run-A", map[string]string{"KEY": "synthetic-A"}, nil)
	ctx, _ := reg.discoveryState()
	reg.SetDiscoveryIdentity("run-B", map[string]string{"KEY": "synthetic-B"}, nil)
	if ctx.Err() != nil {
		t.Fatal("expected registry lifetime, independent of caller cancellation")
	}
	conn, err := reg.pool.acquire(ctx, "svc", m)
	if conn != nil {
		reg.pool.release(conn, true)
	}
	if err != errDiscoveryStale || f.count() != 0 {
		t.Fatalf("stale discovery started %d connections, err=%v", f.count(), err)
	}
}
