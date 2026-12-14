package flow

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/hooks"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/opencode-ai/opencode/internal/session"
)

// stubQuerier records calls to delete operations and returns pre-configured flow states.
// All methods are safe for concurrent use.
type stubQuerier struct {
	db.QuerierWithTx

	mu                      sync.Mutex
	flowStates              []db.FlowState
	deletedFlowRootSessions []string
	createdFlowStates       []db.CreateFlowStateParams
}

// snapshotFlowStates returns a copy of the current flow_states slice under
// the lock. Use this from tests that read state after the flow finishes —
// the lock + copy gives the race detector a clean happens-before edge.
func (q *stubQuerier) snapshotFlowStates() []db.FlowState {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]db.FlowState, len(q.flowStates))
	copy(out, q.flowStates)
	return out
}

func (q *stubQuerier) ListFlowStatesByRootSession(_ context.Context, rootSessionID string) ([]db.FlowState, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var result []db.FlowState
	for _, fs := range q.flowStates {
		if fs.RootSessionID == rootSessionID {
			result = append(result, fs)
		}
	}
	return result, nil
}

func (q *stubQuerier) DeleteFlowStatesByRootSession(_ context.Context, rootSessionID string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.deletedFlowRootSessions = append(q.deletedFlowRootSessions, rootSessionID)
	var remaining []db.FlowState
	for _, fs := range q.flowStates {
		if fs.RootSessionID != rootSessionID {
			remaining = append(remaining, fs)
		}
	}
	q.flowStates = remaining
	return nil
}

func (q *stubQuerier) GetFlowState(_ context.Context, sessionID string) (db.FlowState, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, fs := range q.flowStates {
		if fs.SessionID == sessionID {
			return fs, nil
		}
	}
	return db.FlowState{}, sql.ErrNoRows
}

func (q *stubQuerier) CreateFlowState(_ context.Context, arg db.CreateFlowStateParams) (db.FlowState, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.createdFlowStates = append(q.createdFlowStates, arg)
	now := time.Now().Unix()
	fs := db.FlowState{
		SessionID:      arg.SessionID,
		RootSessionID:  arg.RootSessionID,
		FlowID:         arg.FlowID,
		StepID:         arg.StepID,
		Status:         arg.Status,
		Args:           arg.Args,
		Output:         arg.Output,
		IsStructOutput: arg.IsStructOutput,
		Iteration:      arg.Iteration,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	q.flowStates = append(q.flowStates, fs)
	return fs, nil
}

func (q *stubQuerier) UpdateFlowState(_ context.Context, arg db.UpdateFlowStateParams) (db.FlowState, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now().Unix()
	updated := db.FlowState{
		SessionID:      arg.SessionID,
		Status:         arg.Status,
		Args:           arg.Args,
		Output:         arg.Output,
		IsStructOutput: arg.IsStructOutput,
		Iteration:      arg.Iteration,
		UpdatedAt:      now,
	}
	for i, fs := range q.flowStates {
		if fs.SessionID == arg.SessionID {
			// Preserve immutable fields and CreatedAt
			updated.RootSessionID = fs.RootSessionID
			updated.FlowID = fs.FlowID
			updated.StepID = fs.StepID
			updated.CreatedAt = fs.CreatedAt
			q.flowStates[i] = updated
			return updated, nil
		}
	}
	return updated, nil
}

func (q *stubQuerier) WithTx(_ *sql.Tx) db.QuerierWithTx { return q }

// stubSessions records delete calls and provides minimal session operations.
type stubSessions struct {
	session.Service
	deletedIDs     []string
	deletedTreeIDs []string
}

func (s *stubSessions) Delete(_ context.Context, id string) error {
	s.deletedIDs = append(s.deletedIDs, id)
	return nil
}

func (s *stubSessions) DeleteTree(_ context.Context, id string) error {
	s.deletedTreeIDs = append(s.deletedTreeIDs, id)
	return nil
}

func (s *stubSessions) Get(_ context.Context, _ string) (session.Session, error) {
	return session.Session{}, fmt.Errorf("not found")
}

func (s *stubSessions) CreateFlowSession(_ context.Context, id, rootSessionID, title string) (session.Session, error) {
	return session.Session{ID: id, RootSessionID: rootSessionID, Title: title}, nil
}

type stubPermissions struct {
	permission.Service
}

func (p *stubPermissions) AutoApproveSession(_ string) {}

func (p *stubPermissions) MarkUnattendedSession(_ string) {}

func (p *stubPermissions) MarkInteractiveSession(_ string) {}

func (p *stubPermissions) RemoveInteractiveSession(_ string) {}

// stubAgent returns a response event immediately. If responses is non-empty,
// successive Run calls return the scripted events in order; otherwise a default
// "done" text response is returned. Prompts received are captured into
// `prompts` for assertions. Safe for concurrent Run calls.
type stubAgent struct {
	*pubsub.Broker[agentpkg.AgentEvent]

	mu          sync.Mutex
	responses   []agentpkg.AgentEvent
	calls       int
	prompts     []string
	runOpts     []agentpkg.RunOptions // per-call RunOptions (to assert forcing)
	ctxDeadline []bool                // per-call: did the ctx carry a deadline
	sessionIDs  []string              // per-call session id (to assert retries reuse one session)
	maxTurns    []int                 // per-call turn budget (to assert each retry gets a full one)
	jobArgs     []map[string]any      // per-call job args carried on the run ctx (nil when none)
	flowArgs    []map[string]string   // per-call telemetry flow args carried on the run ctx (nil when none)
}

func newStubAgent() *stubAgent {
	return &stubAgent{Broker: pubsub.NewBroker[agentpkg.AgentEvent]()}
}

func (a *stubAgent) snapshotPrompts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.prompts))
	copy(out, a.prompts)
	return out
}

