package service

import (
	"context"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/task"
)

// cancelOutcome is what cancelSession stopped.
type cancelOutcome struct {
	// runCancelled is true when a run was in flight and got cancelled.
	runCancelled bool
	// dropped counts the user messages that were waiting to run.
	dropped int
	// tasksKilled counts the background tasks (bash, subagent, monitor)
	// that were running for the session.
	tasksKilled int
}

// cancelSession stops everything that would run on sessionID: the messages
// waiting in the app's queue and the session's dispatcher, the in-flight run
// (on any agent instance — Cancel reaches the holder through the global
// session ledger), and the session's background tasks. The queues are
// drained and the dispatcher's epoch bumped before the cancel: the cancel
// frees the session, and a message still queued would start a new run in
// that window. Like HTTP abort, `task async` subagents of the whole session
// subtree are killed with SuppressResume before the run is cancelled.
func (s *Service) cancelSession(sessionID string) cancelOutcome {
	var out cancelOutcome
	if sessionID == "" || s.app == nil {
		return out
	}
	out.dropped += s.app.StopSessionQueue(sessionID)
	s.dispatchMu.Lock()
	d := s.dispatchers[sessionID]
	s.dispatchMu.Unlock()
	if d != nil {
		out.dropped += d.abortQueued()
	}
	var cancel func(string)
	if ag := s.app.ActiveAgent(); ag != nil {
		out.runCancelled = ag.IsSessionBusy(sessionID)
		// Only busy sessions: an idle one has no run to cancel.
		cancel = func(id string) {
			if ag.IsSessionBusy(id) {
				ag.Cancel(id)
			}
		}
	}
	out.tasksKilled = s.app.AbortSessionTree(context.Background(), sessionID, cancel)
	// Bash/monitor tasks (and anything else) of the session and its direct
	// children, as before; the async subagents are already killed above.
	out.tasksKilled += task.KillSession(task.GlobalRegistry(), sessionID)
	if out.runCancelled || out.dropped > 0 || out.tasksKilled > 0 {
		logging.Info("bridge: session cancelled",
			"session", sessionID, "run_cancelled", out.runCancelled,
			"dropped_messages", out.dropped, "tasks_killed", out.tasksKilled)
	}
	return out
}

// abortQueued drops every inbound waiting in the dispatcher and makes a
// message that is already waiting out a busy session give up. It returns the
// number of user messages dropped; a dropped heartbeat turn releases its
// claim so the next beat can be queued.
func (d *sessionDispatch) abortQueued() int {
	n, _ := d.abortQueuedIDs()
	return n
}

// abortQueuedIDs is abortQueued that also returns the ids of the message
// batches the dropped inbounds were joined from (bridge.Inbound.MessageIDs).
func (d *sessionDispatch) abortQueuedIDs() (int, []string) {
	d.abortEpoch.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	var ids []string
	count := func(in bridge.Inbound) {
		in.ReleaseAttachments()
		daemonmode.Process.Done()
		if in.Heartbeat != nil {
			d.heartbeatQueued.Store(false)
			return
		}
		n++
		ids = append(ids, in.MessageIDs...)
	}
	for _, in := range d.overflow {
		count(in)
	}
	d.overflow = nil
	if d.stop.Load() {
		// close() drained and closed d.inbound under mu.
		return n, ids
	}
	for {
		select {
		case in := <-d.inbound:
			count(in)
		default:
			return n, ids
		}
	}
}
