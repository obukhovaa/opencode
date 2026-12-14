package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/question"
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

// shownQuestionTool stands in for the question tool: each Run is a question
// that reached the user, and it keeps the input it was shown with.
type shownQuestionTool struct {
	repeatResultTool
	mu     sync.Mutex
	inputs []string
}

func (q *shownQuestionTool) Run(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
	q.mu.Lock()
	q.inputs = append(q.inputs, call.Input)
	q.mu.Unlock()
	return q.repeatResultTool.Run(ctx, call)
}

func (q *shownQuestionTool) shownMessages() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.inputs))
	for _, in := range q.inputs {
		out = append(out, questionCallMessage(in))
	}
	return out
}

// guardFixture is a Piano AI-shaped agent: a lookup tool and a question tool
// whose Run calls count the questions that reached the user.
type guardFixture struct {
	a        *agent
	p        *scriptedProvider
	lookup   *repeatResultTool
	question *shownQuestionTool
}

func newGuardFixture(t *testing.T, flag bool, turns ...*provider.ProviderResponse) *guardFixture {
	t.Helper()
	withFreshTaskRegistry(t)
	f := &guardFixture{
		lookup: &repeatResultTool{name: "read_onboarding_status", result: func(int) (tools.ToolResponse, error) {
			return tools.NewTextResponse(`{"step":"configure paywall"}`), nil
		}},
		question: &shownQuestionTool{repeatResultTool: repeatResultTool{name: tools.QuestionToolName, result: func(int) (tools.ToolResponse, error) {
			r := tools.NewTextResponse(`User has answered your questions: "Go there?"="Not now".`)
			r.UserInputDelivered = true
			return r, nil
		}}},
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

func (f *guardFixture) run(t *testing.T, sessionID, userText string) AgentEvent {
	t.Helper()
	res := f.a.processGeneration(context.Background(), sessionID, userText, 20, nil, RunOptions{NonInteractive: true})
	if res.Error != nil {
		t.Fatal(res.Error)
	}
	return res
}

func guardTurn(text string, calls ...message.ToolCall) *provider.ProviderResponse {
	return &provider.ProviderResponse{
		Content:      text,
		ToolCalls:    calls,
		Reasoning:    []message.ReasoningContent{{Thinking: "Your onboarding is on step 3, configure paywall.", Signature: "sig"}},
		FinishReason: message.FinishReasonToolUse,
	}
}

// askWith is a question call whose message argument carries msg.
func askWith(n int, msg string) message.ToolCall {
	input, _ := json.Marshal(map[string]any{
		"message":   msg,
		"questions": []map[string]any{{"question": "Take you there?", "options": []map[string]string{{"label": "Yes", "description": "Go"}}}},
	})
	return message.ToolCall{ID: fmt.Sprintf("%s-%d", tools.QuestionToolName, n), Name: tools.QuestionToolName, Input: string(input), Finished: true}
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

func assertNoErrorResults(t *testing.T, a *agent, sessionID string) {
	t.Helper()
	for _, r := range toolResultsOf(t, a, sessionID) {
		if r.IsError {
			t.Errorf("%s result is an error: %q", r.Name, r.Content)
		}
	}
}

const stepAnswer = "Your setup is on step 3: configure the paywall."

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

func TestQuestionGuard_AgentWithoutFlagCarriesMessage(t *testing.T) {
	f := newGuardFixture(t, false,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", askWith(1, stepAnswer)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.shownMessages(); len(got) != 1 || got[0] != stepAnswer {
		t.Errorf("shown question messages = %q; want the answer once", got)
	}
}

// CD-5992: after the user's message the agent looks the answer up, then
// emits reasoning with no text and a question, and retries the same way.
func TestQuestionGuard_AnswerOnlyInReasoningHeldBackTwice(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Fatalf("questions shown = %d; want 0", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 2 {
		t.Fatalf("question results = %d; want 2", len(results))
	}
	for _, r := range results {
		assertHeldBack(t, r)
	}
	if got := f.p.callCount(); got != 4 {
		t.Errorf("model calls = %d; want 4 (each held-back call gets the model another turn)", got)
	}
}

func TestQuestionGuard_RetryWithMessagePasses(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", askWith(3, stepAnswer)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.shownMessages(); len(got) != 1 || got[0] != stepAnswer {
		t.Fatalf("shown question messages = %q; want the answer once", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 3 {
		t.Fatalf("question results = %d; want 3", len(results))
	}
	assertHeldBack(t, results[0])
	assertHeldBack(t, results[1])
	if isQuestionGuardMarker(results[2].Content) {
		t.Error("the question with a message was not shown")
	}
}

// A question with message that fails validation is never asked, so its
// message never reaches the person: the corrected retry without message is
// held back, not shown as a question with no answer.
func TestQuestionGuard_InvalidQuestionWithMessageDoesNotCount(t *testing.T) {
	t.Run("same batch", func(t *testing.T) { checkInvalidQuestionRetry(t, true) })
	t.Run("later batch", func(t *testing.T) { checkInvalidQuestionRetry(t, false) })
}
func checkInvalidQuestionRetry(t *testing.T, sameBatch bool) {
	withFreshTaskRegistry(t)
	var asked []string
	svc := loopQuestionService{ask: func(ctx context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		asked = append(asked, question.MessageFromContext(ctx))
		return [][]string{{"Yes"}}, nil
	}}
	lookup := &repeatResultTool{name: "read_onboarding_status", result: func(int) (tools.ToolResponse, error) {
		return tools.NewTextResponse(`{"step":"configure paywall"}`), nil
	}}
	invalid, _ := json.Marshal(map[string]any{"message": stepAnswer, "questions": []any{}})
	valid := askWith(2, "")
	turns := []*provider.ProviderResponse{
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", message.ToolCall{ID: "question-1", Name: tools.QuestionToolName, Input: string(invalid), Finished: true}),
		guardTurn("", valid),
	}
	if sameBatch {
		turns[1] = guardTurn("", message.ToolCall{ID: "question-1", Name: tools.QuestionToolName, Input: string(invalid), Finished: true}, valid)
		turns = turns[:2]
	}
	p := &scriptedProvider{respond: func(n int, _ bool) *provider.ProviderResponse {
		if n <= len(turns) {
			return turns[n-1]
		}
		return endTurn()
	}}
	a := newLoopAgentWithTools(t, streamingProvider{p}, []tools.BaseTool{lookup, tools.NewQuestionTool(svc, permission.NewPermissionService())})
	a.answerBeforeQuestion = true
	if res := a.processGeneration(context.Background(), t.Name(), "which step is my onboarding on?", 20, nil, RunOptions{NonInteractive: true}); res.Error != nil {
		t.Fatal(res.Error)
	}
	if len(asked) != 0 {
		t.Fatalf("questions asked = %q; want none", asked)
	}
	results := questionResults(t, a, t.Name())
	if len(results) != 2 {
		t.Fatalf("question results = %d; want 2", len(results))
	}
	if !results[0].IsError || isQuestionGuardMarker(results[0].Content) {
		t.Fatalf("first result = %+v; want the validation error", results[0])
	}
	assertHeldBack(t, results[1])
}

// A loop-detected question with message never runs, so its message never
// reaches the person either.
func TestQuestionGuard_LoopDetectedQuestionWithMessageDoesNotCount(t *testing.T) {
	asked := askWith(1, stepAnswer)
	f := newGuardFixture(t, true,
		guardTurn("", asked),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	tracker := newCallTracker()
	for i := 0; i < tracker.threshold; i++ {
		tracker.Track(tools.QuestionToolName, asked.Input, message.ToolResult{Type: message.ToolResultTypeText, Content: "same"})
	}
	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "which step?"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("read_onboarding_status", 1)}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "read_onboarding_status-1", Name: "read_onboarding_status", Content: "{}"}}},
	}
	toolSet := []tools.BaseTool{f.lookup, f.question}
	assistant, results, err := f.a.streamAndHandleEvents(context.Background(), t.Name(), history, toolSet, tracker)
	if err != nil {
		t.Fatal(err)
	}
	if r := results.ToolResults()[0]; !r.IsError || r.Content != loopDetectedMessage(tools.QuestionToolName, tracker.Streak(tools.QuestionToolName)) {
		t.Fatalf("first result = %+v; want the loop warning", r)
	}
	history = append(history, assistant, *results)
	_, results, err = f.a.streamAndHandleEvents(context.Background(), t.Name(), history, toolSet, tracker)
	if err != nil {
		t.Fatal(err)
	}
	assertHeldBack(t, results.ToolResults()[0])
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0", got)
	}
}