func (a *stubAgent) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *stubAgent) Run(ctx context.Context, sessionID string, prompt string, maxTurns int, atts ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	return a.RunWith(ctx, sessionID, prompt, maxTurns, agentpkg.RunOptions{}, atts...)
}

func (a *stubAgent) snapshotJobArgs() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]map[string]any, len(a.jobArgs))
	copy(out, a.jobArgs)
	return out
}

func (a *stubAgent) snapshotFlowArgs() []map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]map[string]string, len(a.flowArgs))
	copy(out, a.flowArgs)
	return out
}

func (a *stubAgent) snapshotRunOpts() []agentpkg.RunOptions {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]agentpkg.RunOptions, len(a.runOpts))
	copy(out, a.runOpts)
	return out
}

func (a *stubAgent) snapshotSessionIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.sessionIDs))
	copy(out, a.sessionIDs)
	return out
}

func (a *stubAgent) snapshotMaxTurns() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]int, len(a.maxTurns))
	copy(out, a.maxTurns)
	return out
}

func (a *stubAgent) snapshotCtxDeadline() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]bool, len(a.ctxDeadline))
	copy(out, a.ctxDeadline)
	return out
}

func (a *stubAgent) RunWith(ctx context.Context, sessionID string, prompt string, maxTurns int, opts agentpkg.RunOptions, _ ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	a.mu.Lock()
	a.prompts = append(a.prompts, prompt)
	a.runOpts = append(a.runOpts, opts)
	a.sessionIDs = append(a.sessionIDs, sessionID)
	a.maxTurns = append(a.maxTurns, maxTurns)
	_, hasDeadline := ctx.Deadline()
	a.ctxDeadline = append(a.ctxDeadline, hasDeadline)
	jobArgs, _ := tools.JobArgsFromContext(ctx)
	a.jobArgs = append(a.jobArgs, jobArgs)
	flowArgs, _ := ctx.Value(tools.FlowArgsContextKey).(map[string]string)
	a.flowArgs = append(a.flowArgs, flowArgs)
	ch := make(chan agentpkg.AgentEvent, 1)
	var event agentpkg.AgentEvent
	if len(a.responses) > 0 {
		idx := a.calls
		if idx >= len(a.responses) {
			idx = len(a.responses) - 1
		}
		a.calls++
		event = a.responses[idx]
	} else {
		a.calls++
		event = agentpkg.AgentEvent{
			Type: agentpkg.AgentEventTypeResponse,
			Message: message.Message{
				Role:  message.Assistant,
				Parts: []message.ContentPart{message.TextContent{Text: "done"}},
			},
		}
	}
	a.mu.Unlock()
	ch <- event
	close(ch)
	return ch, nil
}

