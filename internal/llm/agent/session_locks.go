package agent

import (
	"sort"
	"sync"

	"github.com/opencode-ai/opencode/internal/daemonmode"
)

// globalSessionSlots is the process-wide session-run ledger. Every
// agent.Service instance — primary agents, per-step flow agents, task
// subagent instances — claims a session's slot here before starting a Run,
// so the one-Run-per-session invariant holds across instances, not just
// within one. Values are either a context.CancelFunc (a live Run's cancel)
// or cronLock (the cron scheduler's synthetic-commit lock).
//
// Rationale: the per-instance activeRequests map used to be the only
// ledger, but a session's Run and its observers do not always share an
// instance. In flow mode a step's session runs on a per-step agent
// instance while task auto-resume, cron, and the bridge consult a
// different one (the active/primary agent) — their busy checks were
// guaranteed false-negatives, letting a second Run interleave the same
// session's message log (GENAI-239). The per-instance map remains for
// instance-scoped concerns (Cancel bookkeeping, IsBusy, summarize slots);
// mutual exclusion lives here.
var globalSessionSlots sync.Map

// sessionRunCancels maps a session to the function that cancels its live Run
// with a cause (func(cause error)). Like the global ledger it spans agent
// instances, so CancelWithCause reaches a run held by another instance. An
// entry lives exactly as long as its Run owns the session's slot.
var sessionRunCancels sync.Map
var toolPolicyMu sync.Mutex

// SessionBusy reports whether any agent instance currently holds the
// session's run slot (an in-flight Run or the cron scheduler's lock).
// This is the process-wide truth; prefer it over Service.IsSessionBusy
// when the caller doesn't know which instance owns the session.
func SessionBusy(sessionID string) bool {
	_, busy := globalSessionSlots.Load(sessionID)
	return busy
}

// acquireSessionSlot atomically claims the session's run slot. Returns
// false when another holder — on any instance — already owns it. The
// LoadOrStore also closes the check-then-store race the old per-instance
// gate had between IsSessionBusy and activeRequests.Store.
func acquireSessionSlot(sessionID string, holder any) bool {
	toolPolicyMu.Lock()
	defer toolPolicyMu.Unlock()
	if !daemonmode.Process.Start() {
		return false
	}
	_, loaded := globalSessionSlots.LoadOrStore(sessionID, holder)
	if loaded {
		daemonmode.Process.Done()
	}
	return !loaded
}

// releaseSessionSlot frees the slot. Callers MUST hold it (a successful
// acquireSessionSlot) — the delete is unconditional.
func releaseSessionSlot(sessionID string) { releaseSessionSlotThen(sessionID, nil) }

func releaseSessionSlotThen(sessionID string, after func()) {
	if _, held := globalSessionSlots.LoadAndDelete(sessionID); held {
		defer daemonmode.Process.Done()
	}
	// The session is free for an auto-resume but its previous admission
	// still keeps the daemon running until the successor is admitted.
	if after != nil {
		after()
	}
}

// cronLockHeld reports whether the cron scheduler currently holds ANY
// session's slot. Service.IsBusy needs this because moving the sentinel into
// the global ledger took it out of the per-instance activeRequests map that
// IsBusy ranges over — without it, a session locked for cron's synthetic
// commit would read as idle from the instance the cron scheduler locked it
// through (app.ActiveAgent()), which is a regression against the pre-ledger
// behaviour that gated Update() and the TUI busy indicators.
//
// The Range is over a map that holds one entry per in-flight run — single
// digits in practice — so this is cheap enough for the TUI's per-render call.
func cronLockHeld() bool {
	held := false
	globalSessionSlots.Range(func(_, v any) bool {
		if _, ok := v.(cronLock); ok {
			held = true
			return false
		}
		return true
	})
	return held
}

// WithIdleToolPolicy excludes new runs while a live tool policy is replaced.
func WithIdleToolPolicy(update func() error) error {
	toolPolicyMu.Lock()
	defer toolPolicyMu.Unlock()
	busy := false
	globalSessionSlots.Range(func(_, _ any) bool { busy = true; return false })
	if busy {
		return ErrAgentBusy
	}
	return update()
}

// WithIdleSession excludes new turns on sessionID while a lifecycle mutation is
// applied. Other conversations may continue running; unlike a tool-policy
// replacement, releasing one bridge binding does not need process-wide idleness.
func WithIdleSession(sessionID string, update func() error) error {
	toolPolicyMu.Lock()
	defer toolPolicyMu.Unlock()
	if _, busy := globalSessionSlots.Load(sessionID); busy {
		return ErrSessionBusy
	}
	return update()
}

// BusySessionIDs is a bounded-by-active-work snapshot, independent of the
// historical session table. Missing entries in status maps mean idle.
func BusySessionIDs() []string {
	ids := []string{}
	globalSessionSlots.Range(func(key, value any) bool {
		if id, ok := key.(string); ok && id != "" {
			ids = append(ids, id)
		}
		return true
	})
	sort.Strings(ids)
	return ids
}