func TestQuestionGuard_ModelRecovers(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn(stepAnswer, call(tools.QuestionToolName, 2)),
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

func TestQuestionGuard_TwoQuestionsBothHeldBack(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1), call(tools.QuestionToolName, 2)),
		guardTurn("", askWith(3, stepAnswer)),
		guardTurn("", call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 4)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 4 {
		t.Fatalf("question results = %d; want 4", len(results))
	}
	assertHeldBack(t, results[0])
	assertHeldBack(t, results[1])
	if isQuestionGuardMarker(results[2].Content) {
		t.Error("the question with a message was not shown")
	}
	// The 9 and 13 Dec gap: a later lookup with no answer after it.
	assertHeldBack(t, results[3])
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1", got)
	}
}

func TestQuestionGuard_TwoQuestionsInOneMessage(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1), call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	held := 0
	for _, r := range questionResults(t, f.a, t.Name()) {
		if r.Content == questionHeldBackMessage {
			held++
		}
	}
	if held != 2 {
		t.Errorf("held-back questions = %d; want 2", held)
	}
}

func TestQuestionGuard_TextBeforeLookupDoesNotCount(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("Let me check your setup.", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Fatalf("questions shown = %d; want 0 (the text came before the lookup)", got)
	}
	assertHeldBack(t, questionResults(t, f.a, t.Name())[0])
}

