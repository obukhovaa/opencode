package agent

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/llm/tools"
)

// End-to-end through the REAL task-tool dispatch (agentTool.Run / runAsync,
// unchanged by this feature) fed a ctx built by installSessionTaskLimit —
// exactly what a.processGeneration attaches for an ordinary session whose
// agent configures maxParallelTasks. Launch N async subagents, confirm the
// (N+1)th is refused while all N are still running, then confirm a new one
// is accepted once one of the N completes and frees its slot.
func TestSessionTaskLimit_AsyncRefusesNPlus1ThenAllowsAfterOneFinishes(t *testing.T) {
	const n = 2
	svc := newCostSessions(t)
	parent := newParent(t, svc, 0)
	root := "root-" + t.Name()
	t.Cleanup(func() { ForgetSessionTaskLimit(root) })

	// Each call below simulates a fresh turn's ctx, exactly as
	// (a *agent).processGeneration builds a new one per turn in production:
	// installSessionTaskLimit's own precedence rule reuses the SAME
	// registered limiter for root regardless of how many independent ctx
	// values ask for it, so a slot an earlier "turn" acquired is still
	// counted as held by a later, unrelated ctx — proving the cap survives
	// across turns, not just within one shared ctx.
	turnCtx := func() context.Context { return installSessionTaskLimit(context.Background(), root, true, n) }

	if got := tools.FlowTaskLimit(turnCtx()); got != n {
		t.Fatalf("limit = %d, want %d", got, n)
	}

	done := withCompletionCounter(t, n+1)
	hold := make(chan struct{})
	for i := 0; i < n; i++ {
		sub := &spendingSubagent{sessions: svc, spend: []float64{0.01}, hold: hold}
		b := newCostTaskTool(svc, sub)
		resp, err := runTask(turnCtx(), b, parent.ID, fmt.Sprintf("launch-%d", i), "", true)
		if err != nil || resp.IsError {
			t.Fatalf("launch %d: err=%v resp=%q", i, err, resp.Content)
		}
	}

	refusedSub := &spendingSubagent{sessions: svc, spend: []float64{0.01}}
	refusedBT := newCostTaskTool(svc, refusedSub)
	resp, err := runTask(turnCtx(), refusedBT, parent.ID, "refused", "", true)
	if err != nil {
		t.Fatalf("(n+1)th launch: unexpected error %v", err)
	}
	if !resp.IsError {
		t.Fatalf("(n+1)th launch: want refused while %d are running, got accepted: %q", n, resp.Content)
	}

	// Free one slot: let the N held subagents finish.
	close(hold)
	done.wait(t, n)

	// done.wait only observes EnqueueTaskCompletion's WritePair call, which
	// happens INSIDE the async goroutine's waitAsyncAndNotify — before that
	// goroutine returns and its "defer release()" actually frees the slot
	// (agent-tool-async.go). So the slot's release can still be a scheduler
	// tick behind the completion signal; poll briefly instead of asserting
	// on the very next launch.
	deadline := time.Now().Add(2 * time.Second)
	for {
		freedSub := &spendingSubagent{sessions: svc, spend: []float64{0.01}}
		freedBT := newCostTaskTool(svc, freedSub)
		resp, err = runTask(turnCtx(), freedBT, parent.ID, "after-release", "", true)
		if err != nil {
			t.Fatalf("launch after release: unexpected error %v", err)
		}
		if !resp.IsError {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("launch after release: still refused 2s after the freed slot's completion arrived: %q", resp.Content)
		}
		time.Sleep(5 * time.Millisecond)
	}
	done.wait(t, 1)
}

// The same cap governs the SYNC task path too — AcquireFlowTask is read
// from the same ctx key before either RunWith call (agent-tool.go).
func TestSessionTaskLimit_SyncPathHonoursTheSameCap(t *testing.T) {
	svc := newCostSessions(t)
	parent := newParent(t, svc, 0)
	root := "root-" + t.Name()
	t.Cleanup(func() { ForgetSessionTaskLimit(root) })
	ctx := installSessionTaskLimit(context.Background(), root, true, 1)

	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	holderDone := make(chan struct{})
	blocking := &spendingSubagent{sessions: svc, spend: []float64{0.01}, hold: hold, started: started}
	b := newCostTaskTool(svc, blocking)
	go func() {
		defer close(holderDone)
		if _, err := runTask(ctx, b, parent.ID, "sync-holder", "", false); err != nil {
			t.Errorf("sync holder: %v", err)
		}
	}()
	<-started

	refused := &spendingSubagent{sessions: svc, spend: []float64{0.01}}
	rb := newCostTaskTool(svc, refused)
	resp, err := runTask(ctx, rb, parent.ID, "sync-refused", "", false)
	if err != nil {
		t.Fatalf("refused sync launch: unexpected error %v", err)
	}
	if !resp.IsError {
		t.Fatal("sync launch while the one slot is held must be refused")
	}
	close(hold)
	<-holderDone
}
