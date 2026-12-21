package flow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/inbox"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

func TestStepInputAttemptsKeepUnstoredFilesAndDropStoredFiles(t *testing.T) {
	calls := 0
	atts := []message.Attachment{{FileName: "A.txt", Content: []byte("A")}}
	delivery := StepDelivery{MessageID: "steer-A", Attachments: atts, InputStored: func() { calls++ }}
	ctx := WithStepDelivery(context.Background(), delivery)
	attempts := stepInputAttempts{delivery: stepDeliveryFromContext(ctx)}
	first := agentpkg.RunOptions{}
	require.Equal(t, atts, attempts.prepare(&first))
	require.Equal(t, "steer-A", first.DeliveryMessageID)
	require.Zero(t, calls)
	// A pre-storage error does not acknowledge or consume this attempt's files.
	retry := agentpkg.RunOptions{}
	require.Equal(t, atts, attempts.prepare(&retry))
	require.Equal(t, "steer-A", retry.DeliveryMessageID)
	retry.InputStored()
	require.Equal(t, 1, calls)
	afterStore := agentpkg.RunOptions{}
	require.Empty(t, attempts.prepare(&afterStore))
	require.Empty(t, afterStore.DeliveryMessageID)
	require.Nil(t, afterStore.InputStored)
}

type deliveryCaptureAgent struct {
	agentpkg.Service
	calls int
	t     *testing.T
}

func (a *deliveryCaptureAgent) RunWith(ctx context.Context, sessionID, prompt string, _ int, opts agentpkg.RunOptions, atts ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	a.calls++
	result := agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse}
	if a.calls == 1 {
		require.Equal(a.t, "delivery", opts.DeliveryMessageID)
		require.Len(a.t, atts, 1)
		opts.InputStored()
		inbox.Default().Push(sessionID, nil, inbox.Item{Text: "continue"})
		result = agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Cause: agentpkg.ErrTurnStopped, Error: agentpkg.ErrRequestCancelled}
	} else {
		require.Empty(a.t, prompt)
		require.Empty(a.t, atts)
		require.Empty(a.t, opts.DeliveryMessageID)
		require.Nil(a.t, opts.InputStored)
	}
	ch := make(chan agentpkg.AgentEvent, 1)
	ch <- result
	close(ch)
	return ch, nil
}
func TestStepInputStoppedTurnResumesWithoutFiles(t *testing.T) {
	const sessionID = "durable-input-stop"
	defer inbox.Default().Clear(sessionID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &deliveryCaptureAgent{t: t}
	stored := false
	_, err := (&service{}).runStepTurns(ctx, Step{Interactive: true}, a, sessionID, "prompt", agentpkg.RunOptions{DeliveryMessageID: "delivery", InputStored: func() { stored = true }}, nil, message.Attachment{FileName: "A"})
	require.NoError(t, err)
	require.True(t, stored)
	require.Equal(t, 2, a.calls)
}

type persistedInputAgent struct {
	*stubAgent
	t     *testing.T
	q     *stubQuerier
	calls int
}

func (a *persistedInputAgent) RunWith(ctx context.Context, sid, prompt string, _ int, opts agentpkg.RunOptions, atts ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	a.calls++
	state, err := a.q.GetFlowState(ctx, sid)
	require.NoError(a.t, err)
	require.Equal(a.t, "running", state.Status)
	require.Contains(a.t, state.Args.String, "_flow_inbox_group")
	result := agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeResponse, Message: message.Message{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "done"}}}}
	if a.calls == 1 {
		require.Equal(a.t, "steer-files", opts.DeliveryMessageID)
		require.Len(a.t, atts, 1)
		opts.InputStored()
		result = agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: errors.New("retry once after storage")}
	} else {
		require.Empty(a.t, opts.DeliveryMessageID)
		require.Empty(a.t, atts)
		require.NotEmpty(a.t, prompt)
	}
	ch := make(chan agentpkg.AgentEvent, 1)
	ch <- result
	close(ch)
	return ch, nil
}

type persistedInputFactory struct {
	*stubAgentFactory
	agent *persistedInputAgent
}

func (f *persistedInputFactory) NewAgent(context.Context, string, map[string]any, string, bool, []bridge.PeerRef, *contextfile.StepContext, contextfile.TemplateVars, agentpkg.ModelOverride) (agentpkg.Service, error) {
	return f.agent, nil
}

func TestStepInputPersistsGroupBeforeFirstAttemptAndRetriesWithoutFiles(t *testing.T) {
	const flowID = "input-group"
	registerTestFlow(t, Flow{ID: flowID, Name: flowID, Spec: FlowSpec{Steps: []Step{{ID: "work", Agent: "reviewer", Prompt: "work", Fallback: &Fallback{Retry: 1}}}}})
	q := &stubQuerier{}
	actor := &persistedInputAgent{stubAgent: &stubAgent{Broker: pubsub.NewBroker[agentpkg.AgentEvent]()}, t: t, q: q}
	svc := NewService(&stubSessions{}, &stubMessages{}, q, newInteractivePermissions(), &persistedInputFactory{stubAgentFactory: &stubAgentFactory{}, agent: actor})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stored := false
	events, states, err := svc.RunWithOptions(ctx, "input-prefix", flowID, copyArgs(reviewerArgs), RunOptions{BeforeStep: func(ctx context.Context, _ *Step, args map[string]any) (context.Context, error) {
		entry := StepEntryFromContext(ctx)
		require.NotEmpty(t, entry.SessionID)
		require.Equal(t, 1, entry.Iteration)
		args["_flow_inbox_group"] = map[string]any{"sessionId": entry.SessionID, "iteration": entry.Iteration, "ids": []string{"A"}}
		return WithStepDelivery(ctx, StepDelivery{MessageID: "steer-files", Attachments: []message.Attachment{{FileName: "A"}}, InputStored: func() { stored = true }}), nil
	}})
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		for range events {
		}
		close(done)
	}()
	completed := false
	for state := range states {
		if state.Status == FlowStatusCompleted {
			completed = true
		}
	}
	<-done
	require.True(t, completed)
	require.True(t, stored)
	require.Equal(t, 2, actor.calls)
}
