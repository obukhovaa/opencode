package agent

import (
	"context"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/tools"
)

// freshRootID returns a root session ID scoped to this test and arranges for
// its limiter to be forgotten afterward, so package-level state does not
// leak between tests (sessionTaskLimiters is process-wide, exactly like the
// production registry it mirrors).
func freshRootID(t *testing.T) string {
	t.Helper()
	id := "root-" + t.Name()
	t.Cleanup(func() { ForgetSessionTaskLimit(id) })
	return id
}

func TestInstallSessionTaskLimit_ZeroIsUnlimited(t *testing.T) {
	root := freshRootID(t)
	ctx := installSessionTaskLimit(context.Background(), root, true, 0)
	if tools.HasFlowTaskLimit(ctx) {
		t.Fatal("maxParallelTasks=0 must not install a limiter")
	}
	if _, ok := lookupSessionTaskLimiter(root); ok {
		t.Fatal("maxParallelTasks=0 must not register a limiter for the root")
	}
}

func TestInstallSessionTaskLimit_RootRunCreatesAndPersists(t *testing.T) {
	root := freshRootID(t)
	ctx1 := installSessionTaskLimit(context.Background(), root, true, 2)
	if !tools.HasFlowTaskLimit(ctx1) {
		t.Fatal("root run with maxParallelTasks>0 must install a limiter")
	}
	if got := tools.FlowTaskLimit(ctx1); got != 2 {
		t.Fatalf("limit = %d, want 2", got)
	}

	// Acquire a slot on turn 1 and DO NOT release it — simulates an async
	// subagent whose completion hasn't arrived yet when turn 2 starts.
	release1, ok := tools.AcquireFlowTask(ctx1)
	if !ok {
		t.Fatal("first acquire on a fresh limiter must succeed")
	}
	defer release1()

	// Turn 2: a brand-new ctx (as a fresh RunWith call supplies), same root.
	// The agent's configured value is irrelevant now — it reuses whatever
	// is registered.
	ctx2 := installSessionTaskLimit(context.Background(), root, true, 99)
	if got := tools.FlowTaskLimit(ctx2); got != 2 {
		t.Fatalf("turn 2 limit = %d, want the original 2 (reused, not agent's 99)", got)
	}
	release2, ok := tools.AcquireFlowTask(ctx2)
	if !ok {
		t.Fatal("second of two slots must still be free")
	}
	defer release2()
	if _, ok := tools.AcquireFlowTask(ctx2); ok {
		t.Fatal("a third acquire must be refused: slot 1 (turn 1, still held) + slot 2 (turn 2) = capacity")
	}
}

func TestInstallSessionTaskLimit_SubagentRunNeverOriginatesOne(t *testing.T) {
	root := freshRootID(t)
	// A subagent's own turn (isRootRun=false) must not create a limiter for
	// the root even though its own agent configures maxParallelTasks>0 —
	// only the root run may originate one.
	ctx := installSessionTaskLimit(context.Background(), root, false, 5)
	if tools.HasFlowTaskLimit(ctx) {
		t.Fatal("a subagent run must not originate a limiter")
	}
	if _, ok := lookupSessionTaskLimiter(root); ok {
		t.Fatal("a subagent run must not register a limiter for its root")
	}
}

func TestInstallSessionTaskLimit_SubagentReusesRootsLimiter(t *testing.T) {
	root := freshRootID(t)
	rootCtx := installSessionTaskLimit(context.Background(), root, true, 1)
	release, ok := tools.AcquireFlowTask(rootCtx)
	if !ok {
		t.Fatal("root's only slot must be free initially")
	}
	defer release()

	// The subagent's own agent configures 99 — must be ignored; it reuses
	// the root's cap-1 limiter and so sees it already fully held.
	subCtx := installSessionTaskLimit(context.Background(), root, false, 99)
	if got := tools.FlowTaskLimit(subCtx); got != 1 {
		t.Fatalf("subagent limit = %d, want the root's 1 (not its own 99)", got)
	}
	if _, ok := tools.AcquireFlowTask(subCtx); ok {
		t.Fatal("subagent must observe the root's slot as already held")
	}
}

