package service

import (
	"context"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"github.com/opencode-ai/opencode/internal/logging"
)

// noticeHoldPollInterval is how often a session's watcher looks for its
// question to be settled, by any means: an answer, a cancelled or closed
// question, a stopped turn.
const noticeHoldPollInterval = 50 * time.Millisecond

// heldNoticeCap bounds the notices held for one session; the oldest are
// dropped first.
const heldNoticeCap = interactiveInboundBufferCap

// questionOpen reports whether a question the session's person can answer
// is waiting. A router entry whose request is no longer live (settled
// outside the router) does not count.
func (r *QuestionRouter) questionOpen(sessionID string) bool {
	if r.svc == nil || r.svc.app == nil || r.svc.app.Questions == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.pending[sessionID] != nil
	}
	for _, req := range r.svc.app.Questions.List() {
		if req.SessionID == sessionID {
			return true
		}
	}
	return false
}

// holdNotice keeps a notice back while a question is open for the session,
// or while earlier notices of the session still wait, so notices reach the
// agent in the order they arrived. It reports whether the notice was held.
// A held notice is delivered by the session's watcher once no question is
// open, as ordinary input (deliverNotice), never as an answer.
func (r *QuestionRouter) holdNotice(sessionID string, in bridge.Inbound) bool {
	r.mu.Lock()
	watching := r.heldWatch[sessionID]
	r.mu.Unlock()
	if !watching && !r.questionOpen(sessionID) {
		return false
	}
	r.mu.Lock()
	if r.heldNotices == nil {
		r.heldNotices = map[string][]bridge.Inbound{}
		r.heldWatch = map[string]bool{}
	}
	held := append(r.heldNotices[sessionID], in)
	var dropped []bridge.Inbound
	if over := len(held) - heldNoticeCap; over > 0 {
		dropped = append(dropped, held[:over]...)
		held = held[over:]
	}
	r.heldNotices[sessionID] = held
	start := !r.heldWatch[sessionID]
	r.heldWatch[sessionID] = true
	r.mu.Unlock()
	for _, d := range dropped {
		d.ReleaseAttachments()
	}
	if len(dropped) > 0 {
		logging.Warn("bridge: held notices over the cap were dropped", "session", sessionID, "dropped", len(dropped))
	}
	if start {
		ctx := context.Background()
		if r.svc != nil && r.svc.ctx != nil {
			ctx = r.svc.ctx
		}
		go r.watchHeldNotices(ctx, sessionID)
	}
	logging.Info("bridge: notice held while a question is pending", "session", sessionID)
	return true
}

// watchHeldNotices delivers the session's held notices, oldest first, once
// no question is open. A question registered before they are delivered
// holds them again; a notice never answers it.
func (r *QuestionRouter) watchHeldNotices(ctx context.Context, sessionID string) {
	ticker := time.NewTicker(noticeHoldPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.mu.Lock()
			held := r.heldNotices[sessionID]
			delete(r.heldNotices, sessionID)
			delete(r.heldWatch, sessionID)
			r.mu.Unlock()
			for _, in := range held {
				in.ReleaseAttachments()
			}
			return
		case <-ticker.C:
		}
		if r.questionOpen(sessionID) {
			continue
		}
		r.mu.Lock()
		held := r.heldNotices[sessionID]
		delete(r.heldNotices, sessionID)
		if len(held) == 0 {
			delete(r.heldWatch, sessionID)
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		for _, in := range held {
			r.svc.deliverNotice(ctx, sessionID, in)
		}
	}
}

// deliverNotice hands a released notice to the same ordinary input path a
// plain message takes after the question routing.
func (s *Service) deliverNotice(ctx context.Context, sessionID string, in bridge.Inbound) {
	defer func() { in.ReleaseAttachments() }()
	if !daemonmode.Process.Start() {
		logging.Warn("bridge: held notice dropped, the daemon is restarting", "session", sessionID)
		return
	}
	defer daemonmode.Process.Done()
	s.routeOrdinaryInput(ctx, sessionID, &in)
}
