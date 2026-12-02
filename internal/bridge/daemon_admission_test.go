package bridge

import (
	"context"
	"testing"

	"github.com/opencode-ai/opencode/internal/daemonmode"
)

func TestNativeInboundReservesBeforeBuffering(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	ch := make(chan Inbound, 1)
	SendInbound(context.Background(), ch, Inbound{})
	if daemonmode.Process.Idle() {
		t.Fatal("adapter-queued inbound invisible to drain")
	}
	if in := <-ch; !in.DaemonAdmissionReserved {
		t.Fatal("reservation did not travel with inbound")
	}
	daemonmode.Process.Done()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	SendInbound(ctx, make(chan Inbound), Inbound{})
	if !daemonmode.Process.Idle() {
		t.Fatal("canceled enqueue leaked reservation")
	}
}
