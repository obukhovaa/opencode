package agent

import (
	"context"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
)

// streamingProvider replays scriptedProvider's responses the way a streaming
// provider delivers them: reasoning and text as deltas, then the completion.
// The text reaches the message only through the delta, as in production.
type streamingProvider struct {
	*scriptedProvider
}

func (p streamingProvider) StreamResponse(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) <-chan provider.ProviderEvent {
	complete := <-p.scriptedProvider.StreamResponse(ctx, msgs, ts)
	ch := make(chan provider.ProviderEvent, 3)
	for _, r := range complete.Response.Reasoning {
		ch <- provider.ProviderEvent{Type: provider.EventThinkingDelta, Thinking: r.Thinking}
	}
	if complete.Response.Content != "" {
		ch <- provider.ProviderEvent{Type: provider.EventContentDelta, Content: complete.Response.Content}
	}
	ch <- complete
	close(ch)
	return ch
}

// guardFixture is a Piano AI-shaped agent: a lookup tool and a question tool
// whose Run calls count the questions that reached the user.
type guardFixture struct {
	a        *agent
	p        *scriptedProvider
	lookup   *repeatResultTool
	question *repeatResultTool
}

func newGuardFixture(t *testing.T, flag bool, turns ...*provider.ProviderResponse) *guardFixture {
	t.Helper()
	withFreshTaskRegistry(t)
	f := &guardFixture{
		lookup: &repeatResultTool{name: "read_onboarding_status", result: func(int) (tools.ToolResponse, error) {
			return tools.NewTextResponse(`{"step":"configure paywall"}`), nil
		}},
		question: &repeatResultTool{name: tools.QuestionToolName, result: func(int) (tools.ToolResponse, error) {
			r := tools.NewTextResponse(`User has answered your questions: "Go there?"="Not now".`)
			r.UserInputDelivered = true
			return r, nil
		}},
	}
	f.p = &scriptedProvider{respond: func(n int, _ bool) *provider.ProviderResponse {
		if n <= len(turns) {
			return turns[n-1]
		}
		return endTurn()
	}}
	f.a = newLoopAgentWithTools(t, streamingProvider{f.p}, []tools.BaseTool{f.lookup, f.question})
	f.a.answerBeforeQuestion = flag
	return f
}

func (f *guardFixture) run(t *testing.T, sessionID, userText string) {
	t.Helper()
	res := f.a.processGeneration(context.Background(), sessionID, userText, 20, nil, RunOptions{NonInteractive: true})
	if res.Error != nil {
		t.Fatal(res.Error)
	}
}

func guardTurn(text string, calls ...message.ToolCall) *provider.ProviderResponse {
	return &provider.ProviderResponse{
		Content:      text,
		ToolCalls:    calls,
		Reasoning:    []message.ReasoningContent{{Thinking: "Your onboarding is on step 3, configure paywall.", Signature: "sig"}},
		FinishReason: message.FinishReasonToolUse,
	}
}

func questionResults(t *testing.T, a *agent, sessionID string) []message.ToolResult {
	t.Helper()
	var out []message.ToolResult
	for _, r := range toolResultsOf(t, a, sessionID) {
		if r.Name == tools.QuestionToolName {
			out = append(out, r)
		}
	}
	return out
}

func assertHeldBack(t *testing.T, r message.ToolResult) {
	t.Helper()
	if r.IsError {
		t.Error("held-back result is an error; the bridge would post it as a ✗ line")
	}
	if r.Content != questionHeldBackMessage {
		t.Errorf("held-back result = %q; want the guard hint", r.Content)
	}
}

func TestQuestionGuard_AgentWithoutFlag(t *testing.T) {
	f := newGuardFixture(t, false,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1 (no flag, no guard)", got)
	}
}

