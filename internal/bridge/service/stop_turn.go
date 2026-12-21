package service

import (
	"context"
	"errors"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/store"
	"github.com/opencode-ai/opencode/internal/inbox"
	"github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/task"
)

// stopWait bounds how long StopTurn waits for the cancelled run to end before
// it answers "stopping". A code constant on purpose, not a config key; it is
// a variable only so tests can shorten it.
var stopWait = 10 * time.Second

// stoppingFrameWait bounds how long a stop that answered "stopping" keeps
// waiting for the run to end, so the stopped frame can still be sent.
const stoppingFrameWait = 30 * time.Minute

// stopPollInterval is how often StopTurn looks at whether the run's slot has
// been released.
const stopPollInterval = 10 * time.Millisecond

// stoppedQuestionNote is the question tool result a pending question gets when
// the person stops the turn that asked it.
const stoppedQuestionNote = "The user stopped this turn before answering this question."

// ErrNoBinding is returned by StopTurn when the peer has no binding to a
// session this process owns.
var ErrNoBinding = errors.New("bridge: no binding for the peer")

// StopTurnResult is what StopTurn answers.
type StopTurnResult struct {
	// Outcome is bridge.StopOutcomeStopped, StopOutcomeNothingRunning or
	// StopOutcomeStopping.
	Outcome string `json:"outcome"`
	// DroppedMessageIDs are the ids of the inbound messages (Inbound.Messages)
	// the stop dropped unread. Never nil.
	DroppedMessageIDs []string `json:"droppedMessageIds"`
}

// StopTurn ends the current turn of the session bound to peer and leaves
// everything else as it was: the binding, the session and an interactive flow
// step stay usable, and the next message starts a new run.
//
// In this order, as cancelSession does for /stop: the input waiting for the
// session is dropped (the app queue, the dispatcher's queue and the session's
// inbox, whose delivery hook stays), a pending question is closed unanswered,
// and the run is cancelled with agent.ErrTurnStopped as its cause, together
// with the session's async subagents and background tasks. The queues go
// first so a waiting message cannot start a run in the window the cancel
// opens. StopTurn then waits, up to stopWait, until the run has ended and its
// progress card has been closed as stopped, and sends one stopped frame to the
// peer after the run's last frame. Past stopWait it answers "stopping" and
// sends the frame when the run ends.
//
// It returns ErrNoBinding when peer is not bound, or its session is not one
// this process owns (pool mode).
func (s *Service) StopTurn(ctx context.Context, peer bridge.PeerRef, requestID string) (StopTurnResult, error) {
	res := StopTurnResult{DroppedMessageIDs: []string{}}
	binding, err := s.store.GetBinding(ctx, s.projectID, peer.Channel, peer.Identity, peer.PeerID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && binding.SessionID == "") {
		return res, ErrNoBinding
	}
	if err != nil {
		return res, err
	}
	if s.poolMode && !s.ownsBoundSession(ctx, binding.SessionID) {
		return res, ErrNoBinding
	}
	sessionID := binding.SessionID

	var dropped int
	var ids []string
	if s.app != nil {
		dropped += s.app.StopSessionQueue(sessionID)
	}
	s.dispatchMu.Lock()
	d := s.dispatchers[sessionID]
	s.dispatchMu.Unlock()
	var handling <-chan struct{}
	if d != nil {
		handling = d.handlingDone()
		n, dispatcherIDs := d.abortQueuedIDs()
		dropped += n
		ids = append(ids, dispatcherIDs...)
	}
	inboxItems := s.sessionInbox().Drop(sessionID)
	dropped += len(inboxItems)
	for _, it := range inboxItems {
		if it.Failed != nil {
			it.Failed()
		}
		if it.Release != nil {
			it.Release()
		}
		if id := itemMessageID(it); id != "" {
			ids = append(ids, id)
		}
	}
	res.DroppedMessageIDs = dedupeIDs(ids)

	// Snapshot before closing the question or walking descendants. Either
	// can allow the old run to exit and a new one to claim the same session.
	var ag agent.Service
	if s.app != nil {
		ag = s.app.ActiveAgent()
	}
	tracker, tracked := ag.(interface {
		CurrentRun(string) (context.CancelCauseFunc, <-chan struct{})
	})
	var stopRun context.CancelCauseFunc
	var done <-chan struct{}
	if tracked {
		stopRun, done = tracker.CurrentRun(sessionID)
	}
	runCancelled := stopRun != nil || (!tracked && ag != nil && ag.IsSessionBusy(sessionID))
	questionClosed := s.questionRouter != nil && s.questionRouter.interruptPending(sessionID)

	var cancel func(string)
	if ag != nil {
		cancel = func(id string) {
			if id == sessionID && tracked {
				if stopRun != nil {
					stopRun(agent.ErrTurnStopped)
				}
				return
			}
			if !ag.IsSessionBusy(id) {
				return
			}
			if cc, ok := ag.(agent.CauseCanceller); ok {
				cc.CancelWithCause(id, agent.ErrTurnStopped)
				return
			}
			ag.Cancel(id)
		}
	}
	tasksKilled := 0
	if s.app != nil {
		tasksKilled = s.app.AbortSessionTree(context.Background(), sessionID, cancel)
	}
	tasksKilled += task.KillSession(task.GlobalRegistry(), sessionID)

	if !runCancelled && dropped == 0 && tasksKilled == 0 && !questionClosed && handling == nil {
		res.Outcome = bridge.StopOutcomeNothingRunning
		s.sendStoppedFrame(ctx, peer, sessionID, requestID, res)
		return res, nil
	}
	logging.Info("bridge: turn stopped",
		"session", sessionID, "run_cancelled", runCancelled, "dropped", dropped,
		"dropped_message_ids", len(res.DroppedMessageIDs), "tasks_killed", tasksKilled,
		"question_closed", questionClosed, "request_id", requestID)

	waitAgent := ag
	if tracked {
		waitAgent = nil // use the captured run, never poll its successor
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, stopWait)
	ended := awaitRunEnd(waitCtx, waitAgent, sessionID, done, handling)
	cancelWait()
	if ended {
		res.Outcome = bridge.StopOutcomeStopped
		s.sendStoppedFrame(ctx, peer, sessionID, requestID, res)
		return res, nil
	}

	res.Outcome = bridge.StopOutcomeStopping
	frame := StopTurnResult{Outcome: bridge.StopOutcomeStopped, DroppedMessageIDs: res.DroppedMessageIDs}
	s.launchSupervised("stop-turn-frame/"+sessionID, func(bg context.Context) {
		waitCtx, cancelWait := context.WithTimeout(bg, stoppingFrameWait)
		defer cancelWait()
		if !awaitRunEnd(waitCtx, waitAgent, sessionID, done, handling) {
			logging.Warn("bridge: stopped run did not end; no stopped frame sent",
				"session", sessionID, "request_id", requestID)
			return
		}
		s.sendStoppedFrame(bg, peer, sessionID, requestID, frame)
	})
	return res, nil
}

