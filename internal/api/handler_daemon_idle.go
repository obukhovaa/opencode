package api

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/opencode-ai/opencode/internal/daemonmode"
)

func (s *Server) handleDaemonIdle(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"guard": "lease", "idle": daemonmode.Process.Idle()})
}

func (s *Server) handleDaemonDrain(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil || uuid.Validate(body.Token) != nil {
		writeError(w, http.StatusBadRequest, "drain token must be a UUID")
		return
	}
	if r.Method == http.MethodDelete {
		daemonmode.Process.Release(body.Token)
	} else if !daemonmode.Process.Reserve(body.Token) {
		writeError(w, http.StatusConflict, "daemon is busy or is already draining")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
