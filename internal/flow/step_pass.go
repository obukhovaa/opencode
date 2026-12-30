package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/logging"
)

// ErrStepSuperseded is the cancellation cause of a step pass that a
// `cycle: true` rule replaced: the flow went back and entered the same step
// again while this pass was still running. The pass is dropped without an
// outcome (no row, no state, no rules, no fallback); the new pass reports for
// the step.
var ErrStepSuperseded = errors.New("step superseded by a newer pass")

const (
	// defaultSupersedeWait bounds how long a new pass waits for the ones it
	// replaced. A cancelled model stream, MCP call or command returns at once;
	// what is left is cleanup on fresh deadlines of up to 5 s each (finish
	// marker, interactive unbind), so 30 s only runs out on a tool that
	// ignores its ctx. Prefer failing then over two passes on one session.
	defaultSupersedeWait = 30 * time.Second
	supersedePoll        = 20 * time.Millisecond
)

// stepPass is one admitted entry of a step in a run. Exactly one of
// settle (the pass reports its outcome) and supersede (a newer pass drops it)
// wins, so an outcome is never half-reported.
type stepPass struct {
	iteration int
	cancel    context.CancelCauseFunc
	done      chan struct{} // closed once the pass can no longer write anything

	mu         sync.Mutex
	settled    bool
	superseded bool
}

type stepPassKey struct{}

func newStepPass(ctx context.Context, iteration int) (context.Context, *stepPass) {
	p := &stepPass{iteration: iteration, done: make(chan struct{})}
	ctx, p.cancel = context.WithCancelCause(ctx)
	return context.WithValue(ctx, stepPassKey{}, p), p
}

// finish marks the pass as gone. Called once, when its goroutine returns.
func (p *stepPass) finish() {
	p.cancel(nil)
	close(p.done)
}

// supersede cancels the pass's whole step ctx, unless the pass is already
// reporting its outcome: that one ended on its own and is left to finish.
func (p *stepPass) supersede() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settled {
		return false
	}
	p.superseded = true
	p.cancel(ErrStepSuperseded)
	return true
}

// settleStepPass claims the right to report the outcome of ctx's pass. False
// means a newer pass superseded it, and the caller must return without writing
// the row, publishing a state or enqueueing work. Once true it stays true, so
// nested outcome paths may call it again.
func settleStepPass(ctx context.Context, stepID string) bool {
	p, _ := ctx.Value(stepPassKey{}).(*stepPass)
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.superseded {
		logging.Info("Flow step pass superseded; dropping it without an outcome", "step", stepID, "iteration", p.iteration)
		return false
	}
	p.settled = true
	return true
}

// stepPassSuperseded reports whether a newer pass replaced ctx's pass. It
// reads the pass rather than the ctx cause, which an earlier cancellation of
// the run may already hold.
func stepPassSuperseded(ctx context.Context) bool {
	p, _ := ctx.Value(stepPassKey{}).(*stepPass)
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.superseded
}

// stepPasses holds a run's unfinished passes by step session. Only the run's
// scheduler goroutine uses it, so it needs no lock.
type stepPasses map[string][]*stepPass

// unfinished returns the session's passes that have not returned yet. It is a
// list and not the latest one: a pass that ignored its cancellation outlives
// the pass that gave up waiting for it, and the next one must wait for it too.
func (m stepPasses) unfinished(sessionID string) []*stepPass {
	live := slices.DeleteFunc(slices.Clone(m[sessionID]), func(p *stepPass) bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	})
	m[sessionID] = live
	return slices.Clone(live)
}

func (m stepPasses) add(sessionID string, p *stepPass) {
	m[sessionID] = append(m.unfinished(sessionID), p)
}

// waitForPasses blocks until every earlier pass has returned and the session's
// run slot is free: the agent releases the slot shortly after the terminal
// event the pass returns on. It gives up after limit, or when ctx ends.
func waitForPasses(ctx context.Context, stepID, sessionID string, earlier []*stepPass, limit time.Duration) error {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	notStopped := func() error {
		return fmt.Errorf("step %q cannot start again: its earlier pass did not stop within %s", stepID, limit)
	}
	for _, p := range earlier {
		select {
		case <-p.done:
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return notStopped()
		}
	}
	for agentpkg.SessionBusy(sessionID) {
		select {
		case <-time.After(supersedePoll):
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return notStopped()
		}
	}
	return ctx.Err()
}
