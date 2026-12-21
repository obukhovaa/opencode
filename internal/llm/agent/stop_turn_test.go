package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
)

// stopProvider serves each request from stream, numbered from 1.
type stopProvider struct {
	*scriptedProvider
	mu     sync.Mutex
	calls  int
	stream func(ctx context.Context, call int) <-chan provider.ProviderEvent
}

func (p *stopProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *stopProvider) StreamResponse(ctx context.Context, _ []message.Message, _ []tools.BaseTool) <-chan provider.ProviderEvent {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	return p.stream(ctx, n)
}

func newStopProvider(stream func(ctx context.Context, call int) <-chan provider.ProviderEvent) *stopProvider {
	return &stopProvider{scriptedProvider: &scriptedProvider{}, stream: stream}
}

func completeStream(resp *provider.ProviderResponse) <-chan provider.ProviderEvent {
	ch := make(chan provider.ProviderEvent, 2)
	if resp.Content != "" {
		ch <- provider.ProviderEvent{Type: provider.EventContentDelta, Content: resp.Content}
	}
	ch <- provider.ProviderEvent{Type: provider.EventComplete, Response: resp}
	close(ch)
	return ch
}

// blockedStream emits a partial text delta, announces it on started and then
// holds the stream open until ctx ends, as a provider cut off by its ctx does.
func blockedStream(ctx context.Context, started chan<- struct{}) <-chan provider.ProviderEvent {
	ch := make(chan provider.ProviderEvent, 2)
	ch <- provider.ProviderEvent{Type: provider.EventContentDelta, Content: "partial reply"}
	go func() {
		defer close(ch)
		started <- struct{}{}
		<-ctx.Done()
		ch <- provider.ProviderEvent{Type: provider.EventError, Error: ctx.Err()}
	}()
	return ch
}

func textTurn(text string) *provider.ProviderResponse {
	return &provider.ProviderResponse{Content: text, FinishReason: message.FinishReasonEndTurn}
}

func stopToolTurn(calls ...message.ToolCall) *provider.ProviderResponse {
	for i := range calls {
		calls[i].Finished = true
	}
	return &provider.ProviderResponse{ToolCalls: calls, FinishReason: message.FinishReasonToolUse}
}

func startRun(t *testing.T, a *agent, ctx context.Context, sess, prompt string) <-chan AgentEvent {
	t.Helper()
	events, err := a.Run(ctx, sess, prompt, 0)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return events
}

func waitFor(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func finalEvent(t *testing.T, events <-chan AgentEvent) AgentEvent {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("event channel closed without a terminal event")
		}
		return ev
	case <-time.After(10 * time.Second):
		t.Fatal("run did not end")
		return AgentEvent{}
	}
}

func waitSessionIdle(t *testing.T, sess string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for SessionBusy(sess) {
		if time.Now().After(deadline) {
			t.Fatal("session slot not released")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func lastAssistant(t *testing.T, a *agent, sess string) message.Message {
	t.Helper()
	msgs, err := a.messages.List(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			return msgs[i]
		}
	}
	t.Fatal("no assistant message stored")
	return message.Message{}
}

func finishOf(m message.Message) message.FinishReason { return m.FinishReason() }

func TestCancelWithCause_StopMidStream(t *testing.T) {
	withFreshTaskRegistry(t)
	const sess = "stop-mid-stream"
	started := make(chan struct{}, 4)
	p := newStopProvider(func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return blockedStream(ctx, started)
		}
		return completeStream(textTurn("fresh answer"))
	})
	a := newLoopAgentWithTools(t, p, nil)

	events := startRun(t, a, context.Background(), sess, "first question")
	waitFor(t, "the provider stream", started)
	a.CancelWithCause(sess, ErrTurnStopped)

	ev := finalEvent(t, events)
	if ev.Type != AgentEventTypeError || !errors.Is(ev.Error, ErrRequestCancelled) {
		t.Fatalf("terminal event = %+v, want the cancelled-run error", ev)
	}
	if !errors.Is(ev.Cause, ErrTurnStopped) || !ev.TurnStopped() {
		t.Fatalf("Cause = %v, TurnStopped = %v, want ErrTurnStopped", ev.Cause, ev.TurnStopped())
	}
	waitSessionIdle(t, sess)
	if cancel, done := a.CurrentRun(sess); cancel != nil || done != nil {
		t.Fatal("the run's cause-cancel stayed registered after it ended")
	}
	if got := finishOf(lastAssistant(t, a, sess)); got != message.FinishReasonCanceled {
		t.Fatalf("stored assistant message finish = %q, want canceled", got)
	}

	// A message right after the stop starts a new run on the same session
	// and is answered.
	ev = finalEvent(t, startRun(t, a, context.Background(), sess, "second question"))
	if ev.Type != AgentEventTypeResponse || ev.Error != nil || ev.Cause != nil || ev.TurnStopped() {
		t.Fatalf("second run = %+v, want a plain response", ev)
	}
	if got := ev.Message.Content().Text; got != "fresh answer" {
		t.Fatalf("second run answered %q", got)
	}
}