func TestQuestionGuard_SameMessageTextPrecedesLookup(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn(stepAnswer, call("read_onboarding_status", 1), call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0 (the text precedes the lookup of its own message)", got)
	}
}

func TestQuestionGuard_TextAfterLatestLookupPasses(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn(stepAnswer, call(tools.QuestionToolName, 1)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 1 {
		t.Errorf("questions shown = %d; want 1", got)
	}
}

func TestQuestionGuard_TextAlreadyShown(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn(stepAnswer, call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 2 {
		t.Errorf("questions shown = %d; want 2 (no lookup since the text)", got)
	}
}

func TestQuestionGuard_BlankTextDoesNotCount(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn(" \n\t", askWith(1, " \n ")),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0 (whitespace is no answer)", got)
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
		guardTurn("Let me look again.", call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 2)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Errorf("questions shown = %d; want 0 (the guard holds back until the answer is visible)", got)
	}
}

func TestQuestionGuard_ModelKeepsOmittingMessage(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", call(tools.QuestionToolName, 3)),
		guardTurn("", call(tools.QuestionToolName, 4)),
		endTurn(),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Fatalf("questions shown = %d; want 0", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 4 {
		t.Fatalf("question results = %d; want 4", len(results))
	}
	for _, r := range results[:3] {
		assertHeldBack(t, r)
	}
	if results[3].Content != questionDroppedMessage {
		t.Errorf("fourth result = %q; want the drop result", results[3].Content)
	}
	assertNoErrorResults(t, f.a, t.Name())
	if got := f.p.callCount(); got != 6 {
		t.Errorf("model calls = %d; want 6 (the drop lets the model end its turn)", got)
	}
}

func TestQuestionGuard_DropInSameMessage(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1), call(tools.QuestionToolName, 2), call(tools.QuestionToolName, 3), call(tools.QuestionToolName, 4)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 4 || results[3].Content != questionDroppedMessage {
		t.Fatalf("question results = %+v; want three hold-backs then a drop", results)
	}
}

func TestQuestionGuard_MessageAfterDropPasses(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", call(tools.QuestionToolName, 3)),
		guardTurn("", call(tools.QuestionToolName, 4)),
		guardTurn("", askWith(5, stepAnswer)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 5 || results[3].Content != questionDroppedMessage {
		t.Fatalf("question results = %+v; want three hold-backs, a drop, then the shown question", results)
	}
	if got := f.question.shownMessages(); len(got) != 1 || got[0] != stepAnswer {
		t.Errorf("shown question messages = %q; want the answer once (the drop result says a message still passes)", got)
	}
}

// A model that ignores the drop result: its next question without message
// ends the turn, and no further model call is made.
func TestQuestionGuard_SecondDropEndsTurn(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", call(tools.QuestionToolName, 3)),
		guardTurn("", call(tools.QuestionToolName, 4)),
		guardTurn("", call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 5)),
		guardTurn("", call(tools.QuestionToolName, 6)),
	)
	res := f.run(t, t.Name(), "which step is my onboarding on?")
	if got := f.question.calls.Load(); got != 0 {
		t.Fatalf("questions shown = %d; want 0", got)
	}
	results := questionResults(t, f.a, t.Name())
	if len(results) != 5 {
		t.Fatalf("question results = %d; want 5", len(results))
	}
	if results[3].Content != questionDroppedMessage {
		t.Errorf("fourth result = %q; want the drop result", results[3].Content)
	}
	if results[4].Content != questionEndedTurnMessage {
		t.Errorf("fifth result = %q; want the ended-turn result", results[4].Content)
	}
	assertNoErrorResults(t, f.a, t.Name())
	if got := f.p.callCount(); got != 7 {
		t.Errorf("model calls = %d; want 7 (no call after the turn ended)", got)
	}
	if !res.Done || res.Message.FinishReason() != message.FinishReasonEndTurn {
		t.Errorf("run done=%v finish=%q; want a finished end_turn", res.Done, res.Message.FinishReason())
	}
}

