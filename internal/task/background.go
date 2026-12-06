package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"

	"github.com/opencode-ai/opencode/internal/daemonmode"

	"github.com/opencode-ai/opencode/internal/db"
)

// CompletionInput is the contract for invoking EnqueueTaskCompletion.
//
// OriginatingToolName is what shows up as the ToolCall `Name` on the
// synthetic Assistant message. Renderers resolve the row's display by this
// name, so a background bash completion must use "bash", an async task
// completion must use "task", a monitor event must use "monitor". A
// cron-fired completion uses "task" (cron always invokes the task tool).
//
// The OriginatingToolCallID is informational metadata; the synthetic
// ToolCall.ID is freshly generated so the synthetic pair links to itself,
// not back to the original ack message.
type CompletionInput struct {
	SessionID             string
	OriginatingToolCallID string
	OriginatingToolName   string
	TaskID                string
	Kind                  Kind
	Status                Status
	ExitCode              *int
	// Input is the JSON-encoded tool-input shape the agent would have
	// produced when invoking the originating tool. Renderers format the
	// synthetic ToolCall by this input so a background bash completion
	// renders like a synchronous bash result. Empty input is acceptable
	// (renderer falls back to a generic display).
	Input string
	// Content is the agent-facing result body (what would appear in the
	// Tool ToolResult.Content for a synchronous call).
	Content string
	// SuppressIfNotified governs the notified-CAS gate for terminal
	// statuses. Bash/Task/Monitor callers set this to true; cron sets it
	// to false because cron does not use the dedupe flag.
	SuppressIfNotified bool
}

// EnqueueTaskCompletion writes the synthetic Assistant(ToolCall) +
// Tool(ToolResult) pair to the session and (if the session is idle)
// triggers a fresh agent.Run.
//
// Behavior summary:
//
//   - Status == StatusMonitorEvent: NOT subject to the notified-CAS gate;
//     NOT a state transition; auto-resume still fires if session is idle.
//   - Status in {Completed, Failed, Killed}: if SuppressIfNotified is true
//     AND the task's Notified flag is already true (set by an earlier
//     terminal call) the function returns nil silently.
//   - A terminal status flips Notified true via CAS before writing. The
//     CAS-loser returns nil silently — exactly one terminal completion
//     reaches the message log per task.
//   - The session-busy check is reused from internal/llm/agent's
//     IsSessionBusy. Busy sessions do NOT get a fresh Run kicked off;
//     the in-flight Run will pick up the new messages on its next
//     iteration of message list refresh.
//     The skipped resume is recorded (TakeSkippedResume) for a run that
//     holds the session past its turn, which starts it on release.
func EnqueueTaskCompletion(ctx context.Context, in CompletionInput) error {
	// Keep the daemon non-idle across MarkFinished and the auto-resume handoff.
	if !daemonmode.Process.Start() {
		return fmt.Errorf("daemon is draining")
	}
	defer daemonmode.Process.Done()

	if in.SessionID == "" {
		return errors.New("task: EnqueueTaskCompletion missing session id")
	}
	if in.OriginatingToolName == "" {
		return errors.New("task: EnqueueTaskCompletion missing originating tool name")
	}
	deps := getDeps()
	if deps == nil {
		return errors.New("task: EnqueueTaskCompletion called before SetDeps")
	}

	// Completion goroutines intentionally detach cancellation, but they must
	// retain the spawning run's transactional write fence after lease takeover.
	if reg := GlobalRegistry(); reg != nil {
		if pending, ok := reg.Get(in.TaskID); ok && pending.WriteGuard != nil {
			ctx = db.WithWriteGuard(ctx, pending.WriteGuard)
		}
	}

	// Honor the notified dedupe gate for terminal statuses only.
	terminal := in.Status.IsTerminal()
	if terminal && in.SuppressIfNotified {
		if reg := GlobalRegistry(); reg != nil {
			if t, ok := reg.Get(in.TaskID); ok {
				if !t.Notified.CompareAndSwap(false, true) {
					return nil
				}
			}
		}
	}

	callID := newToolCallID()
	pair := SyntheticPair{
		AssistantToolCallID: callID,
		AssistantToolName:   in.OriginatingToolName,
		AssistantInput:      in.Input,
		ToolToolCallID:      callID,
		ToolName:            in.OriginatingToolName,
		ToolContent:         in.Content,
	}
	if err := deps.WritePair(ctx, in.SessionID, pair); err != nil {
		return fmt.Errorf("task: write synthetic pair: %w", err)
	}

	// Terminal statuses transition the registry state. Monitor-events do
	// not — the task remains running until the subprocess exits or is
	// killed.
	if terminal {
		if reg := GlobalRegistry(); reg != nil {
			state := stateFromStatus(in.Status)
			reg.MarkFinished(in.TaskID, state, in.ExitCode)
		}
	}

	// Wake exact-session event waiters only after the pair is durable and any
	// terminal transition is visible. Monitor events wake without ending tasks.
	if reg := GlobalRegistry(); reg != nil {
		reg.NotifySession(in.SessionID)
	}

	// Auto-resume if the session is idle. Cron retains its own busy lock
	// (acquired externally), so when cron calls this primitive the session
	// is already locked-busy and ResumeSession is a no-op.
	//
	// Flow-owned tasks NEVER auto-resume: while the owning step's Run is in
	// flight, its end-of-turn drain reacts to the just-written pair (and the
	// busy check is true anyway); after the step has ended, a resume would
	// start a zombie turn on a session whose step already routed — and,
	// resolved through the active/primary agent, it would not even run
	// under the step's agent (GENAI-239).
	tk := registeredTask(in.TaskID)
	if tk != nil && tk.FlowOwned {
		return nil
	}
	// Likewise an explicit session abort (see Task.SuppressResume): the
	// session was told to stop, not just this one task, so its completion
	// must not auto-resume it either.
	if tk != nil && tk.SuppressResume.Load() {
		return nil
	}
	// The resumed turn works for whoever spawned the task, so its
	// telemetry keeps that turn's requester and job args.
	r := SkippedResume{ToolCallID: callID}
	if tk != nil {
		r.Requester, r.JobArgs = tk.Requester, tk.JobArgs
	}
	// Publish before checking the slot. If its owner releases and takes the
	// record concurrently, only the consumer that takes it starts a resume.
	// Recording after a busy check could strand it after the owner's handoff.
	skippedResumes.Store(in.SessionID, r)
	if !deps.IsSessionBusy(in.SessionID) {
		if pending, ok := TakeSkippedResume(in.SessionID); ok {
			deps.ResumeSession(in.SessionID, pending.Requester, pending.JobArgs)
		}
		return nil
	}
	// Busy: remember the skipped resume. A run that keeps its session past
	// the end of its turn (the agent's post-turn compaction) takes it once
	// it lets the session go, so the completion is not left unanswered.
	return nil
}

