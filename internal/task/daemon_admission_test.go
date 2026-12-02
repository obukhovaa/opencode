package task

import (
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"testing"
)

func TestDaemonBackgroundWorkPreventsRestart(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	r := NewRegistry(t.TempDir)
	if err := r.Register(&Task{ID: "sleep", Kind: KindMonitor}); err != nil {
		t.Fatal(err)
	}
	if daemonmode.Process.Idle() {
		t.Fatal("idle during background monitor")
	}
	if err := r.Kill("sleep"); err != nil {
		t.Fatal(err)
	}
	if !daemonmode.Process.Idle() {
		t.Fatal("killed task still busy")
	}
	if !daemonmode.Process.Reserve("roll") {
		t.Fatal("could not reserve idle gate")
	}
	defer daemonmode.Process.Release("roll")
	if err := r.Register(&Task{ID: "later", Kind: KindTask}); err == nil {
		t.Fatal("registered new background work during drain")
	}
}
