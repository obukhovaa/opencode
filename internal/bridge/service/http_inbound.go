package service

import (
	"fmt"
	"net/http"
	"time"

	"github.com/opencode-ai/opencode/internal/daemonmode"

	"github.com/opencode-ai/opencode/internal/bridge"
)

// handleInbound is the orchestrator-mediated-inbound entry point. The
// c2-agent orchestrator (or any future inbound-mediating peer) POSTs a
// pre-built bridge.Inbound JSON body here; the handler pushes the value
// onto the shared inbound channel using the same path adapters use
// internally — runInboundLoop drains, dispatchInbound resolves the
// binding, and the per-session dispatcher forwards to the agent.
//
// Auth: the API server's authMiddleware (HTTP Basic, OPENCODE_SERVER_PASSWORD)
// wraps every /router/* route. This handler does NOT re-implement that
// check — when authMiddleware is bypassed because the server runs with no
// password (development), the bridge endpoint follows the same posture
// as every other /router/* route.
//
// Backpressure: the shared inboundCh is buffered (default 64). A normal
// adapter-driven inbound that finds the channel full back-pressures the
// adapter's pump goroutine (sendInboundWithBackpressure) — the platform's
// own retry then re-delivers. An HTTP forward has no such symmetry: if
// we blocked the request, the orchestrator's per-request worker would
// stall. So we offer the inbound non-blocking and return 429 on a full
// channel, instructing the orchestrator to retry. The orchestrator's
// forward path (Phase E) handles 5xx + 4xx + 429 uniformly with its
// single-retry policy.
//
// Pool mode: an inbound for a session no live interactive step in this
// process owns gets 409 {sessionNotOwned: true} and is not enqueued.
// Retrying cannot succeed, so the orchestrator should not retry it.
const inboundBodyLimit = 40 << 20

// The sole Service in a process shares these slots across sessions. An unknown
// length must acquire before any read; discovering a small body comes too late.
var inboundBodySlots = make(chan struct{}, 4)

func (s *Service) handleInbound(w http.ResponseWriter, r *http.Request) {
	releaseSlot := func() {}
	if r.ContentLength < 0 || r.ContentLength > 1<<20 || len(r.TransferEncoding) != 0 {
		select {
		case inboundBodySlots <- struct{}{}:
			held := true
			releaseSlot = func() {
				if held {
					<-inboundBodySlots
					held = false
				}
			}
			defer releaseSlot()
		default:
			writeInboundSaturated(w)
			return
		}
	}
	var in bridge.Inbound
	if err := readJSON(r, &in, inboundBodyLimit); err != nil {
		writeBodyError(w, err)
		return
	}
	if in.Peer.Channel == "" || in.Peer.Identity == "" || in.Peer.PeerID == "" {
		writeAPIError(w, http.StatusBadRequest, "peer.channel, peer.identity, peer.peerId are required")
		return
	}
	if msg := validateInboundBody(in); msg != "" {
		writeAPIError(w, http.StatusBadRequest, msg)
		return
	}
	replay, full := s.prepareAttachmentInput(r.Context(), &in)
	if replay {
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
		return
	}
	if full {
		writeInboundSaturated(w)
		return
	}
	handedOff := false
	defer func() {
		if !handedOff && in.AttachmentFailed != nil {
			in.AttachmentFailed()
		}
	}()
	defer func() {
		if !handedOff {
			in.ReleaseAttachments()
		}
	}()
	releaseSlot()
	if in.ReceivedAt == 0 {
		in.ReceivedAt = time.Now().UnixMilli()
	}

	if s.poolMode {
		owned, err := s.ownsInboundSession(r.Context(), in.Peer)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "inbound ownership check failed")
			return
		}
		if !owned {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":           "no live interactive flow step owns this peer's session",
				"sessionNotOwned": true,
			})
			return
		}
	}

	if !daemonmode.Process.Start() {
		writeAPIError(w, http.StatusServiceUnavailable, "daemon is restarting")
		return
	}
	in.DaemonAdmissionReserved = daemonmode.Enabled()
	select {
	case s.inboundCh <- in:
		handedOff = true
		if in.AttachmentAccepted != nil {
			in.AttachmentAccepted()
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	case <-r.Context().Done():
		daemonmode.Process.Done()
		// Client cancelled mid-enqueue — don't write a body, the
		// response is moot.
		return
	default:
		daemonmode.Process.Done()
		// Channel full. Return a machine-readable 429 with Retry-After
		// so the orchestrator's retry policy is actionable.
		writeInboundSaturated(w)
	}
}

// validateInboundBody checks that an inbound carries either a messages
// batch or text/attachments, never both and never neither, and that every
// batch entry has a non-empty id and text or files. A notice carries text
// only: a batch would close a pending question unanswered. It returns "" for
// a valid body.
func validateInboundBody(in bridge.Inbound) string {
	if in.Source == bridge.InboundSourceNotice && (len(in.Messages) > 0 || len(in.Attachments) > 0) {
		return "notice inbound must carry text only"
	}
	if in.QuestionRequestID != "" && (len(in.Messages) > 0 || in.Text == "" && len(in.Attachments) == 0) {
		return "request-bound question reply must carry text or attachments"
	}
	if len(in.Messages) > 0 {
		if in.Text != "" || len(in.Attachments) > 0 {
			return "inbound must carry either messages or text/attachments, not both"
		}
		for i, m := range in.Messages {
			if m.ID == "" || m.Text == "" && len(m.Attachments) == 0 {
				return fmt.Sprintf("messages[%d] must carry a non-empty id and text or attachments", i)
			}
		}
		return ""
	}
	if in.Text == "" && len(in.Attachments) == 0 {
		return "inbound must carry text, attachments or messages"
	}
	return ""
}

func writeInboundSaturated(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"error": "inbound dispatcher full", "retryAfterSeconds": 1, "dispatcherSaturated": true,
	})
}