// CD-5992: after the user's message the agent looks the answer up, then
// emits reasoning with no text and a question.
func TestQuestionGuard_AnswerOnlyInReasoningThenOffer(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Fatalf("questions shown = %d; want 0", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 1 {
		t.Fatalf("question results = %d; want 1", len(results))
	}
	assertHeldBack(t, results[0])
	if got := f.p.callCount(); got != 3 {
		t.Errorf("model calls = %d; want 3 (the held-back call gets the model another turn)", got)
	}
}

func TestQuestionGuard_ModelRecovers(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("Your setup is on step 3: configure the paywall.", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Fatalf("questions shown = %d; want 1 (the call after the reply text)", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 2 {
		t.Fatalf("question results = %d; want 2", len(results))
	}
	assertHeldBack(t, results[0])
	if results[1].Content == questionHeldBackMessage {
		t.Error("the question after the reply text was held back")
	}
}

func TestQuestionGuard_TextAlreadyShown(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("Let me check your setup.", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1", got)
	}
}

func TestQuestionGuard_BlankTextDoesNotCount(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn(" \n\t", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0 (whitespace is no reply)", got)
	}
}

func TestQuestionGuard_ClarifyingQuestionBeforeAnyLookup(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "set it up")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1", got)
	}
}

func TestQuestionGuard_AutoAnsweredSession(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	perms := permission.NewPermissionService()
	perms.AutoApproveSession(t.Name())
	perms.MarkUnattendedSession(t.Name())
	f.a.permissions = perms
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("question runs = %d; want 1 (the guard does not run where questions are auto-answered)", got)
	}
}

func TestQuestionGuard_OtherCallsInSameMessage(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call("read_onboarding_status", 2), call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.lookup.calls.Load(); got != 2 {
		t.Errorf("lookups run = %d; want 2 (the call beside the held-back question runs)", got)
	}
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0", got)
	}
	for _, r := range toolResultsOf(t, f.a, t.Name()) {
		if r.Name == "read_onboarding_status" && r.Content != `{"step":"configure paywall"}` {
			t.Errorf("lookup result = %q; want its own output", r.Content)
		}
	}
}

func TestQuestionGuard_ModelIgnoresHint(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1 (the guard fires once per user message)", got)
	}
}

func TestQuestionGuard_TwoQuestionsInOneMessage(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1), call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	held := 0
	for _, r := range results {
		if r.Content == questionHeldBackMessage {
			held++
		}
	}
	if held != 1 {
		t.Errorf("held-back questions = %d; want 1", held)
	}
}

func TestQuestionGuard_NewUserMessageRearms(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		endTurn(),
		guardTurn("", call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	f.run(t, t.Name(), "and now?")
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 2 {
		t.Fatalf("question results = %d; want 2", len(results))
	}
	for _, r := range results {
		assertHeldBack(t, r)
	}
}

func TestQuestionGuard_DoesNotResetLoopTracker(t *testing.T) {
	f := newGuardFixture(t, true, guardTurn("", call(tools.QuestionToolName, 1)))
	tracker := newCallTracker()
	for i := 0; i < 2; i++ {
		tracker.Track("read_onboarding_status", "{}", message.ToolResult{Type: message.ToolResultTypeText, Content: "same"})
	}
	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "which step?"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("read_onboarding_status", 1)}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "read_onboarding_status-1", Name: "read_onboarding_status", Content: "same"}}},
	}
	_, results, err := f.a.streamAndHandleEvents(context.Background(), t.Name(), history, []tools.BaseTool{f.lookup, f.question}, tracker)
	if err != nil {
		t.Fatal(err)
	}
	assertHeldBack(t, results.ToolResults()[0])
	if got := tracker.streakCount["read_onboarding_status"]; got != 2 {
		t.Errorf("loop streak = %d; want 2 (a held-back question delivers no answer)", got)
	}
}

func TestQuestionNeedsReplyFirst_SyntheticUserMessageKeepsWindow(t *testing.T) {
	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "which step?"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("read_onboarding_status", 1)}},
		{Role: message.User, Synthetic: true, Parts: []message.ContentPart{message.TextContent{Text: "background task finished"}}},
	}
	current := message.Message{Role: message.Assistant, Parts: []message.ContentPart{call(tools.QuestionToolName, 1)}}
	if !questionNeedsReplyFirst(history, current) {
		t.Error("a synthetic user message is not the person's message and must not start a new window")
	}
}
