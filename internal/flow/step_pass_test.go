package flow

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/contextfile"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

// exclusiveAgent runs scripted turns and, like the real agent, refuses a
// second run on a session that has one. The script gets the step id and that
// step's accepted call number, from 1.
type exclusiveAgent struct {
	*stubAgent
	script func(ctx context.Context, step string, call int) agentpkg.AgentEvent

	stateMu sync.Mutex
	busy    map[string]bool
	calls   map[string]int
	refused map[string]int
}

func (a *exclusiveAgent) RunWith(ctx context.Context, sessionID string, _ string, _ int, _ agentpkg.RunOptions, _ ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	step := sessionID[strings.LastIndex(sessionID, "-")+1:]
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.busy[sessionID] {
		a.refused[step]++
		return nil, agentpkg.ErrSessionBusy
	}
	a.busy[sessionID] = true
	a.calls[step]++
	call := a.calls[step]
	ch := make(chan agentpkg.AgentEvent, 1)
	go func() {
		ev := a.script(ctx, step, call)
		a.stateMu.Lock()
		a.busy[sessionID] = false
		a.stateMu.Unlock()
		ch <- ev
		close(ch)
	}()
	return ch, nil
}

func (a *exclusiveAgent) counts() (calls, refused map[string]int) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return maps.Clone(a.calls), maps.Clone(a.refused)
}

type exclusiveFactory struct {
	*stubAgentFactory
	agent *exclusiveAgent
}

func (f *exclusiveFactory) NewAgent(context.Context, string, map[string]any, string, bool, []bridge.PeerRef, *contextfile.StepContext, contextfile.TemplateVars, agentpkg.ModelOverride) (agentpkg.Service, error) {
	return f.agent, nil
}

type passRun struct {
	agent  *exclusiveAgent
	q      *stubQuerier
	states []*FlowState
	events []agentpkg.AgentEvent
}

func (r passRun) row(t *testing.T, stepID string) (status, args, output string, iteration int64) {
	t.Helper()
	for _, fs := range r.q.snapshotFlowStates() {
		if fs.StepID == stepID {
			return fs.Status, fs.Args.String, fs.Output.String, fs.Iteration
		}
	}
	t.Fatalf("no row for step %q", stepID)
	return "", "", "", 0
}

func (r passRun) count(stepID string, status FlowStatus) int {
	n := 0
	for _, st := range r.states {
		if st.StepID == stepID && st.Status == status {
			n++
		}
	}
	return n
}

func (r passRun) errorEvents() int {
	n := 0
	for _, ev := range r.events {
		if ev.Type == agentpkg.AgentEventTypeError {
			n++
		}
	}
	return n
}

// runPasses runs the flow to its end. script also gets the querier, so a step
// can wait for what the engine has recorded.
func runPasses(t *testing.T, ctx context.Context, f Flow, wait time.Duration, script func(ctx context.Context, q *stubQuerier, step string, call int) agentpkg.AgentEvent) passRun {
	t.Helper()
	registerTestFlow(t, f)
	q := &stubQuerier{}
	agent := &exclusiveAgent{
		stubAgent: &stubAgent{Broker: pubsub.NewBroker[agentpkg.AgentEvent]()},
		busy:      map[string]bool{}, calls: map[string]int{}, refused: map[string]int{},
		script: func(ctx context.Context, step string, call int) agentpkg.AgentEvent {
			return script(ctx, q, step, call)
		},
	}
	svc := NewService(&stubSessions{}, &stubMessages{}, q, &stubPermissions{}, &exclusiveFactory{stubAgentFactory: &stubAgentFactory{}, agent: agent})
	svc.(*service).supersedeWait = wait
	agentEvents, flowStates, err := svc.Run(ctx, "prefix", f.ID, map[string]any{"choice": "old"}, true)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	run := passRun{agent: agent, q: q}
	timeout := time.After(15 * time.Second)
	for agentEvents != nil || flowStates != nil {
		select {
		case ev, ok := <-agentEvents:
			if !ok {
				agentEvents = nil
				continue
			}
			run.events = append(run.events, ev)
		case st, ok := <-flowStates:
			if !ok {
				flowStates = nil
				continue
			}
			run.states = append(run.states, st)
		case <-timeout:
			t.Fatalf("the run did not end; states so far %v", statusesOf(run.states))
		}
	}
	return run
}