func TestCancelWithCause_OtherCancellationsKeepTheirCause(t *testing.T) {
	custom := errors.New("flow cancelled")
	tests := []struct {
		name      string
		cancel    func(a *agent, sess string, cancelParent context.CancelCauseFunc)
		wantCause error
	}{
		{"plain Cancel", func(a *agent, sess string, _ context.CancelCauseFunc) { a.Cancel(sess) }, context.Canceled},
		{"CancelWithCause nil", func(a *agent, sess string, _ context.CancelCauseFunc) { a.CancelWithCause(sess, nil) }, context.Canceled},
		{"caller context cancelled", func(_ *agent, _ string, cancelParent context.CancelCauseFunc) { cancelParent(context.Canceled) }, context.Canceled},
		{"caller context cancelled with a cause", func(_ *agent, _ string, cancelParent context.CancelCauseFunc) { cancelParent(custom) }, custom},
		{"stop that lost the race to the caller", func(a *agent, sess string, cancelParent context.CancelCauseFunc) {
			cancelParent(custom)
			a.CancelWithCause(sess, ErrTurnStopped)
		}, custom},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withFreshTaskRegistry(t)
			sess := "cause-" + tc.name
			started := make(chan struct{}, 1)
			p := newStopProvider(func(ctx context.Context, _ int) <-chan provider.ProviderEvent { return blockedStream(ctx, started) })
			a := newLoopAgentWithTools(t, p, nil)
			parent, cancelParent := context.WithCancelCause(context.Background())
			defer cancelParent(nil)

			events := startRun(t, a, parent, sess, "question")
			waitFor(t, "the provider stream", started)
			tc.cancel(a, sess, cancelParent)

			ev := finalEvent(t, events)
			if ev.Type != AgentEventTypeError {
				t.Fatalf("terminal event = %+v, want an error", ev)
			}
			if !errors.Is(ev.Cause, tc.wantCause) || errors.Is(ev.Cause, ErrTurnStopped) || ev.TurnStopped() {
				t.Fatalf("Cause = %v (TurnStopped %v), want %v and no stop", ev.Cause, ev.TurnStopped(), tc.wantCause)
			}
			waitSessionIdle(t, sess)
		})
	}
}

func TestCancelWithCause_IdleSessionIsANoOp(t *testing.T) {
	withFreshTaskRegistry(t)
	a := newLoopAgentWithTools(t, newStopProvider(func(context.Context, int) <-chan provider.ProviderEvent {
		return completeStream(textTurn("ok"))
	}), nil)
	a.CancelWithCause("idle-session", ErrTurnStopped)
	if SessionBusy("idle-session") {
		t.Fatal("an idle session became busy")
	}
	ev := finalEvent(t, startRun(t, a, context.Background(), "idle-session", "hello"))
	if ev.Error != nil || ev.Cause != nil {
		t.Fatalf("a stop on an idle session leaked into the next run: %+v", ev)
	}
}

// blockTool honours its ctx: it announces itself, then waits for the ctx to end.
type blockTool struct {
	name     string
	started  chan struct{}
	parallel bool
	runs     atomic.Int32
}

func (b *blockTool) Info() tools.ToolInfo { return tools.ToolInfo{Name: b.name, Description: "blocks"} }
func (b *blockTool) Run(ctx context.Context, _ tools.ToolCall) (tools.ToolResponse, error) {
	b.runs.Add(1)
	if b.started != nil {
		b.started <- struct{}{}
	}
	<-ctx.Done()
	return tools.ToolResponse{}, ctx.Err()
}
func (b *blockTool) AllowParallelism(tools.ToolCall, []tools.ToolCall) bool { return b.parallel }
func (b *blockTool) IsBaseline() bool                                       { return true }

