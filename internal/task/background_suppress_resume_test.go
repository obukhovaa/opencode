package task

import (
	"context"
	"testing"
)

// TestEnqueue_SuppressResumeSkipsResume pins the explicit-session-abort
// suppression: a task whose session was aborted (not merely taskstop'd)
// writes its completion pair and transitions terminal state as usual, but
// never triggers idle auto-resume — the whole session was told to stop, so
// restarting it right back up on the kill's completion would defeat the
// abort. Mirrors TestEnqueue_FlowOwnedSkipsResume; the two suppression
// reasons are independent (see EnqueueTaskCompletion).
func TestEnqueue_SuppressResumeSkipsResume(t *testing.T) {
	deps, reg, tk, cleanup := setupTaskFixture(t, false)
	defer cleanup()
	tk.SuppressResume.Store(true)

	err := EnqueueTaskCompletion(context.Background(), CompletionInput{
		SessionID:           "s1",
		OriginatingToolName: "bash",
		TaskID:              tk.ID,
		Kind:                KindBash,
		Status:              StatusKilled,
		Content:             "killed",
		SuppressIfNotified:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := deps.resumeCalls.Load(); got != 0 {
		t.Fatalf("ResumeSession called %d times for a suppress-resume task; want 0", got)
	}
	// Everything short of the resume still happens: the synthetic pair is
	// written and the registry transitions the task to terminal state —
	// an aborted session's history still shows the subagent was stopped.
	if pairs := deps.snapshot(); len(pairs) != 1 {
		t.Fatalf("pairs written = %d, want 1", len(pairs))
	}
	got, ok := reg.Get(tk.ID)
	if !ok {
		t.Fatal("task vanished from registry")
	}
	if got.State() != StateKilled {
		t.Fatalf("task state = %v, want StateKilled", got.State())
	}
}

// A plain kill (taskstop on one task, SuppressResume left false) must keep
// resuming an idle session exactly as before this field existed — only an
// explicit session abort sets it.
func TestEnqueue_PlainKillStillResumes(t *testing.T) {
	deps, _, tk, cleanup := setupTaskFixture(t, false)
	defer cleanup()

	err := EnqueueTaskCompletion(context.Background(), CompletionInput{
		SessionID:           "s1",
		OriginatingToolName: "bash",
		TaskID:              tk.ID,
		Kind:                KindBash,
		Status:              StatusKilled,
		Content:             "killed",
		SuppressIfNotified:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := deps.resumeCalls.Load(); got != 1 {
		t.Fatalf("ResumeSession called %d times for a plain taskstop kill; want 1", got)
	}
}