// waitFor polls cond; the scripts use it to order steps without sleeping.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Errorf("timed out waiting for %s", what)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func buildRow(q *stubQuerier) (status string, iteration int64) {
	for _, fs := range q.snapshotFlowStates() {
		if fs.StepID == "build" {
			return fs.Status, fs.Iteration
		}
	}
	return "", 0
}

var passSchema = &StepOutput{Schema: map[string]any{"type": "object"}}

// goBackFlow: `start` opens `build` and `back` side by side, and `back` enters
// `build` again, as when a person goes back to an earlier step while a long
// build runs. `build` leads to `after`, or by fallback to `rescue`.
func goBackFlow(id string, build Step, backRules ...Rule) Flow {
	build.ID, build.Prompt = "build", "build ${args.choice}"
	build.Rules = []Rule{{Then: "after"}}
	return Flow{ID: id, Name: id, Spec: FlowSpec{Steps: []Step{
		{ID: "start", Prompt: "start", Rules: []Rule{{Then: "build", Cycle: true}, {Then: "back"}}},
		{ID: "back", Prompt: "back", Output: passSchema, Rules: append([]Rule{{Then: "build", Cycle: true}}, backRules...)},
		build,
		{ID: "again", Prompt: "again", Output: passSchema, Rules: []Rule{{Then: "build", Cycle: true}}},
		{ID: "after", Prompt: "after"},
		{ID: "rescue", Prompt: "rescue"},
	}}}
}

func textEvent(text string) agentpkg.AgentEvent {
	return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse, Message: message.Message{
		Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: text}},
	}}
}

func cancelledEvent(ctx context.Context) agentpkg.AgentEvent {
	return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: agentpkg.ErrRequestCancelled, Cause: context.Cause(ctx)}
}

// TestCycleReentry_SupersedesRunningPass: going back and on again
// while a step runs stops the running pass, and only the new one counts,
// however the stopped one ends.
func TestCycleReentry_SupersedesRunningPass(t *testing.T) {
	resume := "5m"
	tests := []struct {
		name     string
		build    Step
		onCancel func(ctx context.Context) agentpkg.AgentEvent
	}{
		{"cancelled, with retry and fallback", Step{Fallback: &Fallback{Retry: 1, To: "rescue"}}, cancelledEvent},
		{"cancelled, retry with a delay", Step{Fallback: &Fallback{Retry: 1, Delay: 60}}, cancelledEvent},
		{"finishes in spite of the cancel", Step{}, func(context.Context) agentpkg.AgentEvent { return textEvent("old result") }},
		{"transient error on a step that would park", Step{ResumeAfter: &resume}, func(context.Context) agentpkg.AgentEvent {
			return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: errors.New("rate limit")}
		}},
		{"cut off with nothing on a schema step", Step{Output: passSchema}, func(context.Context) agentpkg.AgentEvent {
			return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse}
		}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			causes := make(chan error, 1)
			f := goBackFlow("test-supersede-"+string(rune('a'+i)), tt.build)
			run := runPasses(t, context.Background(), f, 5*time.Second, func(ctx context.Context, _ *stubQuerier, step string, call int) agentpkg.AgentEvent {
				switch {
				case step == "back":
					<-started
					return loopRespond(`{"choice":"new"}`)
				case step == "build" && call == 1:
					close(started)
					select {
					case <-ctx.Done():
						causes <- context.Cause(ctx)
						return tt.onCancel(ctx)
					case <-time.After(5 * time.Second):
						causes <- errors.New("never cancelled")
						return textEvent("old result")
					}
				case step == "build":
					return loopRespond(`{"built":true}`)
				}
				return textEvent("ok")
			})

			if cause := <-causes; !errors.Is(cause, ErrStepSuperseded) {
				t.Errorf("first pass ended with cause %v, want ErrStepSuperseded", cause)
			}
			calls, refused := run.agent.counts()
			if calls["build"] != 2 || refused["build"] != 0 {
				t.Errorf("build runs = %d, refused as busy = %d; want 2 and 0", calls["build"], refused["build"])
			}
			for _, st := range run.states {
				if st.Status == FlowStatusFailed || st.Status == FlowStatusPostponed {
					t.Errorf("unexpected %s state of %s: %s", st.Status, st.StepID, st.Output)
				}
			}
			if n := run.errorEvents(); n != 0 {
				t.Errorf("error agent events = %d, want 0 (one fails a session-owned run)", n)
			}
			if got := run.count("build", FlowStatusCompleted); got != 1 {
				t.Errorf("build completed %d times, want 1", got)
			}
			if got := run.count("after", FlowStatusCompleted); got != 1 {
				t.Errorf("after completed %d times, want 1: the stopped pass must not route", got)
			}
			if got := run.count("rescue", FlowStatusRunning); got != 0 {
				t.Errorf("the stopped pass followed its fallback %d times", got)
			}
			status, args, output, iteration := run.row(t, "build")
			if status != string(FlowStatusCompleted) || iteration != 2 || !strings.Contains(args, `"choice":"new"`) || output != `{"built":true}` {
				t.Errorf("build row = %s iteration %d args %s output %s, want the new pass's", status, iteration, args, output)
			}
		})
	}
}