func storedToolResults(t *testing.T, a *agent, sess string) map[string]message.ToolResult {
	t.Helper()
	msgs, err := a.messages.List(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]message.ToolResult{}
	for _, m := range msgs {
		for _, r := range m.ToolResults() {
			results[r.ToolCallID] = r
		}
	}
	return results
}

// runStopDuringTools runs a turn that calls blocked and then later, stops it
// once blocked is in flight and checks what the stop leaves behind. It
// returns the stored tool results.
func runStopDuringTools(t *testing.T, a *agent, p *stopProvider, sess string, started chan struct{}, later *blockTool) map[string]message.ToolResult {
	t.Helper()
	events := startRun(t, a, context.Background(), sess, "use the tools")
	waitFor(t, "the first tool call", started)
	a.CancelWithCause(sess, ErrTurnStopped)

	ev := finalEvent(t, events)
	if !ev.TurnStopped() {
		t.Fatalf("terminal event = %+v (cause %v), want a stopped turn", ev, ev.Cause)
	}
	waitSessionIdle(t, sess)
	if later != nil && later.runs.Load() != 0 {
		t.Fatal("a tool queued behind the stopped one still ran")
	}
	if n := p.callCount(); n != 1 {
		t.Fatalf("model called %d times, want 1", n)
	}
	if got := finishOf(lastAssistant(t, a, sess)); got != message.FinishReasonCanceled {
		t.Fatalf("stored assistant message finish = %q, want canceled", got)
	}
	results := storedToolResults(t, a, sess)
	if r := results["call-2"]; !r.IsError || r.Content != ToolExecutionCanceledMessage {
		t.Fatalf("result of the call that never ran = %+v, want %q", r, ToolExecutionCanceledMessage)
	}

	ev = finalEvent(t, startRun(t, a, context.Background(), sess, "continue"))
	if ev.Error != nil || ev.Message.Content().Text != "after the stop" {
		t.Fatalf("run after the stop = %+v", ev)
	}
	return results
}

func twoToolCalls(first, second string) func(context.Context, int) <-chan provider.ProviderEvent {
	return func(_ context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return completeStream(stopToolTurn(
				message.ToolCall{ID: "call-1", Name: first, Input: "{}"},
				message.ToolCall{ID: "call-2", Name: second, Input: "{}"},
			))
		}
		return completeStream(textTurn("after the stop"))
	}
}

// A stop during a tool call of the parallel group: the unfinished call ends
// as cancelled, the sequential call queued behind it never runs, the run ends
// with the stop's cause and the next message on the session is answered.
func TestCancelWithCause_StopDuringParallelToolCall(t *testing.T) {
	withFreshTaskRegistry(t)
	first := &blockTool{name: "blocker", started: make(chan struct{}, 1), parallel: true}
	later := &blockTool{name: "later"}
	p := newStopProvider(twoToolCalls("blocker", "later"))
	a := newLoopAgentWithTools(t, p, []tools.BaseTool{first, later})
	a.allowParallelism = true

	results := runStopDuringTools(t, a, p, "stop-in-parallel-tool", first.started, later)
	if r := results["call-1"]; !r.IsError || r.Content != ToolExecutionCanceledMessage {
		t.Fatalf("result of the stopped call = %+v, want %q", r, ToolExecutionCanceledMessage)
	}
}

// The same for a call of the sequential group, which returns its ctx's error
// itself: that error is the call's result, the calls behind it are cancelled.
func TestCancelWithCause_StopDuringSequentialToolCall(t *testing.T) {
	withFreshTaskRegistry(t)
	first := &blockTool{name: "blocker", started: make(chan struct{}, 1)}
	later := &blockTool{name: "later"}
	p := newStopProvider(twoToolCalls("blocker", "later"))
	a := newLoopAgentWithTools(t, p, []tools.BaseTool{first, later})

	results := runStopDuringTools(t, a, p, "stop-in-sequential-tool", first.started, later)
	if r := results["call-1"]; !r.IsError || r.Content != "Tool returned error: context canceled" {
		t.Fatalf("result of the stopped call = %+v, want its context error", r)
	}
}

type allowAllRegistry struct{ agentregistry.Registry }

func (allowAllRegistry) EvaluatePermission(string, string, string) permission.Action {
	return permission.ActionAllow
}

