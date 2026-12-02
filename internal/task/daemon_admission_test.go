package task

import (
	"testing"

	"github.com/opencode-ai/opencode/internal/daemonmode"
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

type completionProbe struct {
	*fakeDeps
	t *testing.T
}

func (p *completionProbe) ResumeSession(id, user string, args map[string]any) {
	if daemonmode.Process.Reserve("bad") {
		daemonmode.Process.Release("bad")
		p.t.Error("drain cut off completion handoff")
	}
	p.fakeDeps.ResumeSession(id, user, args)
}

func TestDaemonTaskCompletionHandoff(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	deps, _, tk, clean := setupTaskFixture(t, false)
	defer clean()
	restore := SetDeps(&completionProbe{deps, t})
	defer restore()
	err := EnqueueTaskCompletion(t.Context(), CompletionInput{SessionID: "s1", OriginatingToolName: "bash", TaskID: tk.ID, Status: StatusCompleted, Content: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if deps.resumeCalls.Load() != 1 || !daemonmode.Process.Idle() {
		t.Fatal("resume handoff did not settle")
	}
}
