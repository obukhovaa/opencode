package flow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/inbox"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

// stopScriptAgent answers each RunWith from script, numbered from 1.
type stopScriptAgent struct {
	*stubAgent
	script func(ctx context.Context, call int, sessionID, prompt string) agentpkg.AgentEvent
}

func (a *stopScriptAgent) Run(ctx context.Context, sessionID string, prompt string, maxTurns int, atts ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	return a.RunWith(ctx, sessionID, prompt, maxTurns, agentpkg.RunOptions{}, atts...)
}

func (a *stopScriptAgent) RunWith(ctx context.Context, sessionID string, prompt string, _ int, _ agentpkg.RunOptions, _ ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	a.mu.Lock()
	a.calls++
	call := a.calls
	a.prompts = append(a.prompts, prompt)
	a.sessionIDs = append(a.sessionIDs, sessionID)
	a.mu.Unlock()
	ch := make(chan agentpkg.AgentEvent, 1)
	ch <- a.script(ctx, call, sessionID, prompt)
	close(ch)
	return ch, nil
}

type stopScriptFactory struct {
	*stubAgentFactory
	agent *stopScriptAgent
}

func (f *stopScriptFactory) NewAgent(context.Context, string, map[string]any, string, bool, []bridge.PeerRef, *contextfile.StepContext, contextfile.TemplateVars, agentpkg.ModelOverride) (agentpkg.Service, error) {
	return f.agent, nil
}

// stoppedError and stoppedResponse are the two ends a stopped turn has: the
// run cut off mid-stream, and the run cut off by a tool call (finished as
// cancelled, with the text written so far).
func stoppedError() agentpkg.AgentEvent {
	return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: agentpkg.ErrRequestCancelled, Cause: agentpkg.ErrTurnStopped}
}

func stoppedResponse(text string) agentpkg.AgentEvent {
	msg := message.Message{
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}
	msg.AddFinish(message.FinishReasonCanceled)
	return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse, Message: msg, Cause: agentpkg.ErrTurnStopped}
}

type stopRun struct {
	agent  *stopScriptAgent
	hook   *recordingHook
	states []*FlowState
	events []agentpkg.AgentEvent
}

func (r stopRun) failed() bool {
	for _, st := range r.states {
		if st.Status == FlowStatusFailed {
			return true
		}
	}
	return false
}

func (r stopRun) completedOutput(stepID string) (string, bool) {
	for _, st := range r.states {
		if st.StepID == stepID && st.Status == FlowStatusCompleted {
			return st.Output, true
		}
	}
	return "", false
}

// startStopFlow starts a one-step flow on a scripted agent and returns a wait
// function that collects the run's states once it ends.
func startStopFlow(t *testing.T, flowID string, step Step, ctx context.Context, script func(ctx context.Context, call int, sessionID, prompt string) agentpkg.AgentEvent) (*stopScriptAgent, *recordingHook, func() stopRun) {
	t.Helper()
	registerTestFlow(t, Flow{ID: flowID, Name: flowID, Spec: FlowSpec{Steps: []Step{step}}})
	agent := &stopScriptAgent{stubAgent: &stubAgent{Broker: pubsub.NewBroker[agentpkg.AgentEvent]()}, script: script}
	hook := newRecordingHook()
	svc := NewService(&stubSessions{}, &stubMessages{}, &stubQuerier{}, newInteractivePermissions(),
		&stopScriptFactory{stubAgentFactory: &stubAgentFactory{}, agent: agent})
	svc.(*service).SetInteractiveHook(hook)

	agentEvents, flowStates, err := svc.Run(ctx, "prefix", flowID, copyArgs(reviewerArgs), true)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	return agent, hook, func() stopRun {
		run := stopRun{agent: agent, hook: hook}
		done := make(chan struct{})
		go func() {
			for ev := range agentEvents {
				run.events = append(run.events, ev)
			}
			close(done)
		}()
		timeout := time.After(15 * time.Second)
		for flowStates != nil {
			select {
			case st, ok := <-flowStates:
				if !ok {
					flowStates = nil
					break
				}
				run.states = append(run.states, st)
			case <-timeout:
				t.Fatalf("the flow did not end; states so far %v", statusesOf(run.states))
			}
		}
		<-done
		return run
	}
}