func TestQuestionGuard_SecondDropInSameMessageEndsTurn(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1), call(tools.QuestionToolName, 2), call(tools.QuestionToolName, 3),
			call(tools.QuestionToolName, 4), call(tools.QuestionToolName, 5)),
		guardTurn("", call(tools.QuestionToolName, 6)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 5 || results[3].Content != questionDroppedMessage || results[4].Content != questionEndedTurnMessage {
		t.Fatalf("question results = %+v; want three hold-backs, a drop, then the ended turn", results)
	}
	if got := f.p.callCount(); got != 2 {
		t.Errorf("model calls = %d; want 2", got)
	}
}

// Visible text after a drop is an answer the person sees: the counts start
// over, so a later lookup and question is held back, not dropped.
func TestQuestionGuard_AnswerAfterDropRearms(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", call(tools.QuestionToolName, 3)),
		guardTurn("", call(tools.QuestionToolName, 4)),
		guardTurn(stepAnswer, call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 5)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 5 {
		t.Fatalf("question results = %d; want 5", len(results))
	}
	assertHeldBack(t, results[4])
}

// Four lookup→question rounds in one user message, each recovered with a
// message the person answers: none of them uses up the bound, so the fourth
// question without message is held back, not dropped.
func TestQuestionGuard_RecoveredRoundsDoNotUseUpBound(t *testing.T) {
	var turns []*provider.ProviderResponse
	for round := 1; round <= 4; round++ {
		turns = append(turns,
			guardTurn("", call("read_onboarding_status", round)),
			guardTurn("", call(tools.QuestionToolName, 2*round-1)),
			guardTurn("", askWith(2*round, stepAnswer)),
		)
	}
	f := newGuardFixture(t, true, turns...)
	f.run(t, t.Name(), "set up my paywall")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 8 {
		t.Fatalf("question results = %d; want 8", len(results))
	}
	for i := 0; i < len(results); i += 2 {
		assertHeldBack(t, results[i])
		if isQuestionGuardMarker(results[i+1].Content) {
			t.Errorf("round %d: the question with a message was not shown: %q", i/2+1, results[i+1].Content)
		}
	}
	if got := f.question.calls.Load(); got != 4 {
		t.Errorf("questions shown = %d; want 4", got)
	}
}

func TestQuestionWindowState_MessageInSameMessageResetsCount(t *testing.T) {
	history := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "which step?"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{call("read_onboarding_status", 1)}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "read_onboarding_status-1", Name: "read_onboarding_status", Content: "{}"}}},
	}
	current := message.Message{Role: message.Assistant, Parts: []message.ContentPart{
		call(tools.QuestionToolName, 1), askWith(2, stepAnswer), call("read_onboarding_status", 2), call(tools.QuestionToolName, 3),
	}}
	w := questionWindowState(history, current, 3, []message.ToolResult{{ToolCallID: "question-1", Name: tools.QuestionToolName, Content: questionHeldBackMessage}})
	if !w.pending || w.held != 0 || w.dropped != 0 {
		t.Errorf("window = %+v; want pending with no hold-backs since the shown question", w)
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

func TestQuestionGuard_NewUserMessageResetsCount(t *testing.T) {
	f := newGuardFixture(t, true,
		guardTurn("", call("read_onboarding_status", 1)),
		guardTurn("", call(tools.QuestionToolName, 1)),
		guardTurn("", call(tools.QuestionToolName, 2)),
		guardTurn("", call(tools.QuestionToolName, 3)),
		guardTurn("", call(tools.QuestionToolName, 4)),
		endTurn(),
		guardTurn("", call("read_onboarding_status", 2)),
		guardTurn("", call(tools.QuestionToolName, 5)),
	)
	f.run(t, t.Name(), "which step is my onboarding on?")
	f.run(t, t.Name(), "and now?")
	results := questionResults(t, f.a, t.Name())
	if len(results) != 5 {
		t.Fatalf("question results = %d; want 5", len(results))
	}
	assertHeldBack(t, results[4])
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