// TestCycleReentry_AgainWhileWaiting: a second re-entry replaces the first
// one, which is still waiting for the running pass and never reaches the agent.
func TestCycleReentry_AgainWhileWaiting(t *testing.T) {
	started := make(chan struct{})
	f := goBackFlow("test-supersede-twice", Step{}, Rule{Then: "again"})
	run := runPasses(t, context.Background(), f, 10*time.Second, func(ctx context.Context, q *stubQuerier, step string, call int) agentpkg.AgentEvent {
		iterationReached := func(n int64) func() bool {
			return func() bool { _, it := buildRow(q); return it >= n }
		}
		switch {
		case step == "back":
			<-started
			return loopRespond(`{"choice":"second"}`)
		case step == "again":
			waitFor(t, "the first re-entry", iterationReached(2))
			return loopRespond(`{"choice":"third"}`)
		case step == "build" && call == 1:
			close(started)
			waitFor(t, "the second re-entry", iterationReached(3))
			return cancelledEvent(ctx)
		}
		return textEvent("ok")
	})
	calls, refused := run.agent.counts()
	if calls["build"] != 2 || refused["build"] != 0 {
		t.Errorf("build runs = %d, refused = %d; want 2 (the first pass and the last) and 0", calls["build"], refused["build"])
	}
	if got := run.count("build", FlowStatusFailed) + run.errorEvents(); got != 0 {
		t.Errorf("failures = %d, want none; states %v", got, statusesOf(run.states))
	}
	status, args, _, iteration := run.row(t, "build")
	if status != string(FlowStatusCompleted) || iteration != 3 || !strings.Contains(args, `"choice":"third"`) {
		t.Errorf("build row = %s iteration %d args %s, want the last pass completed", status, iteration, args)
	}
	if got := run.count("after", FlowStatusCompleted); got != 1 {
		t.Errorf("after completed %d times, want 1", got)
	}
}

// TestCycleReentry_StuckPassTimesOut: a pass that ignores its cancellation
// fails every new one, instead of running beside it, and its own late result
// changes nothing.
func TestCycleReentry_StuckPassTimesOut(t *testing.T) {
	started := make(chan struct{})
	f := goBackFlow("test-supersede-stuck", Step{}, Rule{Then: "again"})
	run := runPasses(t, context.Background(), f, 30*time.Millisecond, func(_ context.Context, q *stubQuerier, step string, call int) agentpkg.AgentEvent {
		failedAt := func(n int64) func() bool {
			return func() bool { st, it := buildRow(q); return st == string(FlowStatusFailed) && it == n }
		}
		switch {
		case step == "back":
			<-started
		case step == "again":
			waitFor(t, "the first re-entry to give up", failedAt(2))
		case step == "build" && call == 1:
			close(started)
			waitFor(t, "the second re-entry to give up", failedAt(3))
			return textEvent("late result")
		}
		return loopRespond(`{}`)
	})
	calls, refused := run.agent.counts()
	if calls["build"] != 1 || refused["build"] != 0 {
		t.Errorf("build runs = %d, refused = %d; want only the stuck pass", calls["build"], refused["build"])
	}
	status, _, output, iteration := run.row(t, "build")
	if status != string(FlowStatusFailed) || iteration != 3 || !strings.Contains(output, `step "build" cannot start again: its earlier pass did not stop within 30ms`) {
		t.Errorf("build row = %s iteration %d output %q, want the last re-entry's timeout", status, iteration, output)
	}
	if got := run.count("build", FlowStatusFailed); got != 2 {
		t.Errorf("failed states = %d, want one per re-entry", got)
	}
	if got := run.count("build", FlowStatusCompleted) + run.count("after", FlowStatusRunning); got != 0 {
		t.Errorf("the stuck pass's late result was used; states %v", statusesOf(run.states))
	}
}