// pushWhenWaiting queues one inbox item for the step's session once the first
// run has ended and the step is waiting on it.
func pushWhenWaiting(t *testing.T, agent *stopScriptAgent, id string) {
	t.Helper()
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if ids := agent.snapshotSessionIDs(); len(ids) > 0 {
				time.Sleep(50 * time.Millisecond)
				inbox.Default().Push(ids[0], nil, inbox.Item{ID: id, Text: "next message"})
				t.Cleanup(func() { inbox.Default().Clear(ids[0]) })
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// A stopped turn of an interactive step with a schema is neither a failure,
// an attempt, a struct_output re-prompt nor a text fallback: the step waits
// for the next inbox message, runs again on the same session, and completes
// with its struct_output.
func TestRunStep_StoppedTurnKeepsInteractiveStepAlive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped agentpkg.AgentEvent
	}{
		{"cut off mid-stream", stoppedError()},
		{"cut off by a tool call, with prose", stoppedResponse("I was about to say")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := interactiveStep("products", 20)
			agent, hook, wait := startStopFlow(t, "stop-keeps-alive", step, context.Background(),
				func(_ context.Context, call int, _, _ string) agentpkg.AgentEvent {
					if call == 1 {
						return tc.stopped
					}
					return structEvent(`{"products":["a"],"confirmed":true}`)
				})
			pushWhenWaiting(t, agent, "m-1")
			run := wait()

			if run.failed() {
				t.Fatalf("a stopped turn failed the step: %v", statusesOf(run.states))
			}
			out, ok := run.completedOutput("products")
			if !ok || !containsSubstring(out, `"confirmed":true`) {
				t.Fatalf("step output = %q (completed %v), want the second run's struct_output", out, ok)
			}
			if got := agent.callCount(); got != 2 {
				t.Fatalf("agent runs = %d, want 2 (the stopped turn and the resumed one; no re-prompt, no retry)", got)
			}
			prompts := agent.snapshotPrompts()
			if prompts[1] != "" {
				t.Errorf("the resumed run's prompt = %q, want none: it starts from the inbox", prompts[1])
			}
			ids := agent.snapshotSessionIDs()
			if ids[0] != ids[1] {
				t.Errorf("the resumed run used session %q, the stopped one %q", ids[1], ids[0])
			}
			for _, st := range run.states {
				if st.Status == FlowStatusRetrying {
					t.Error("a stopped turn produced a retrying transition")
				}
			}
			if hook.unbindCount() != 1 {
				t.Errorf("unbind count = %d, want 1 (bound across the stop)", hook.unbindCount())
			}
		})
	}
}