func (a *stubAgent) AgentID() config.AgentName               { return "coder" }
func (a *stubAgent) Model() models.Model                     { return models.Model{} }
func (a *stubAgent) Tools() []tools.BaseTool                 { return nil }
func (a *stubAgent) ResolvedTools() ([]tools.BaseTool, bool) { return nil, true }
func (a *stubAgent) Cancel(_ string)                         {}
func (a *stubAgent) IsSessionBusy(_ string) bool             { return false }
func (a *stubAgent) IsBusy() bool                            { return false }
func (a *stubAgent) TryLockSession(_ string) bool            { return true }
func (a *stubAgent) UnlockSession(_ string)                  {}
func (a *stubAgent) Update(_ config.AgentName, _ models.ModelID) (models.Model, error) {
	return models.Model{}, nil
}
func (a *stubAgent) Summarize(_ context.Context, _ string) error     { return nil }
func (a *stubAgent) SummarizeSync(_ context.Context, _ string) error { return nil }
func (a *stubAgent) GenerateRecap(_ context.Context, _ string) (string, error) {
	return "", nil
}

// stubAgentFactory returns the stubAgent.
type stubAgentFactory struct {
	agent *stubAgent
	// resets counts ResetStepCache calls so a test can assert the flow
	// runner drops the per-step agent memoisation between runs.
	resets int

	// newAgentCalls records the per-call arguments so a test can assert
	// runStep threads the step context + template vars through NewAgent.
	// Guarded by mu: flow steps dispatch concurrently.
	mu            sync.Mutex
	newAgentCalls []stubNewAgentCall
}

// stubNewAgentCall captures one NewAgent invocation's context-relevant args.
type stubNewAgentCall struct {
	agentID  string
	stepID   string
	stepCtx  *contextfile.StepContext
	vars     contextfile.TemplateVars
	override agentpkg.ModelOverride
}

func (f *stubAgentFactory) ResetStepCache() { f.resets++ }

func (f *stubAgentFactory) NewAgent(_ context.Context, agentID string, _ map[string]any, stepID string, _ bool, _ []bridge.PeerRef, stepCtx *contextfile.StepContext, flowVars contextfile.TemplateVars, override agentpkg.ModelOverride) (agentpkg.Service, error) {
	f.mu.Lock()
	f.newAgentCalls = append(f.newAgentCalls, stubNewAgentCall{agentID: agentID, stepID: stepID, stepCtx: stepCtx, vars: flowVars, override: override})
	f.mu.Unlock()
	if f.agent != nil {
		return f.agent, nil
	}
	return newStubAgent(), nil
}

// snapshotNewAgentCalls copies the recorded calls under the lock.
func (f *stubAgentFactory) snapshotNewAgentCalls() []stubNewAgentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]stubNewAgentCall, len(f.newAgentCalls))
	copy(out, f.newAgentCalls)
	return out
}

func (f *stubAgentFactory) InitPrimaryAgents(_ context.Context, _ map[string]any) ([]agentpkg.Service, error) {
	return nil, nil
}

func (f *stubAgentFactory) SetCronServices(_ tools.CronToolService, _ tools.CronScheduleHelper) {}

func (f *stubAgentFactory) CronServices() (tools.CronToolService, tools.CronScheduleHelper) {
	return nil, nil
}

