package app

import (
	"context"
	"errors"
	"testing"

	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/task"
)

// treeSessions is a minimal session.Service fake whose Get/Walk honor
// TreeRoot and ParentSessionID the way the real SQL does (ListSessionPage:
// a row matches TreeRoot when its own id equals it OR its root_session_id
// does) — stubSessions in handler_flow_extended_test.go deliberately
// ignores TreeRoot (it only needs OnlyID), so it is not reused here.
type treeSessions struct {
	session.Service
	byID map[string]session.Session
}

func (s *treeSessions) Get(_ context.Context, id string) (session.Session, error) {
	sess, ok := s.byID[id]
	if !ok {
		return session.Session{}, errors.New("session not found")
	}
	return sess, nil
}

func (s *treeSessions) Walk(_ context.Context, o session.PageOptions, visit func(session.Session) error) error {
	for _, row := range s.byID {
		if o.TreeRoot != "" && row.ID != o.TreeRoot && row.RootSessionID != o.TreeRoot {
			continue
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

// buildTree seeds a root and n descendants in a chain: root -> c0 -> c1 ...,
// each pointing ParentSessionID at the previous one and RootSessionID at
// root. Returns the session store and the descendant IDs in order.
func buildTree(rootID string, depth int) (*treeSessions, []string) {
	store := &treeSessions{byID: map[string]session.Session{
		rootID: {ID: rootID},
	}}
	ids := make([]string, depth)
	parent := rootID
	for i := 0; i < depth; i++ {
		id := rootID + "-c" + string(rune('0'+i))
		store.byID[id] = session.Session{ID: id, ParentSessionID: parent, RootSessionID: rootID}
		ids[i] = id
		parent = id
	}
	return store, ids
}

func runningTask(reg task.Registry, id, sessionID string, cancelled *bool) *task.Task {
	tk := &task.Task{ID: id, SessionID: sessionID, Kind: task.KindTask, Cancel: func() { *cancelled = true }}
	_ = reg.Register(tk)
	return tk
}

// killTree resolves sessionID's subtree and kills its async subagents, as
// abortSessionTree's kill passes do, returning the kill count.
func killTree(t *testing.T, sessions session.Service, reg task.Registry, sessionID string) int {
	t.Helper()
	ids, err := descendantSessionIDs(context.Background(), sessions, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return killRunningAsyncSubagents(reg, ids)
}

func TestKillRunningAsyncSubagents_KillsOwnAndNestedDescendants(t *testing.T) {
	root := "root"
	store, ids := buildTree(root, 2) // root -> c0 -> c1
	reg := task.NewRegistry(func() string { return t.TempDir() })

	var rootKilled, c0Killed, c1Killed bool
	rootTask := runningTask(reg, "t-root", root, &rootKilled)
	c0Task := runningTask(reg, "t-c0", ids[0], &c0Killed)
	c1Task := runningTask(reg, "t-c1", ids[1], &c1Killed)

	if n := killTree(t, store, reg, root); n != 3 {
		t.Errorf("killed count = %d, want 3", n)
	}

	if !rootKilled || !c0Killed || !c1Killed {
		t.Fatalf("killed: root=%v c0=%v c1=%v, want all true", rootKilled, c0Killed, c1Killed)
	}
	for _, tk := range []*task.Task{rootTask, c0Task, c1Task} {
		if tk.State() != task.StateKilled {
			t.Errorf("task %s state = %v, want StateKilled", tk.ID, tk.State())
		}
		if !tk.SuppressResume.Load() {
			t.Errorf("task %s SuppressResume = false, want true (abort must not auto-resume it)", tk.ID)
		}
	}
}

func TestKillRunningAsyncSubagents_LeavesOtherSessionsAlone(t *testing.T) {
	rootA, idsA := buildTree("root-a", 1)
	rootB, idsB := buildTree("root-b", 1)
	// Merge the two trees into one store, as a real multi-conversation
	// process would have.
	for id, sess := range rootB.byID {
		rootA.byID[id] = sess
	}
	reg := task.NewRegistry(func() string { return t.TempDir() })

	var aKilled, bKilled bool
	runningTask(reg, "t-a", idsA[0], &aKilled)
	runningTask(reg, "t-b", idsB[0], &bKilled)

	killTree(t, rootA, reg, "root-a")

	if !aKilled {
		t.Error("session a's task must be killed")
	}
	if bKilled {
		t.Error("session b's task must be untouched by aborting session a")
	}
}

func TestKillRunningAsyncSubagents_SkipsFlowOwnedAndNonTaskKinds(t *testing.T) {
	store, _ := buildTree("root", 0)
	reg := task.NewRegistry(func() string { return t.TempDir() })

	var flowKilled, bashKilled bool
	flowTk := &task.Task{ID: "t-flow", SessionID: "root", Kind: task.KindTask, FlowOwned: true, Cancel: func() { flowKilled = true }}
	_ = reg.Register(flowTk)
	bashTk := &task.Task{ID: "t-bash", SessionID: "root", Kind: task.KindBash, Cancel: func() { bashKilled = true }}
	_ = reg.Register(bashTk)

	if n := killTree(t, store, reg, "root"); n != 0 {
		t.Errorf("killed count = %d, want 0", n)
	}

	if flowKilled {
		t.Error("a flow-owned task must not be killed by a session abort — flows have their own stop path")
	}
	if bashKilled {
		t.Error("a non-KindTask entry must not be killed by this path")
	}
	if flowTk.State() != task.StateRunning || bashTk.State() != task.StateRunning {
		t.Error("skipped tasks must stay running")
	}
}

func TestKillRunningAsyncSubagents_NilRegistryIsNoop(t *testing.T) {
	store, _ := buildTree("root", 0)
	if n := killTree(t, store, nil, "root"); n != 0 { // must not panic
		t.Errorf("killed count = %d, want 0", n)
	}
}

func TestDescendantSessionIDs_ArbitraryDepth(t *testing.T) {
	store, ids := buildTree("root", 3)
	got, err := descendantSessionIDs(context.Background(), store, "root")
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{"root"}, ids...)
	if len(got) != len(want) {
		t.Fatalf("descendantSessionIDs = %v, want %v", got, want)
	}
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			t.Errorf("missing %s in %v", id, got)
		}
	}
}

func TestAbortSessionTree_CancelsRootAndEveryDescendant(t *testing.T) {
	root := "root"
	store, ids := buildTree(root, 2) // root -> c0 -> c1
	reg := task.NewRegistry(func() string { return t.TempDir() })
	cancelled := map[string]bool{}

	abortSessionTree(context.Background(), store, reg, func(id string) { cancelled[id] = true }, root)

	for _, id := range append([]string{root}, ids...) {
		if !cancelled[id] {
			t.Errorf("session %s was not cancelled; a descendant can have been auto-resumed on its own ctx, independent of the root's", id)
		}
	}
}

func TestAbortSessionTree_LeavesOtherSessionsAlone(t *testing.T) {
	rootA, idsA := buildTree("root-a", 1)
	rootB, idsB := buildTree("root-b", 1)
	for id, sess := range rootB.byID {
		rootA.byID[id] = sess
	}
	reg := task.NewRegistry(func() string { return t.TempDir() })
	cancelled := map[string]bool{}

	abortSessionTree(context.Background(), rootA, reg, func(id string) { cancelled[id] = true }, "root-a")

	if !cancelled["root-a"] || !cancelled[idsA[0]] {
		t.Error("session a and its descendant must be cancelled")
	}
	if cancelled["root-b"] || cancelled[idsB[0]] {
		t.Error("session b's tree must be untouched by aborting session a")
	}
}

func TestAbortSessionTree_NilCancelIsNoop(t *testing.T) {
	store, _ := buildTree("root", 1)
	reg := task.NewRegistry(func() string { return t.TempDir() })
	abortSessionTree(context.Background(), store, reg, nil, "root") // must not panic
}

func TestAbortSessionTree_WalkFailureStillCancelsTheNamedSessionOnly(t *testing.T) {
	store, _ := buildTree("root", 2)
	reg := task.NewRegistry(func() string { return t.TempDir() })
	cancelled := map[string]bool{}

	// "missing" has no entry in store.byID, so descendantSessionIDs's Get
	// fails; the named session was already cancelled before the walk was
	// even attempted (step 1), so the walk failure costs nothing but the
	// (unreachable anyway) descendants.
	abortSessionTree(context.Background(), store, reg, func(id string) { cancelled[id] = true }, "missing")

	if !cancelled["missing"] {
		t.Error("a session-tree resolution failure must still cancel the named session's own run")
	}
	if len(cancelled) != 1 {
		t.Errorf("cancelled = %v, want exactly {\"missing\"}", cancelled)
	}
}

// TestAbortSessionTree_KillsAndSuppressesBeforeCancellingDescendants is the
// regression test for the ordering bug this function's own doc comment
// explains: agent.Cancel(descendantID) can reach an in-flight async
// subagent's run through the SAME ledger agent-tool-async.go's RunWith
// registers in, racing its own waitAsyncAndNotify -> EnqueueTaskCompletion
// against Task.SuppressResume being set. Killing (and marking
// SuppressResume on) every task in the subtree BEFORE cancelling any
// descendant's own run closes that window. This fake cancel callback
// inspects the task's registry state AT THE MOMENT it is invoked for that
// descendant — if the kill pass ran first, as it must, the task
// is already Killed and SuppressResume is already set by then.
func TestAbortSessionTree_KillsAndSuppressesBeforeCancellingDescendants(t *testing.T) {
	root := "root"
	store, ids := buildTree(root, 1) // root -> c0
	reg := task.NewRegistry(func() string { return t.TempDir() })
	tk := runningTask(reg, "t-c0", ids[0], new(bool))

	var sawKilled, sawSuppressed bool
	cancel := func(id string) {
		if id == ids[0] {
			sawKilled = tk.State() == task.StateKilled
			sawSuppressed = tk.SuppressResume.Load()
		}
	}

	abortSessionTree(context.Background(), store, reg, cancel, root)

	if !sawKilled {
		t.Error("the descendant's own async task must already be Killed by the time its agent.Cancel fires")
	}
	if !sawSuppressed {
		t.Error("the descendant's own async task must already have SuppressResume set by the time its agent.Cancel fires")
	}
}

// TestAbortSessionTree_SuppressesTheNamedSessionsOwnTaskBeforeCancellingIt is
// the regression test for a second instance of the same race the test above
// covers for descendants: a lead session that launched `task async` readers
// itself owns tasks keyed by ITS OWN session ID, not just a descendant's.
// Cancelling the named session's run before killing its own async tasks
// would let that run unwind and release its busy lock; once idle, one of
// those tasks finishing on its own (unrelated to the cancellation) would
// auto-resume the session the abort just stopped, unless SuppressResume was
// already set on it. abortSessionTree's first kill pass must run BEFORE
// cancel(sessionID), not after.
func TestAbortSessionTree_SuppressesTheNamedSessionsOwnTaskBeforeCancellingIt(t *testing.T) {
	root := "root"
	store, _ := buildTree(root, 0) // just root, no descendants needed
	reg := task.NewRegistry(func() string { return t.TempDir() })
	tk := runningTask(reg, "t-root", root, new(bool))

	var sawKilled, sawSuppressed bool
	cancel := func(id string) {
		if id == root {
			sawKilled = tk.State() == task.StateKilled
			sawSuppressed = tk.SuppressResume.Load()
		}
	}

	abortSessionTree(context.Background(), store, reg, cancel, root)

	if !sawKilled {
		t.Error("the named session's own async task must already be Killed by the time agent.Cancel(sessionID) fires")
	}
	if !sawSuppressed {
		t.Error("the named session's own async task must already have SuppressResume set by the time agent.Cancel(sessionID) fires")
	}
}

// TestAbortSessionTree_SecondKillPassCatchesATaskSpawnedBetweenTheFirstPassAndCancel
// simulates the window abortSessionTree's second kill pass exists to narrow:
// a task that did not exist yet during the first pass (the named session's
// still-running turn spawned it between the first pass and cancel(sessionID)
// actually taking effect) is still caught once cancel runs, because the fake
// cancel here registers the task itself, and the function runs the kill pass
// again right after cancel(sessionID).
func TestAbortSessionTree_SecondKillPassCatchesATaskSpawnedBetweenTheFirstPassAndCancel(t *testing.T) {
	root := "root"
	store, _ := buildTree(root, 0)
	reg := task.NewRegistry(func() string { return t.TempDir() })

	var tk *task.Task
	cancel := func(id string) {
		if id == root {
			// Simulates the named session's turn spawning a new async
			// subagent in the brief window before it actually unwinds.
			tk = runningTask(reg, "t-late", root, new(bool))
		}
	}

	abortSessionTree(context.Background(), store, reg, cancel, root)

	if tk == nil {
		t.Fatal("test setup: cancel was never called for root")
	}
	if tk.State() != task.StateKilled {
		t.Error("a task spawned between the first kill pass and cancel(sessionID) must still be killed by the second pass")
	}
	if !tk.SuppressResume.Load() {
		t.Error("a task spawned between the first kill pass and cancel(sessionID) must still have SuppressResume set")
	}
}

// TestDescendantSessionIDs_ExcludesFlowStepSessions documents and locks in
// a structural fact this whole feature leans on: session.CreateFlowSession
// sets RootSessionID on a flow step's own session row but never
// ParentSessionID (unlike session.CreateTaskSession, which a real task
// subagent uses and which DOES set it) — flow steps are addressed by a
// shared root, not chained as parent/child, because parallel steps of one
// flow share that root and are siblings, not nested under one another. A
// flow step session therefore never surfaces as a "descendant" of the
// conversation it belongs to: descendantSessionIDs walks ParentSessionID
// chains, and the flow step's own chain is empty. So neither
// the kill passes nor abortSessionTree's per-descendant
// agent.Cancel can ever reach into a flow step session this way; a flow's
// own stop path (ControlFlow "cancel", called before either in
// handleSessionAbort) is what actually governs one.
func TestDescendantSessionIDs_ExcludesFlowStepSessions(t *testing.T) {
	root := "root"
	store, ids := buildTree(root, 1) // root -> c0, a real task subagent session
	// A flow step session: RootSessionID set (so Walk(TreeRoot=root) returns
	// it), but ParentSessionID left empty, exactly like CreateFlowSession.
	store.byID["flow-step-1"] = session.Session{ID: "flow-step-1", RootSessionID: root}

	got, err := descendantSessionIDs(context.Background(), store, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range got {
		if id == "flow-step-1" {
			t.Fatalf("descendantSessionIDs must not include a flow step session (ParentSessionID empty): got %v", got)
		}
	}
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	if !seen[root] || !seen[ids[0]] {
		t.Errorf("the real task subagent descendant must still be included: got %v", got)
	}
}

func TestDescendantSessionIDs_FromMidTreeExcludesAncestorAndSiblings(t *testing.T) {
	store, ids := buildTree("root", 3) // root -> c0 -> c1 -> c2
	got, err := descendantSessionIDs(context.Background(), store, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	if seen["root"] {
		t.Error("aborting a non-root session must not include its ancestor")
	}
	if !seen[ids[0]] || !seen[ids[1]] || !seen[ids[2]] {
		t.Errorf("missing descendants in %v", got)
	}
}

func TestAbortSessionTree_ReturnsKillCountAcrossBothPasses(t *testing.T) {
	root := "root"
	store, ids := buildTree(root, 1) // root -> c0
	reg := task.NewRegistry(func() string { return t.TempDir() })
	runningTask(reg, "t-root", root, new(bool))
	runningTask(reg, "t-c0", ids[0], new(bool))

	// The fake cancel spawns one more task, which only the second pass sees.
	cancel := func(id string) {
		if id == root {
			runningTask(reg, "t-late", root, new(bool))
		}
	}

	if n := abortSessionTree(context.Background(), store, reg, cancel, root); n != 3 {
		t.Errorf("abortSessionTree killed = %d, want 3 (two in the first pass, one in the second)", n)
	}
}

func TestAbortSessionTree_NilSessionsStillKillsTheNamedSessionsOwnTask(t *testing.T) {
	reg := task.NewRegistry(func() string { return t.TempDir() })
	var killed bool
	tk := runningTask(reg, "t-root", "root", &killed)
	cancelled := map[string]bool{}

	n := abortSessionTree(context.Background(), nil, reg, func(id string) { cancelled[id] = true }, "root") // must not panic

	if n != 1 || !killed || tk.State() != task.StateKilled || !tk.SuppressResume.Load() {
		t.Errorf("killed count = %d, killed = %v, state = %v, suppress = %v; want 1, true, Killed, true", n, killed, tk.State(), tk.SuppressResume.Load())
	}
	if len(cancelled) != 1 || !cancelled["root"] {
		t.Errorf("cancelled = %v, want exactly {\"root\"}", cancelled)
	}
}