// SkippedResume is the auto-resume a completion skipped because its session
// was busy: the requester and job args the resumed turn would have carried.
type SkippedResume struct {
	// ToolCallID identifies the synthetic completion so the releasing run
	// can distinguish one it already observed from one that still needs work.
	ToolCallID string
	Requester  string
	JobArgs    map[string]any
}

// skippedResumes holds, per session, the SkippedResume of the latest
// completion whose auto-resume was skipped because the session was busy: at
// most one entry per session, cleared by the next resume or
// TakeSkippedResume.
var skippedResumes sync.Map

// TakeSkippedResume returns and clears the auto-resume a completion skipped
// on sessionID because the session was busy. ok is false when none was
// skipped since the last call.
func TakeSkippedResume(sessionID string) (SkippedResume, bool) {
	v, ok := skippedResumes.LoadAndDelete(sessionID)
	if !ok {
		return SkippedResume{}, false
	}
	r, _ := v.(SkippedResume)
	return r, true
}

// ResumeIfIdle starts the auto-resume a completion would have started had it
// found the session idle. False when the session is busy or no deps are
// wired.
func ResumeIfIdle(sessionID string, r SkippedResume) bool {
	deps := getDeps()
	if deps == nil || deps.IsSessionBusy(sessionID) {
		return false
	}
	deps.ResumeSession(sessionID, r.Requester, r.JobArgs)
	return true
}

// registeredTask returns the registry entry for taskID, or nil for an
// unknown / unregistered ID (e.g. cron's job ID, which is never
// registered). A nil task is not flow-owned and carries no requester.
func registeredTask(taskID string) *Task {
	if taskID == "" {
		return nil
	}
	reg := GlobalRegistry()
	if reg == nil {
		return nil
	}
	t, ok := reg.Get(taskID)
	if !ok {
		return nil
	}
	return t
}

func stateFromStatus(s Status) State {
	switch s {
	case StatusCompleted:
		return StateCompleted
	case StatusFailed:
		return StateFailed
	case StatusKilled:
		return StateKilled
	}
	return StateRunning
}

func newToolCallID() string {
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	return "toolu_" + hex.EncodeToString(buf[:])
}