func (f *stubAgentFactory) SetTodoStore(_ tools.TodoStore) {}

func (f *stubAgentFactory) TodoStore() tools.TodoStore {
	return nil
}

func (f *stubAgentFactory) SetQuestionService(_ question.Service) {}

func (f *stubAgentFactory) QuestionService() question.Service {
	return nil
}

func (f *stubAgentFactory) SetBridgeSender(_ tools.BridgeSender, _ *bridge.Config, _ string) {}

func (f *stubAgentFactory) BridgeSender() (tools.BridgeSender, *bridge.Config, string) {
	return nil, nil, ""
}

func (f *stubAgentFactory) SetHeartbeatConfigurer(_ tools.HeartbeatConfigurer) {}

func (f *stubAgentFactory) HeartbeatConfigurer() tools.HeartbeatConfigurer { return nil }

func (f *stubAgentFactory) SetHookRegistry(_ *hooks.Registry) {}

func (f *stubAgentFactory) HookRegistry() *hooks.Registry { return nil }

func registerTestFlow(t *testing.T, f Flow) {
	t.Helper()
	flowCacheLock.Lock()
	if flowCache == nil {
		flowCache = make(map[string]Flow)
	}
	flowCache[f.ID] = f
	flowCacheInit = true
	flowCacheLock.Unlock()
	t.Cleanup(Invalidate)
}

func TestRunFreshDeletesRunningStates(t *testing.T) {
	testFlow := Flow{
		ID:   "test-fresh",
		Name: "Test Fresh",
		Spec: FlowSpec{
			Steps: []Step{
				{ID: "step-one", Prompt: "do something"},
			},
		},
	}
	registerTestFlow(t, testFlow)

	rootSessionID := "prefix-test-fresh-step-one"

	q := &stubQuerier{
		flowStates: []db.FlowState{
			{
				SessionID:     "prefix-test-fresh-step-one",
				RootSessionID: rootSessionID,
				FlowID:        "test-fresh",
				StepID:        "step-one",
				Status:        string(FlowStatusRunning),
				Args:          sql.NullString{String: `{}`, Valid: true},
				CreatedAt:     time.Now().Unix(),
				UpdatedAt:     time.Now().Unix(),
			},
		},
	}
	sessions := &stubSessions{}

	svc := NewService(sessions, nil, q, &stubPermissions{}, &stubAgentFactory{})

	ctx := context.Background()
	agentEvents, flowStates, err := svc.Run(ctx, "prefix", "test-fresh", map[string]any{}, true)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	for range agentEvents {
	}
	for range flowStates {
	}

	if len(q.deletedFlowRootSessions) == 0 {
		t.Fatal("expected DeleteFlowStatesByRootSession to be called, but it was not")
	}
	if q.deletedFlowRootSessions[0] != rootSessionID {
		t.Errorf("deleted root session = %q, want %q", q.deletedFlowRootSessions[0], rootSessionID)
	}

	if len(sessions.deletedTreeIDs) == 0 {
		t.Fatal("expected session DeleteTree to be called, but it was not")
	}
	found := false
	for _, id := range sessions.deletedTreeIDs {
		if id == "prefix-test-fresh-step-one" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected session 'prefix-test-fresh-step-one' tree to be deleted, got %v", sessions.deletedTreeIDs)
	}

	if len(q.createdFlowStates) == 0 {
		t.Fatal("expected CreateFlowState to be called for fresh start, but it was not")
	}
	if q.createdFlowStates[0].StepID != "step-one" {
		t.Errorf("created flow state step = %q, want %q", q.createdFlowStates[0].StepID, "step-one")
	}
}