func TestInstallSessionTaskLimit_ExistingFlowLimiterWins(t *testing.T) {
	root := freshRootID(t)
	ctx := tools.WithFlowTaskLimit(context.Background(), 1)
	// Even a root run with its own maxParallelTasks configured must not
	// override a flow's limiter already present on ctx.
	ctx = installSessionTaskLimit(ctx, root, true, 99)
	if got := tools.FlowTaskLimit(ctx); got != 1 {
		t.Fatalf("limit = %d, want the flow's 1 (flow wins over agent's 99)", got)
	}
	if _, ok := lookupSessionTaskLimiter(root); ok {
		t.Fatal("a flow-owned run must not register a session-rooted limiter")
	}
}

func TestForgetSessionTaskLimit_DropsAndAllowsRecreate(t *testing.T) {
	root := freshRootID(t)
	installSessionTaskLimit(context.Background(), root, true, 3)
	if _, ok := lookupSessionTaskLimiter(root); !ok {
		t.Fatal("limiter was not registered")
	}
	ForgetSessionTaskLimit(root)
	if _, ok := lookupSessionTaskLimiter(root); ok {
		t.Fatal("limiter still registered after ForgetSessionTaskLimit")
	}
	// A later root run (e.g. the conversation starts again after deletion
	// freed the ID, or a new root reuses the helper directly) gets a fresh
	// limiter rather than silently reusing a stale one.
	ctx := installSessionTaskLimit(context.Background(), root, true, 7)
	if got := tools.FlowTaskLimit(ctx); got != 7 {
		t.Fatalf("limit after recreate = %d, want 7", got)
	}
}

func TestForgetSessionTaskLimit_UnknownIDIsNoop(t *testing.T) {
	ForgetSessionTaskLimit("never-registered-" + t.Name())
}

func TestInstallSessionTaskLimit_FlowStepWithoutItsOwnLimiterStaysUnlimited(t *testing.T) {
	root := freshRootID(t)
	// A standalone dynamic flow, and a named/stored flow whose record.Kind
	// isn't "generated", never call tools.WithFlowTaskLimit — but every
	// flow step, of every kind, runs on a ctx carrying
	// tools.StepScopedContextKey (internal/flow/service.go's runStep).
	// installSessionTaskLimit must recognise that marker and leave such a
	// step exactly as unbounded as it was before this feature existed,
	// rather than mistaking the absence of a flow limiter for an ordinary
	// session root run.
	stepCtx := context.WithValue(context.Background(), tools.StepScopedContextKey, context.Background())
	ctx := installSessionTaskLimit(stepCtx, root, true, 3)
	if tools.HasFlowTaskLimit(ctx) {
		t.Fatal("a flow step without its own flow task limit must not pick up a session-rooted one")
	}
	if _, ok := lookupSessionTaskLimiter(root); ok {
		t.Fatal("a flow step must never originate a session-rooted limiter for its flow's root")
	}
}

func TestInstallSessionTaskLimit_FlowStepWithItsOwnLimiterStillWins(t *testing.T) {
	root := freshRootID(t)
	// Case 1 (an existing flow limiter) takes priority over case 2 (the
	// step-scoped guard) — both lead to "leave ctx alone", but this
	// confirms the ordering doesn't accidentally strip a flow's own limit.
	stepCtx := context.WithValue(context.Background(), tools.StepScopedContextKey, context.Background())
	stepCtx = tools.WithFlowTaskLimit(stepCtx, 1)
	ctx := installSessionTaskLimit(stepCtx, root, true, 99)
	if got := tools.FlowTaskLimit(ctx); got != 1 {
		t.Fatalf("limit = %d, want the flow's 1 (flow wins over agent's 99)", got)
	}
}
