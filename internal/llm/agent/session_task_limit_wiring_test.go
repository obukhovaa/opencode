package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/session"
)

// limitProbeTool is a tool the scripted turn calls so the test can observe,
// from inside a real a.processGeneration run, what tools.FlowTaskLimit(ctx)
// resolves to and whether a slot is still free. It deliberately never
// releases an acquired slot — simulating an async subagent whose
// completion hasn't landed yet when the turn that spawned it ends — so a
// later, independent processGeneration call on the same session can be
// checked against it.
type limitProbeTool struct {
	lastLimit int
	acquired  bool
}

func (*limitProbeTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: "probe", Parameters: map[string]any{}}
}
func (*limitProbeTool) AllowParallelism(tools.ToolCall, []tools.ToolCall) bool { return false }
func (*limitProbeTool) IsBaseline() bool                                       { return true }
func (p *limitProbeTool) Run(ctx context.Context, _ tools.ToolCall) (tools.ToolResponse, error) {
	p.lastLimit = tools.FlowTaskLimit(ctx)
	_, p.acquired = tools.AcquireFlowTask(ctx) // intentionally never released
	return tools.NewTextResponse(fmt.Sprintf("limit=%d acquired=%v", p.lastLimit, p.acquired)), nil
}

// probeTurn scripts a single tool call to "probe" followed, on the next
// provider call, by an ordinary end turn (endTurn, struct_output_finish_loop_test.go).
func probeTurn() *provider.ProviderResponse {
	return &provider.ProviderResponse{
		ToolCalls:    []message.ToolCall{{ID: "call-probe", Name: "probe", Input: "{}", Finished: true}},
		FinishReason: message.FinishReasonToolUse,
	}
}

func scriptedProbeProvider() *scriptedProvider {
	return &scriptedProvider{respond: func(call int, _ bool) *provider.ProviderResponse {
		if call == 1 {
			return probeTurn()
		}
		return endTurn()
	}}
}

// newLoopAgentWithProbe builds a loop-ready *agent (see newLoopAgent) whose
// only tool is probe, with maxParallelTasks set directly — the registry-
// merge path that normally produces it (config.Agent -> AgentInfo -> here)
// is covered separately in internal/agent and internal/config.
func newLoopAgentWithProbe(t *testing.T, probe *limitProbeTool, maxParallelTasks int) *agent {
	t.Helper()
	a := newLoopAgent(t, scriptedProbeProvider())
	a.maxParallelTasks = maxParallelTasks
	toolsCh := make(chan tools.BaseTool, 1)
	toolsCh <- probe
	close(toolsCh)
	a.toolsCh = toolsCh
	return a
}

// The real a.processGeneration wiring (not the hand-built ctx the pure
// installSessionTaskLimit tests in session_task_limit_test.go use) attaches
// a session-rooted limiter for a root run whose agent configures
// maxParallelTasks, and a later, independently-dispatched turn of the same
// session — a fresh ctx each time, as agent.RunWith supplies, possibly
// under a different *agent instance with a different maxParallelTasks —
// still observes the very first one.
func TestProcessGeneration_SessionTaskLimitPersistsAcrossTurns(t *testing.T) {
	withFreshTaskRegistry(t)
	sess := "sess-" + t.Name()
	t.Cleanup(func() { ForgetSessionTaskLimit(sess) })
	sessions := &memSessions{}

	probe1 := &limitProbeTool{}
	a1 := newLoopAgentWithProbe(t, probe1, 1)
	a1.sessions = sessions
	if res := a1.processGeneration(context.Background(), sess, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("turn 1: %v", res.Error)
	}
	if probe1.lastLimit != 1 || !probe1.acquired {
		t.Fatalf("turn 1: limit=%d acquired=%v, want limit=1 acquired=true", probe1.lastLimit, probe1.acquired)
	}

	probe2 := &limitProbeTool{}
	a2 := newLoopAgentWithProbe(t, probe2, 99) // this agent's own value must be ignored
	a2.sessions = sessions
	if res := a2.processGeneration(context.Background(), sess, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("turn 2: %v", res.Error)
	}
	if probe2.lastLimit != 1 {
		t.Fatalf("turn 2: limit=%d, want the original 1 (reused, not agent 2's 99)", probe2.lastLimit)
	}
	if probe2.acquired {
		t.Fatal("turn 2: slot must already be held by turn 1's un-released acquire")
	}
}