func TestRunWithoutFreshReturnsRunningStates(t *testing.T) {
	testFlow := Flow{
		ID:   "test-no-fresh",
		Name: "Test No Fresh",
		Spec: FlowSpec{
			Steps: []Step{
				{ID: "step-one", Prompt: "do something"},
			},
		},
	}
	registerTestFlow(t, testFlow)

	rootSessionID := "prefix-test-no-fresh-step-one"

	q := &stubQuerier{
		flowStates: []db.FlowState{
			{
				SessionID:     "prefix-test-no-fresh-step-one",
				RootSessionID: rootSessionID,
				FlowID:        "test-no-fresh",
				StepID:        "step-one",
				Status:        string(FlowStatusRunning),
				Args:          sql.NullString{String: `{}`, Valid: true},
				CreatedAt:     time.Now().Unix(),
				UpdatedAt:     time.Now().Unix(),
			},
		},
	}
	sessions := &stubSessions{}

	svc := NewService(sessions, nil, q, &stubPermissions{}, &stubAgentFactory{})

	ctx := context.Background()
	agentEvents, flowStates, err := svc.Run(ctx, "prefix", "test-no-fresh", map[string]any{}, false)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	var states []*FlowState
	for s := range flowStates {
		states = append(states, s)
	}
	for range agentEvents {
	}

	if len(q.deletedFlowRootSessions) != 0 {
		t.Errorf("expected no deletions, got %v", q.deletedFlowRootSessions)
	}

	if len(sessions.deletedIDs) != 0 {
		t.Errorf("expected no session deletions, got %v", sessions.deletedIDs)
	}
	if len(sessions.deletedTreeIDs) != 0 {
		t.Errorf("expected no session tree deletions, got %v", sessions.deletedTreeIDs)
	}

	if len(states) != 1 {
		t.Fatalf("expected 1 state re-emitted, got %d", len(states))
	}
	if states[0].Status != FlowStatusRunning {
		t.Errorf("re-emitted state status = %q, want %q", states[0].Status, FlowStatusRunning)
	}

	if len(q.createdFlowStates) != 0 {
		t.Errorf("expected no CreateFlowState calls, got %d", len(q.createdFlowStates))
	}
}