// awaitRunEnd waits until the session's run slot is free and the dispatcher
// call that was handling the run (handling, nil for none) has returned, which
// is after it closed the run's progress card. It reports false when ctx ends
// first.
func awaitRunEnd(ctx context.Context, ag agent.Service, sessionID string, done, handling <-chan struct{}) bool {
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return false
		}
	}
	tick := time.NewTicker(stopPollInterval)
	defer tick.Stop()
	for ag != nil && ag.IsSessionBusy(sessionID) {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	if handling == nil {
		return true
	}
	select {
	case <-handling:
		return true
	case <-ctx.Done():
		return false
	}
}

// sendStoppedFrame tells the peer's adapter, when it relays frames, that its
// stop request settled. Best-effort: the stop's HTTP answer carries the same
// outcome.
func (s *Service) sendStoppedFrame(ctx context.Context, peer bridge.PeerRef, sessionID, requestID string, res StopTurnResult) {
	notifier, ok := s.Adapter(peer.Channel, peer.Identity).(bridge.TurnStopNotifier)
	if !ok {
		return
	}
	sendCtx, cancel := context.WithTimeout(bridge.ContextWithSessionID(context.WithoutCancel(ctx), sessionID), 5*time.Second)
	defer cancel()
	if err := notifier.SendStopped(sendCtx, peer, requestID, res.Outcome, res.DroppedMessageIDs); err != nil {
		logging.Warn("bridge: stopped frame failed", "session", sessionID, "peer", peer.PeerID, "request_id", requestID, "err", err)
	}
}

func dedupeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// sessionInbox is the inbox interactive sessions queue reviewer input in.
func (s *Service) sessionInbox() *inbox.Box {
	if s.questionRouter != nil {
		return s.questionRouter.box()
	}
	return inbox.Default()
}

// interruptPending closes the session's pending question as unanswered and
// reports whether there was one.
func (r *QuestionRouter) interruptPending(sessionID string) bool {
	r.mu.Lock()
	p, ok := r.pending[sessionID]
	if ok {
		delete(r.pending, sessionID)
	}
	r.mu.Unlock()
	if !ok {
		return false
	}
	if r.svc.app != nil && r.svc.app.Questions != nil {
		if err := r.svc.app.Questions.Unanswered(p.requestID, stoppedQuestionNote); err != nil {
			logging.Warn("bridge: closing question as unanswered on a turn stop failed",
				"session", sessionID, "reqID", p.requestID, "err", err)
		}
	}
	return true
}
