package agent

import (
	"context"
	"sync"

	"github.com/opencode-ai/opencode/internal/llm/tools"
)

// sessionTaskLimiters holds one tools.FlowTaskLimiter per ROOT session, keyed
// by RootSessionID, for the life of the process. Every turn is a fresh ctx,
// so the limiter must outlive a turn and be re-attached on each one; every
// turn and nested subagent of a conversation shares its one semaphore.
// Removed by ForgetSessionTaskLimit; never created without maxParallelTasks.
var sessionTaskLimiters sync.Map // map[string]*tools.FlowTaskLimiter

// sessionTaskLimiter returns the limiter for rootID, creating one with n
// slots on first use. Concurrent first calls race harmlessly — LoadOrStore
// keeps exactly one winner process-wide, and the loser's freshly built
// limiter is simply discarded.
func sessionTaskLimiter(rootID string, n int) *tools.FlowTaskLimiter {
	if existing, ok := lookupSessionTaskLimiter(rootID); ok {
		return existing
	}
	actual, _ := sessionTaskLimiters.LoadOrStore(rootID, tools.NewFlowTaskLimiter(n))
	return actual.(*tools.FlowTaskLimiter)
}

// lookupSessionTaskLimiter returns rootID's limiter without creating one.
func lookupSessionTaskLimiter(rootID string) (*tools.FlowTaskLimiter, bool) {
	v, ok := sessionTaskLimiters.Load(rootID)
	if !ok {
		return nil, false
	}
	return v.(*tools.FlowTaskLimiter), true
}

// ForgetSessionTaskLimit drops rootID's limiter. Called when the root
// session (or the whole tree rooted at it) is deleted; a no-op for any
// other ID, since the map only ever holds root IDs that configured
// maxParallelTasks.
func ForgetSessionTaskLimit(rootID string) {
	sessionTaskLimiters.Delete(rootID)
}

// installSessionTaskLimit returns ctx with a session-rooted task limiter
// attached when appropriate. The precedence is load-bearing:
//
//  1. ctx already carries a limiter (a flow's own, or one an ancestor run
//     attached) — keep it; it always wins.
//  2. ctx is a flow step (tools.StepScopedContext != nil) without one — leave
//     it alone: parallel steps share a RootSessionID, and a session-rooted
//     limiter would throttle them against each other for a cap never asked for.
//  3. rootSessionID already has a limiter — reuse it, so nesting cannot
//     multiply the cap. Its size was fixed when it was created: a later
//     config change or agent switch does not resize it.
//  4. Otherwise only the root run (isRootRun) may originate one, and only when
//     maxParallelTasks > 0; a subagent never invents a second cap.
func installSessionTaskLimit(ctx context.Context, rootSessionID string, isRootRun bool, maxParallelTasks int) context.Context {
	if tools.HasFlowTaskLimit(ctx) {
		return ctx
	}
	if tools.StepScopedContext(ctx) != nil {
		return ctx
	}
	if limiter, ok := lookupSessionTaskLimiter(rootSessionID); ok {
		return tools.WithFlowTaskLimiter(ctx, limiter)
	}
	if !isRootRun || maxParallelTasks <= 0 {
		return ctx
	}
	return tools.WithFlowTaskLimiter(ctx, sessionTaskLimiter(rootSessionID, maxParallelTasks))
}