// Two stops in a row, each followed by a message, still end in one completed step.
func TestRunStep_StoppedTwice(t *testing.T) {
	agent, _, wait := startStopFlow(t, "stop-twice", interactiveStep("products", 20), context.Background(),
		func(_ context.Context, call int, _, _ string) agentpkg.AgentEvent {
			if call <= 2 {
				return stoppedError()
			}
			return structEvent(`{"products":[],"confirmed":true}`)
		})
	go func() {
		for pushed := 0; pushed < 2; {
			if ids := agent.snapshotSessionIDs(); len(ids) > pushed {
				inbox.Default().Push(ids[0], nil, inbox.Item{ID: "m", Text: "go on"})
				pushed++
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	run := wait()
	t.Cleanup(func() { inbox.Default().Clear(agent.snapshotSessionIDs()[0]) })
	if run.failed() || agent.callCount() != 3 {
		t.Fatalf("failed=%v runs=%d states=%v", run.failed(), agent.callCount(), statusesOf(run.states))
	}
}

// Only the stop's own cause takes the new path. Everything else a cancelled
// run can carry — a plain cancel, a flow cancel, a shutdown, a job cancel —
// fails the step as before, and so does a stop on a step nobody can answer.
func TestRunStep_OnlyTheStopCauseKeepsTheStepAlive(t *testing.T) {
	cancelled := func(cause error) agentpkg.AgentEvent {
		return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: agentpkg.ErrRequestCancelled, Cause: cause}
	}
	tests := []struct {
		name  string
		step  Step
		event agentpkg.AgentEvent
	}{
		{"plain cancel", interactiveStep("products", 20), cancelled(context.Canceled)},
		{"no cause recorded", interactiveStep("products", 20), cancelled(nil)},
		{"flow cancel cause", interactiveStep("products", 20), cancelled(errors.New("flow cancelled"))},
		{"job cancel cause", interactiveStep("products", 20), cancelled(context.DeadlineExceeded)},
		{"stop cause on a finished run", interactiveStep("products", 20), func() agentpkg.AgentEvent {
			ev := structEvent(`{"products":[],"confirmed":true}`)
			ev.Cause = agentpkg.ErrTurnStopped
			return ev
		}()},
		{"stop on a non-interactive step", Step{ID: "plain", Prompt: "work"}, stoppedError()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agent, _, wait := startStopFlow(t, "stop-only-cause", tc.step, context.Background(),
				func(context.Context, int, string, string) agentpkg.AgentEvent { return tc.event })
			run := wait()
			wantFailed := tc.event.Type == agentpkg.AgentEventTypeError
			if run.failed() != wantFailed {
				t.Fatalf("failed = %v, want %v; states %v", run.failed(), wantFailed, statusesOf(run.states))
			}
			if tc.event.Type == agentpkg.AgentEventTypeResponse && agent.callCount() != 1 {
				t.Fatalf("a finished run was run again: %d runs", agent.callCount())
			}
		})
	}
}

// A flow cancel that lands right after a stop is not read as a stop: the step
// fails instead of waiting for a message that will not come.
func TestRunStep_FlowCancelAfterStopFailsTheStep(t *testing.T) {
	t.Run("before the stopped run is read", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		_, _, wait := startStopFlow(t, "stop-then-cancel-early", interactiveStep("products", 20), ctx,
			func(_ context.Context, _ int, _, _ string) agentpkg.AgentEvent {
				cancel(context.Canceled)
				return stoppedError()
			})
		run := wait()
		if !run.failed() {
			t.Fatalf("the step survived a flow cancel: %v", statusesOf(run.states))
		}
	})

	t.Run("while the step waits for a message", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		agent, _, wait := startStopFlow(t, "stop-then-cancel-waiting", interactiveStep("products", 20), ctx,
			func(context.Context, int, string, string) agentpkg.AgentEvent { return stoppedError() })
		go func() {
			for len(agent.snapshotSessionIDs()) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			cancel(context.Canceled)
		}()
		run := wait()
		if !run.failed() {
			t.Fatalf("the step survived a flow cancel while waiting: %v", statusesOf(run.states))
		}
		if agent.callCount() != 1 {
			t.Fatalf("agent runs = %d, want 1", agent.callCount())
		}
	})

	t.Run("process shutdown while the step waits leaves it running", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		agent, _, wait := startStopFlow(t, "stop-then-shutdown-waiting", interactiveStep("products", 20), ctx,
			func(context.Context, int, string, string) agentpkg.AgentEvent { return stoppedError() })
		go func() {
			for len(agent.snapshotSessionIDs()) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			cancel(ErrProcessShutdown)
		}()
		run := wait()
		if run.failed() {
			t.Fatalf("a shutdown failed the step: %v", statusesOf(run.states))
		}
	})
}

// waitForSessionInput returns on input queued before or after it starts, and
// on its ctx ending.
func TestWaitForSessionInput(t *testing.T) {
	t.Run("input already queued", func(t *testing.T) {
		const sess = "wait-queued"
		inbox.Default().Push(sess, nil, inbox.Item{Text: "x"})
		defer inbox.Default().Clear(sess)
		if !waitForSessionInput(context.Background(), sess) {
			t.Fatal("did not return for queued input")
		}
	})
	t.Run("input arriving later", func(t *testing.T) {
		const sess = "wait-later"
		defer inbox.Default().Clear(sess)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(30 * time.Millisecond)
			inbox.Default().Push(sess, nil, inbox.Item{Text: "x"})
		}()
		if !waitForSessionInput(context.Background(), sess) {
			t.Fatal("did not return for later input")
		}
		wg.Wait()
	})
	t.Run("ctx ends", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		if waitForSessionInput(ctx, "wait-never") {
			t.Fatal("reported input that never came")
		}
	})
}

func TestRunStep_StopDuringStructOutputRetry(t *testing.T) {
	for _, stopped := range []agentpkg.AgentEvent{stoppedError(), stoppedResponse("partial")} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ag, _, wait := startStopFlow(t, "stop-reprompt", interactiveStep("products", 20), ctx,
			func(_ context.Context, call int, id, prompt string) agentpkg.AgentEvent {
				switch call {
				case 1:
					return emptyEvent()
				case 2:
					inbox.Default().Push(id, nil, inbox.Item{ID: "fresh", Text: "continue"})
					return stopped
				default:
					return structEvent(`{"products":[],"confirmed":true}`)
				}
			})
		run := wait()
		cancel()
		ids := ag.snapshotSessionIDs()
		if len(ids) > 0 {
			inbox.Default().Clear(ids[0])
		}
		out, ok := run.completedOutput("products")
		if !ok || !containsSubstring(out, `"confirmed":true`) || len(ids) != 3 || ids[1] != ids[2] || ag.snapshotPrompts()[2] != "" {
			t.Fatalf("stop during retry should wait and resume from the inbox, got sessions %v, output %q, states %v", ids, out, statusesOf(run.states))
		}
	}
}
