package app

import (
	"context"

	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/task"
)

// AbortSessionTree stops a session's whole subtree: every running `task async`
// subagent in it (marked SuppressResume first), the named session's run, and
// every descendant's run. cancel cancels one session's run (nil: runs are not
// cancelled). Returns how many async subagents it killed. The walk ignores
// ctx cancellation: an abort must finish even if the caller went away.
func (app *App) AbortSessionTree(ctx context.Context, sessionID string, cancel func(string)) int {
	return abortSessionTree(context.WithoutCancel(ctx), app.Sessions, task.GlobalRegistry(), cancel, sessionID)
}

// abortSessionTree runs these steps, in this order:
//
//  1. Resolve the subtree once (descendantSessionIDs); on error, or with nil
//     sessions, fall back to [sessionID].
//  2. Kill every running `task async` subagent in it, SuppressResume first.
//  3. cancel(sessionID).
//  4. Kill pass again.
//  5. cancel every other descendant.
//
// The order exists because an async task must carry SuppressResume before the
// session it would resume can go idle; otherwise its completion auto-resumes
// the session the abort just stopped. The second kill pass NARROWS the window
// for a task spawned meanwhile, it does not close it: a spawn whose subagent
// run started before that pass but whose reg.Register (agent-tool-async.go,
// after RunWith) lands after it is still missed. Returns the kills made.
func abortSessionTree(ctx context.Context, sessions session.Service, reg task.Registry, cancel func(string), sessionID string) int {
	ids := []string{sessionID}
	if sessions != nil {
		resolved, err := descendantSessionIDs(ctx, sessions, sessionID)
		if err != nil {
			logging.Warn("session abort: resolve session tree failed; stopping only the named session", "session", sessionID, "err", err)
		} else {
			ids = resolved
		}
	}
	killed := killRunningAsyncSubagents(reg, ids)
	if cancel != nil {
		cancel(sessionID)
	}
	killed += killRunningAsyncSubagents(reg, ids)
	if cancel == nil {
		return killed
	}
	for _, id := range ids {
		if id != sessionID {
			cancel(id)
		}
	}
	return killed
}

// descendantSessionIDs returns sessionID and every session beneath it in the
// conversation tree, arbitrarily deep. Not task.ScopeSessionAndChildren, which
// is one level only so a flow step never reaches a sibling's work; an abort
// has no sibling to protect. Flow step sessions are not reached:
// CreateFlowSession sets no ParentSessionID.
func descendantSessionIDs(ctx context.Context, sessions session.Service, sessionID string) ([]string, error) {
	sess, err := sessions.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	rootID := sess.RootSessionID
	if rootID == "" {
		rootID = sess.ID
	}
	children := map[string][]string{}
	if err := sessions.Walk(ctx, session.PageOptions{TreeRoot: rootID}, func(row session.Session) error {
		children[row.ParentSessionID] = append(children[row.ParentSessionID], row.ID)
		return nil
	}); err != nil {
		return nil, err
	}
	ids := []string{sessionID}
	for i := 0; i < len(ids); i++ {
		ids = append(ids, children[ids[i]]...)
	}
	return ids, nil
}

// killRunningAsyncSubagents kills every running, non-flow-owned `task`-kind
// task owned by one of ids, marking each one's Task.SuppressResume BEFORE
// killing it so its completion does not auto-resume the session it belongs
// to. Returns how many kills succeeded; a no-op (0) when reg is nil.
// Idempotent for a task already not running.
//
// Best-effort: a registry.ListBySession/Kill race (a task finishing on its
// own between the snapshot and the kill) is the pre-existing, accepted
// behavior of taskstop and is not specific to this path.
func killRunningAsyncSubagents(reg task.Registry, ids []string) int {
	if reg == nil {
		return 0
	}
	killed := 0
	for _, id := range ids {
		for _, t := range reg.ListBySession(id) {
			if t.Kind != task.KindTask || t.FlowOwned || t.State() != task.StateRunning {
				continue
			}
			// The whole session was told to stop; a killed completion
			// must not auto-resume it — see Task.SuppressResume.
			t.SuppressResume.Store(true)
			if err := reg.Kill(t.ID); err != nil {
				logging.Warn("session abort: kill async subagent failed", "session", id, "task", t.ID, "err", err)
				continue
			}
			killed++
		}
	}
	return killed
}