// TestRunStepStructOutputValidation exercises the structured-output validation
// guard inside runStep: when a step declares an Output schema, the agent's
// response must include a non-empty StructOutput. Otherwise the step must fail
// (and retry per Fallback.Retry before giving up).
func TestRunStepStructOutputValidation(t *testing.T) {
	tests := []struct {
		name         string
		responses    []agentpkg.AgentEvent
		retry        int
		wantStatus   FlowStatus
		wantCalls    int
		wantOutputIs string // expected substring of failed-state output, when failing
	}{
		{
			name: "text fallback succeeds when struct output missing but text present",
			responses: []agentpkg.AgentEvent{
				{
					Type: agentpkg.AgentEventTypeResponse,
					Message: message.Message{
						Role:  message.Assistant,
						Parts: []message.ContentPart{message.TextContent{Text: "plain text, no struct"}},
					},
				},
			},
			retry:      2,
			wantStatus: FlowStatusCompleted,
			// 2 calls: the agentic turn returns prose, then the forcing
			// wrap-up turn is attempted once. The stub replays the same prose
			// (no struct_output), so the step gracefully falls back to the
			// text — behavior preserved, one extra forced attempt.
			wantCalls: 2,
		},
		{
			name: "empty struct output content is force-attempted then fails",
			responses: []agentpkg.AgentEvent{
				{
					Type:         agentpkg.AgentEventTypeResponse,
					Message:      message.Message{Role: message.Assistant},
					StructOutput: &message.ToolResult{Name: "struct_output", Content: ""},
				},
			},
			retry:      0,
			wantStatus: FlowStatusFailed,
			// The empty struct_output triggers the last-ditch forcing turn; the
			// stub replays the same empty result, so the step still fails — but
			// only after that one forced attempt (2 calls).
			wantCalls:    2,
			wantOutputIs: "expects structured output",
		},
		{
			name: "empty response is force-attempted then fails",
			responses: []agentpkg.AgentEvent{
				{
					Type:    agentpkg.AgentEventTypeResponse,
					Message: message.Message{Role: message.Assistant},
				},
			},
			retry:      0,
			wantStatus: FlowStatusFailed,
			// Empty response now triggers one bounded forcing turn before the
			// step is failed (supersedes the old "empty stays a retryable
			// failure"); the stub replays empty, so it still fails after 2 calls.
			wantCalls:    2,
			wantOutputIs: "expects structured output",
		},
		{
			name: "retry succeeds after initial empty response",
			responses: []agentpkg.AgentEvent{
				{
					Type:    agentpkg.AgentEventTypeResponse,
					Message: message.Message{Role: message.Assistant},
				},
				{
					Type:         agentpkg.AgentEventTypeResponse,
					Message:      message.Message{Role: message.Assistant},
					StructOutput: &message.ToolResult{Name: "struct_output", Content: `{"status":"done"}`},
				},
			},
			retry:      1,
			wantStatus: FlowStatusCompleted,
			wantCalls:  2,
		},
		{
			name: "valid struct output passes on first attempt",
			responses: []agentpkg.AgentEvent{
				{
					Type:         agentpkg.AgentEventTypeResponse,
					Message:      message.Message{Role: message.Assistant},
					StructOutput: &message.ToolResult{Name: "struct_output", Content: `{"status":"done"}`},
				},
			},
			retry:      0,
			wantStatus: FlowStatusCompleted,
			wantCalls:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := Step{
				ID:     "step-one",
				Prompt: "do something",
				Output: &StepOutput{Schema: map[string]any{"type": "object"}},
			}
			if tt.retry > 0 {
				step.Fallback = &Fallback{Retry: tt.retry}
			}

			testFlow := Flow{
				ID:   "test-struct-output-" + tt.name,
				Name: "Test Struct Output",
				Spec: FlowSpec{Steps: []Step{step}},
			}
			registerTestFlow(t, testFlow)

			agent := &stubAgent{
				Broker:    pubsub.NewBroker[agentpkg.AgentEvent](),
				responses: tt.responses,
			}
			q := &stubQuerier{}
			sessions := &stubSessions{}

			svc := NewService(sessions, nil, q, &stubPermissions{}, &stubAgentFactory{agent: agent})

			agentEvents, flowStates, err := svc.Run(context.Background(), "prefix", testFlow.ID, map[string]any{}, true)
			if err != nil {
				t.Fatalf("Run() error: %v", err)
			}

			var states []*FlowState
			for s := range flowStates {
				states = append(states, s)
			}
			for range agentEvents {
			}

			if c := agent.callCount(); c != tt.wantCalls {
				t.Errorf("agent Run calls = %d, want %d", c, tt.wantCalls)
			}

			var terminal *FlowState
			for _, s := range states {
				if s.Status == FlowStatusFailed || s.Status == FlowStatusCompleted {
					terminal = s
				}
			}
			if terminal == nil {
				t.Fatalf("expected terminal state, got states: %+v", states)
			}
			if terminal.Status != tt.wantStatus {
				t.Errorf("terminal status = %q, want %q", terminal.Status, tt.wantStatus)
			}
			if tt.wantOutputIs != "" && !containsSubstring(terminal.Output, tt.wantOutputIs) {
				t.Errorf("terminal output = %q, want to contain %q", terminal.Output, tt.wantOutputIs)
			}
		})
	}
}