// TestCycleReentry_RunEndsWhileWaiting: a shutdown during the wait leaves the
// row running with the new pass's args, for recovery; an abort fails the step
// once.
func TestCycleReentry_RunEndsWhileWaiting(t *testing.T) {
	tests := []struct {
		name       string
		cause      error
		wantStatus FlowStatus
		wantFailed int
	}{
		{"shutdown", ErrProcessShutdown, FlowStatusRunning, 0},
		{"abort", context.Canceled, FlowStatusFailed, 1},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			started := make(chan struct{})
			f := goBackFlow("test-supersede-end-"+string(rune('a'+i)), Step{})
			run := runPasses(t, ctx, f, 10*time.Second, func(stepCtx context.Context, q *stubQuerier, step string, call int) agentpkg.AgentEvent {
				if step == "back" {
					<-started
					return loopRespond(`{"choice":"new"}`)
				}
				if step == "build" {
					close(started)
					waitFor(t, "the re-entry", func() bool { _, it := buildRow(q); return it == 2 })
					cancel(tt.cause)
					return cancelledEvent(stepCtx)
				}
				return textEvent("ok")
			})
			status, args, _, iteration := run.row(t, "build")
			if status != string(tt.wantStatus) || iteration != 2 || !strings.Contains(args, `"choice":"new"`) {
				t.Errorf("build row = %s iteration %d args %s, want %s with the new pass's args", status, iteration, args, tt.wantStatus)
			}
			if got := run.count("build", FlowStatusFailed); got != tt.wantFailed {
				t.Errorf("failed states = %d, want %d", got, tt.wantFailed)
			}
		})
	}
}

// TestReentry_OthersDoNotSupersede: a self-loop, marked `cycle: true` or not,
// a postponed entry and a fallback arrival stop nothing.
func TestReentry_OthersDoNotSupersede(t *testing.T) {
	t.Run("self-loop with cycle", func(t *testing.T) {
		f := Flow{ID: "test-supersede-self", Name: "self", Spec: FlowSpec{Steps: []Step{{
			ID: "build", Prompt: "p", Rules: []Rule{{If: "${step.iteration} != 3", Then: "build", Cycle: true}},
		}}}}
		run := runPasses(t, context.Background(), f, time.Second, func(ctx context.Context, _ *stubQuerier, _ string, _ int) agentpkg.AgentEvent {
			if ctx.Err() != nil {
				return cancelledEvent(ctx)
			}
			return textEvent("ok")
		})
		if got := run.count("build", FlowStatusCompleted); got != 3 || run.count("build", FlowStatusFailed) != 0 {
			t.Errorf("completed iterations = %d, want 3; states %v", got, statusesOf(run.states))
		}
	})
	t.Run("postponed entry with cycle", func(t *testing.T) {
		f := Flow{ID: "test-supersede-postpone", Name: "postpone", Spec: FlowSpec{Steps: []Step{
			{ID: "start", Prompt: "p", Rules: []Rule{{Then: "build"}, {Then: "back"}}},
			{ID: "build", Prompt: "p"},
			{ID: "back", Prompt: "p", Rules: []Rule{{Then: "build", Cycle: true, Postpone: true}}},
		}}}
		started := make(chan struct{})
		causes := make(chan error, 1)
		run := runPasses(t, context.Background(), f, time.Second, func(ctx context.Context, q *stubQuerier, step string, _ int) agentpkg.AgentEvent {
			switch step {
			case "back":
				<-started
			case "build":
				close(started)
				waitFor(t, "the postponed entry to park the step", func() bool {
					st, _ := buildRow(q)
					return st == string(FlowStatusPostponed) || ctx.Err() != nil
				})
				causes <- context.Cause(ctx)
				if ctx.Err() != nil {
					return cancelledEvent(ctx)
				}
			}
			return textEvent("ok")
		})
		if cause := <-causes; cause != nil {
			t.Errorf("the running pass was cancelled with cause %v, want it left alone", cause)
		}
		if got := run.count("build", FlowStatusCompleted); got != 1 {
			t.Errorf("the running pass completed %d times, want 1; states %v", got, statusesOf(run.states))
		}
	})
	t.Run("fallback arrival", func(t *testing.T) {
		f := Flow{ID: "test-supersede-fallback", Name: "fallback", Spec: FlowSpec{Steps: []Step{
			{ID: "start", Prompt: "p", Rules: []Rule{{Then: "build"}, {Then: "bad"}}},
			{ID: "build", Prompt: "p"},
			{ID: "bad", Prompt: "p", Fallback: &Fallback{To: "build"}},
		}}}
		started := make(chan struct{})
		failed := make(chan struct{})
		run := runPasses(t, context.Background(), f, time.Second, func(ctx context.Context, q *stubQuerier, step string, call int) agentpkg.AgentEvent {
			switch {
			case step == "bad":
				<-started
				return agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: errors.New("boom")}
			case step == "build" && call == 1:
				close(started)
				waitFor(t, "the fallback arrival to be refused", func() bool { st, _ := buildRow(q); return st == string(FlowStatusFailed) })
				close(failed)
				if ctx.Err() != nil {
					return cancelledEvent(ctx)
				}
			}
			return textEvent("ok")
		})
		<-failed
		if _, refused := run.agent.counts(); refused["build"] != 1 {
			t.Errorf("refused as busy = %d, want 1: a fallback arrival is not a re-entry", refused["build"])
		}
		if got := run.count("build", FlowStatusCompleted); got != 1 {
			t.Errorf("the running pass completed %d times, want 1", got)
		}
	})
}