// A flow's own limiter (installed by the flow runner before
// a.processGeneration is ever reached — see internal/app/dynamic_flow.go)
// always wins over this agent's maxParallelTasks.
func TestProcessGeneration_FlowLimiterWinsOverSessionMaxParallelTasks(t *testing.T) {
	withFreshTaskRegistry(t)
	probe := &limitProbeTool{}
	a := newLoopAgentWithProbe(t, probe, 99)

	flowCtx := tools.WithFlowTaskLimit(context.Background(), 3)
	sess := "sess-" + t.Name()
	if res := a.processGeneration(flowCtx, sess, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("processGeneration: %v", res.Error)
	}
	if probe.lastLimit != 3 {
		t.Errorf("tool saw limit=%d, want the flow's 3 (not the agent's 99)", probe.lastLimit)
	}
	if _, ok := lookupSessionTaskLimiter(sess); ok {
		t.Error("a flow-owned run must not also register a session-rooted limiter")
	}
}

// maxParallelTasks=0 (the default) installs no limiter at all — fully
// unlimited, matching pre-feature behavior.
func TestProcessGeneration_SessionTaskLimitZeroIsUnlimited(t *testing.T) {
	withFreshTaskRegistry(t)
	probe := &limitProbeTool{}
	a := newLoopAgentWithProbe(t, probe, 0)

	sess := "sess-" + t.Name()
	if res := a.processGeneration(context.Background(), sess, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("processGeneration: %v", res.Error)
	}
	if probe.lastLimit != 0 {
		t.Errorf("tool saw limit=%d, want 0 (unlimited)", probe.lastLimit)
	}
	if !probe.acquired {
		t.Error("an unlimited ctx must always let AcquireFlowTask succeed")
	}
}

// A subagent session (ParentSessionID/RootSessionID pointing at a root that
// already has a limiter) reuses the root's limiter instead of letting its
// own agent's maxParallelTasks invent a second, independent cap.
func TestProcessGeneration_SubagentSessionReusesRootsLimiter(t *testing.T) {
	withFreshTaskRegistry(t)
	root := "root-" + t.Name()
	child := "child-" + t.Name()
	t.Cleanup(func() { ForgetSessionTaskLimit(root) })
	sessions := &memSessions{}
	if _, err := sessions.Save(context.Background(), session.Session{ID: root}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	if _, err := sessions.Save(context.Background(), session.Session{ID: child, ParentSessionID: root, RootSessionID: root}); err != nil {
		t.Fatalf("seed child: %v", err)
	}

	rootProbe := &limitProbeTool{}
	rootAgent := newLoopAgentWithProbe(t, rootProbe, 1)
	rootAgent.sessions = sessions
	if res := rootAgent.processGeneration(context.Background(), root, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("root turn: %v", res.Error)
	}
	if !rootProbe.acquired {
		t.Fatal("root turn must acquire the only slot")
	}

	childProbe := &limitProbeTool{}
	childAgent := newLoopAgentWithProbe(t, childProbe, 99) // the subagent's own config must be ignored
	childAgent.sessions = sessions
	if res := childAgent.processGeneration(context.Background(), child, "go", 0, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatalf("child turn: %v", res.Error)
	}
	if childProbe.lastLimit != 1 {
		t.Fatalf("child saw limit=%d, want the root's 1 (not its own 99)", childProbe.lastLimit)
	}
	if childProbe.acquired {
		t.Fatal("child must observe the root's slot as already held")
	}
}