// TestRunStepStructOutputValidationSkippedWithoutSchema verifies that steps
// without an Output schema accept responses with no struct output (regression
// guard against widening the new check).
func TestRunStepStructOutputValidationSkippedWithoutSchema(t *testing.T) {
	testFlow := Flow{
		ID:   "test-no-schema",
		Name: "Test No Schema",
		Spec: FlowSpec{
			Steps: []Step{{ID: "step-one", Prompt: "do something"}},
		},
	}
	registerTestFlow(t, testFlow)

	agent := &stubAgent{
		Broker: pubsub.NewBroker[agentpkg.AgentEvent](),
		responses: []agentpkg.AgentEvent{
			{
				Type:    agentpkg.AgentEventTypeResponse,
				Message: message.Message{Role: message.Assistant}, // empty
			},
		},
	}
	q := &stubQuerier{}
	sessions := &stubSessions{}
	svc := NewService(sessions, nil, q, &stubPermissions{}, &stubAgentFactory{agent: agent})

	agentEvents, flowStates, err := svc.Run(context.Background(), "prefix", testFlow.ID, map[string]any{}, true)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	var states []*FlowState
	for s := range flowStates {
		states = append(states, s)
	}
	for range agentEvents {
	}

	if c := agent.callCount(); c != 1 {
		t.Errorf("agent Run calls = %d, want 1 (no retry expected)", c)
	}
	var terminal *FlowState
	for _, s := range states {
		if s.Status == FlowStatusFailed || s.Status == FlowStatusCompleted {
			terminal = s
		}
	}
	if terminal == nil {
		t.Fatalf("expected terminal state, got states: %+v", states)
	}
	if terminal.Status != FlowStatusCompleted {
		t.Errorf("terminal status = %q, want %q", terminal.Status, FlowStatusCompleted)
	}
}

// TestRunRecoverRunningResumesRunningStep (GENAI-352): a `running` row
// normally means a live process owns the flow, so Run only replays it (see
// TestRunWithoutFreshReturnsRunningStates). With RecoverRunning the caller
// asserts that owner is dead — the orchestrator watched its pod get killed
// mid-step — and the runtime must re-enter the step with its persisted
// args in its own session, deleting nothing, so the step actually runs to
// a terminal state instead of being echoed back as "running" forever.
func TestRunRecoverRunningResumesRunningStep(t *testing.T) {
	testFlow := Flow{
		ID:   "test-recover",
		Name: "Test Recover",
		Spec: FlowSpec{
			Steps: []Step{
				{ID: "step-one", Prompt: "do something"},
			},
		},
	}
	registerTestFlow(t, testFlow)

	rootSessionID := "prefix-test-recover-step-one"
	q := &stubQuerier{
		flowStates: []db.FlowState{
			{
				SessionID:     rootSessionID,
				RootSessionID: rootSessionID,
				FlowID:        "test-recover",
				StepID:        "step-one",
				Status:        string(FlowStatusRunning),
				Args:          sql.NullString{String: `{"k":"persisted"}`, Valid: true},
				CreatedAt:     time.Now().Unix(),
				UpdatedAt:     time.Now().Unix(),
			},
		},
	}
	sessions := &stubSessions{}
	svc := NewService(sessions, nil, q, &stubPermissions{}, &stubAgentFactory{})

	agentEvents, flowStates, err := svc.RunWithOptions(context.Background(), "prefix", "test-recover", map[string]any{}, RunOptions{RecoverRunning: true})
	if err != nil {
		t.Fatalf("RunWithOptions() error: %v", err)
	}
	var states []*FlowState
	for s := range flowStates {
		states = append(states, s)
	}
	for range agentEvents {
	}

	if len(q.deletedFlowRootSessions) != 0 || len(sessions.deletedTreeIDs) != 0 || len(sessions.deletedIDs) != 0 {
		t.Errorf("recovery must delete nothing: flow states %v, trees %v, sessions %v", q.deletedFlowRootSessions, sessions.deletedTreeIDs, sessions.deletedIDs)
	}
	terminal := false
	for _, st := range states {
		if st.StepID == "step-one" && (st.Status == FlowStatusCompleted || st.Status == FlowStatusFailed) {
			terminal = true
		}
	}
	if !terminal {
		var got []string
		for _, st := range states {
			got = append(got, string(st.Status))
		}
		t.Fatalf("the running step must be re-executed to a terminal state, got states %v", got)
	}
	if len(q.createdFlowStates) != 0 {
		t.Errorf("recovery re-enters the existing row; it must not create a new flow state (got %d)", len(q.createdFlowStates))
	}
}
