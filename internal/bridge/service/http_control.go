package service

import (
	"errors"
	"net/http"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/logging"
)

// controlKindStopTurn is the only control request kind: stop the current turn
// of the session a peer is bound to (Service.StopTurn).
const controlKindStopTurn = "stop_turn"

// Error codes of POST /router/control. They are a contract: the orchestrator
// tells a no_binding answer from a pod that has no such route at all (a plain
// 404) by the code, so none of them may change.
const (
	controlErrNoBinding   = "no_binding"
	controlErrUnknownKind = "unknown_kind"
	controlErrBadRequest  = "bad_request"
)

// controlRequest is the body of POST /router/control. Peer has the form
// /router/inbound's body carries it in.
type controlRequest struct {
	Kind      string         `json:"kind"`
	Peer      bridge.PeerRef `json:"peer"`
	RequestID string         `json:"requestId"`
}

func writeControlError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// handleControl is the typed-request entry point beside /router/inbound: a
// request that is not a chat message, so it needs no chat command allowlist
// and posts no chat reply. Auth is the API server's authMiddleware, as for
// every /router/* route.
//
//	200 {"outcome": "...", "droppedMessageIds": [...]}  the request was carried out
//	404 {"error": "no_binding"}   the peer is not bound, or its session is not owned here
//	400 {"error": "unknown_kind"} a kind this pod does not know
//	400 {"error": "bad_request"}  any other malformed body
func (s *Service) handleControl(w http.ResponseWriter, r *http.Request) {
	var req controlRequest
	if err := readJSON(r, &req); err != nil {
		if writeBodyTooLarge(w, err) {
			return
		}
		writeControlError(w, http.StatusBadRequest, controlErrBadRequest)
		return
	}
	switch req.Kind {
	case controlKindStopTurn:
	case "":
		writeControlError(w, http.StatusBadRequest, controlErrBadRequest)
		return
	default:
		writeControlError(w, http.StatusBadRequest, controlErrUnknownKind)
		return
	}
	if req.Peer.Channel == "" || req.Peer.Identity == "" || req.Peer.PeerID == "" || req.RequestID == "" {
		writeControlError(w, http.StatusBadRequest, controlErrBadRequest)
		return
	}
	res, err := s.StopTurn(r.Context(), req.Peer, req.RequestID)
	switch {
	case errors.Is(err, ErrNoBinding):
		writeControlError(w, http.StatusNotFound, controlErrNoBinding)
	case err != nil:
		logging.Warn("bridge http: stop_turn", "peer", req.Peer.PeerID, "err", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
