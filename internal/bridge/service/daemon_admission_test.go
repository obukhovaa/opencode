package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/daemonmode"
)

func TestDaemonQueuedInboundHoldsLeaseUntilAborted(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	d := &sessionDispatch{inbound: make(chan bridge.Inbound, 1)}
	d.pushInbound(bridge.Inbound{})
	d.pushInbound(bridge.Inbound{})
	if daemonmode.Process.Reserve("roll") {
		t.Fatal("reserved while queued or overflowing")
	}
	if got := d.abortQueued(); got != 2 {
		t.Fatalf("dropped %d, want 2", got)
	}
	if !daemonmode.Process.Reserve("roll") {
		t.Fatal("aborting queue did not release work")
	}
	defer daemonmode.Process.Release("roll")
	s := &Service{inboundCh: make(chan bridge.Inbound, 1)}
	q := httptest.NewRequest(http.MethodPost, "/router/inbound", strings.NewReader(`{"peer":{"channel":"external","identity":"c3","peerId":"app:run:id"},"text":"steer"}`))
	w := httptest.NewRecorder()
	s.handleInbound(w, q.WithContext(context.Background()))
	if w.Code != http.StatusServiceUnavailable || len(s.inboundCh) != 0 {
		t.Fatalf("post while draining = %d, queued %d", w.Code, len(s.inboundCh))
	}
}

func TestHeartbeatDeferredDuringDrainKeepsScheduleAndClaim(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	h := newHeartbeatHarness(t)
	h.writeAgenda(t, "- Check CI\n")
	h.command(t, "on")
	due := h.row(t).NextBeatAt
	if !daemonmode.Process.Reserve("roll") {
		t.Fatal("not idle before tick")
	}
	t.Cleanup(func() { daemonmode.Process.Release("roll") })
	h.svc.heartbeatTick(context.Background())
	if h.disp.heartbeatQueued.Load() || !h.row(t).NextBeatAt.Equal(due) {
		t.Fatal("drain consumed the due beat")
	}
	daemonmode.Process.Release("roll")
	h.svc.heartbeatTick(context.Background())
	if !h.disp.heartbeatQueued.Load() || len(h.disp.inbound) != 1 {
		t.Fatal("due beat was not queued after releasing drain")
	}
	h.disp.abortQueued()
	if !daemonmode.Process.Idle() {
		t.Fatal("aborting deferred heartbeat retained a reservation")
	}
}

func TestDaemonChatModelChooser(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	s := &Service{}
	list := s.cmdModel(t.Context(), bridge.Inbound{})
	if !strings.Contains(list.Text, "bedrock.") || strings.Contains(list.Text, "vertexai.") {
		t.Fatalf("unexpected model list: %s", list.Text)
	}
	choice := s.cmdModel(t.Context(), bridge.Inbound{CommandArgs: "vertexai.claude-sonnet-4-6"})
	if !strings.Contains(choice.Text, "Bedrock") {
		t.Fatalf("non-Bedrock selection: %q", choice.Text)
	}
}