// A stop during an MCP call cancels the call on the client side: it returns at
// once although the server never answers, and the run ends as stopped.
func TestCancelWithCause_StopDuringMCPCall(t *testing.T) {
	withFreshTaskRegistry(t)
	const sess = "stop-in-mcp"
	url := newHangingHTTPMCPServer(t)
	reg := newHTTPPoolRegistry(t, "web", url)
	hang := newMCPTool("web", mcp.NewTool("hang", mcp.WithReadOnlyHintAnnotation(true)), nil, allowAllRegistry{}, reg)
	later := &blockTool{name: "later"}
	p := newStopProvider(twoToolCalls("web_hang", "later"))
	a := newLoopAgentWithTools(t, p, []tools.BaseTool{hang, later})
	a.allowParallelism = true

	events := startRun(t, a, context.Background(), sess, "call the server")
	// The model has answered with the calls; give the MCP call time to reach
	// the server, which never answers it.
	deadline := time.Now().Add(10 * time.Second)
	for p.callCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	a.CancelWithCause(sess, ErrTurnStopped)

	ev := finalEvent(t, events)
	if !ev.TurnStopped() {
		t.Fatalf("terminal event = %+v (cause %v), want a stopped turn", ev, ev.Cause)
	}
	waitSessionIdle(t, sess)
	if later.runs.Load() != 0 {
		t.Fatal("a tool queued behind the stopped MCP call still ran")
	}
	for _, id := range []string{"call-1", "call-2"} {
		if r := storedToolResults(t, a, sess)[id]; !r.IsError || r.Content != ToolExecutionCanceledMessage {
			t.Fatalf("result of %s = %+v, want %q", id, r, ToolExecutionCanceledMessage)
		}
	}
}

// ignoringTool never looks at its ctx; it returns only when released.
type ignoringTool struct {
	name    string
	started chan struct{}
	release chan struct{}
}

func (b *ignoringTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: b.name, Description: "ignores ctx"}
}
func (b *ignoringTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	b.started <- struct{}{}
	<-b.release
	return tools.NewTextResponse("late"), nil
}
func (b *ignoringTool) AllowParallelism(tools.ToolCall, []tools.ToolCall) bool { return false }
func (b *ignoringTool) IsBaseline() bool                                       { return true }

// A tool that ignores its ctx is abandoned by the per-call watchdog when the
// run's ctx ends: the stop does not wait for it, and the abandoned call's late
// result is not stored.
func TestCancelWithCause_ToolIgnoringItsContextDoesNotHoldTheStop(t *testing.T) {
	withFreshTaskRegistry(t)
	const sess = "stop-ignoring-tool"
	stuck := &ignoringTool{name: "stuck", started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(stuck.release)
	p := newStopProvider(func(_ context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return completeStream(stopToolTurn(message.ToolCall{ID: "call-1", Name: "stuck", Input: "{}"}))
		}
		return completeStream(textTurn("after the stop"))
	})
	a := newLoopAgentWithTools(t, p, []tools.BaseTool{stuck})

	events := startRun(t, a, context.Background(), sess, "use the tool")
	waitFor(t, "the tool call", stuck.started)
	a.CancelWithCause(sess, ErrTurnStopped)
	if ev := finalEvent(t, events); !ev.TurnStopped() {
		t.Fatalf("terminal event = %+v (cause %v), want a stopped turn", ev, ev.Cause)
	}
	waitSessionIdle(t, sess)
}

func TestStoppedRunHandleCannotCancelSuccessor(t *testing.T) {
	const id = "turn-successor"
	firstCtx, firstCancel := context.WithCancelCause(context.Background())
	defer firstCancel(nil)
	if !acquireSessionSlot(id, &runSlot{cancel: firstCancel, done: make(chan struct{})}) {
		t.Fatal("first admission")
	}
	cancel, done := (&agent{}).CurrentRun(id)
	releaseSessionSlot(id)
	nextCtx, nextCancel := context.WithCancelCause(context.Background())
	defer nextCancel(nil)
	if !acquireSessionSlot(id, &runSlot{cancel: nextCancel, done: make(chan struct{})}) {
		t.Fatal("second admission")
	}
	defer releaseSessionSlot(id)
	cancel(ErrTurnStopped)
	if !errors.Is(context.Cause(firstCtx), ErrTurnStopped) || nextCtx.Err() != nil {
		t.Fatal("stop did not target exactly the first turn")
	}
	select {
	case <-done:
	default:
		t.Fatal("stop waited for the successor")
	}
	(&agent{}).Cancel(id)
	if !errors.Is(context.Cause(nextCtx), context.Canceled) {
		t.Fatal("plain cross-instance cancel failed")
	}
}