// TestWaitForPasses_SessionSlot: the real agent frees the session a moment
// after the turn's last event, so a returned pass is not enough to start.
func TestWaitForPasses_SessionSlot(t *testing.T) {
	const id = "test-wait-session-slot"
	holder := agentpkg.NewForTest(nil, nil, nil, nil)
	if !holder.TryLockSession(id) {
		t.Fatal("could not hold the session")
	}
	_, pass := newStepPass(context.Background(), 1)
	pass.finish()

	if err := waitForPasses(context.Background(), "build", id, []*stepPass{pass}, 50*time.Millisecond); err == nil {
		t.Error("the wait ended while the session was held")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForPasses(ctx, "build", id, []*stepPass{pass}, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled wait = %v, want context.Canceled", err)
	}
	time.AfterFunc(30*time.Millisecond, func() { holder.UnlockSession(id) })
	if err := waitForPasses(context.Background(), "build", id, []*stepPass{pass}, 10*time.Second); err != nil {
		t.Errorf("wait after the session was freed = %v", err)
	}
}

// TestStepPass_OutcomeOrSuperseded: a pass either reports or is dropped.
func TestStepPass_OutcomeOrSuperseded(t *testing.T) {
	ctx, reporting := newStepPass(context.Background(), 1)
	if !settleStepPass(ctx, "s") || reporting.supersede() || ctx.Err() != nil || !settleStepPass(ctx, "s") {
		t.Error("a pass that began reporting must finish undisturbed")
	}
	ctx, dropped := newStepPass(context.Background(), 1)
	if !dropped.supersede() || settleStepPass(ctx, "s") || !errors.Is(context.Cause(ctx), ErrStepSuperseded) {
		t.Error("a superseded pass must be cancelled and must not report")
	}
}

// TestCycleReentry_DuringForcedStructOutput: the pass is replaced after its
// attempts ended, during the extra turn that asks for the missing document.
// The prose it already has must not complete the step.
func TestCycleReentry_DuringForcedStructOutput(t *testing.T) {
	forcing := make(chan struct{})
	f := goBackFlow("test-supersede-forced", Step{Output: passSchema})
	run := runPasses(t, context.Background(), f, 5*time.Second, func(ctx context.Context, _ *stubQuerier, step string, call int) agentpkg.AgentEvent {
		switch {
		case step == "back":
			<-forcing
			return loopRespond(`{"choice":"new"}`)
		case step == "build" && call == 1:
			return textEvent("prose instead of a document")
		case step == "build" && call == 2:
			close(forcing)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			return cancelledEvent(ctx)
		case step == "build":
			return loopRespond(`{"built":true}`)
		}
		return textEvent("ok")
	})
	if got := run.count("build", FlowStatusCompleted); got != 1 {
		t.Errorf("build completed %d times, want only the new pass; states %v", got, statusesOf(run.states))
	}
	if _, _, output, _ := run.row(t, "build"); output != `{"built":true}` {
		t.Errorf("build output = %q, want the new pass's", output)
	}
}
