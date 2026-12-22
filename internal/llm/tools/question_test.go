package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
)

type mockQuestionService struct {
	askFn func(ctx context.Context, sessionID string, questions []question.Prompt) ([][]string, error)
}

func (m *mockQuestionService) Ask(ctx context.Context, sessionID string, questions []question.Prompt) ([][]string, error) {
	return m.askFn(ctx, sessionID, questions)
}

func (m *mockQuestionService) Reply(_ string, _ [][]string, _ ...*question.FollowUp) error {
	return nil
}
func (m *mockQuestionService) Reject(_ string) error                     { return nil }
func (m *mockQuestionService) Unanswered(_, _ string, _ ...func()) error { return nil }
func (m *mockQuestionService) List() []question.Request                  { return nil }
func (m *mockQuestionService) Subscribe(_ context.Context) <-chan pubsub.Event[question.Request] {
	return nil
}

func TestQuestionToolInfo(t *testing.T) {
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		t.Fatal("unexpected Ask call")
		return nil, nil
	}}
	tool := NewQuestionTool(svc, nil)

	info := tool.Info()
	if info.Name != QuestionToolName {
		t.Errorf("expected name %q, got %q", QuestionToolName, info.Name)
	}
	if info.Description == "" {
		t.Error("expected non-empty description")
	}
}

func TestQuestionToolRun(t *testing.T) {
	svc := &mockQuestionService{
		askFn: func(_ context.Context, sessionID string, questions []question.Prompt) ([][]string, error) {
			if sessionID != "test-session" {
				t.Errorf("expected session test-session, got %s", sessionID)
			}
			if len(questions) != 1 {
				t.Errorf("expected 1 question, got %d", len(questions))
			}
			return [][]string{{"Option A"}}, nil
		},
	}
	tool := NewQuestionTool(svc, nil)

	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{
				Question: "Pick one",
				Options: []question.Option{
					{Label: "Option A", Description: "First option"},
					{Label: "Option B", Description: "Second option"},
				},
			},
		},
	})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.IsError {
		t.Fatalf("expected success, got error: %s", resp.Content)
	}
	if !strings.Contains(resp.Content, "Option A") {
		t.Errorf("expected response to contain 'Option A', got: %s", resp.Content)
	}
}

func TestQuestionToolRunRejected(t *testing.T) {
	svc := &mockQuestionService{
		askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
			return nil, question.ErrQuestionRejected
		},
	}
	tool := NewQuestionTool(svc, nil)

	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{
				Question: "Pick one",
				Options:  []question.Option{{Label: "A", Description: "A"}},
			},
		},
	})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.IsError {
		t.Fatal("expected error response for rejected question")
	}
	if !strings.Contains(resp.Content, "dismissed") {
		t.Errorf("expected dismissed message, got: %s", resp.Content)
	}
}

func TestQuestionToolRunEmptyQuestions(t *testing.T) {
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		t.Fatal("unexpected Ask call")
		return nil, nil
	}}
	tool := NewQuestionTool(svc, nil)

	input, _ := json.Marshal(questionParams{Questions: []question.Prompt{}})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.IsError {
		t.Fatal("expected error for empty questions")
	}
}

func TestQuestionToolRunNoSession(t *testing.T) {
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		t.Fatal("unexpected Ask call")
		return nil, nil
	}}
	tool := NewQuestionTool(svc, nil)

	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{Question: "Q", Options: []question.Option{{Label: "A", Description: "A"}}},
		},
	})

	resp, err := tool.Run(context.Background(), ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.IsError {
		t.Fatal("expected error for no session")
	}
}

func TestQuestionToolParallelism(t *testing.T) {
	tool := NewQuestionTool(&mockQuestionService{}, nil)
	if tool.AllowParallelism(ToolCall{}, nil) {
		t.Error("question tool should not allow parallelism")
	}
}

func TestQuestionToolBaseline(t *testing.T) {
	tool := NewQuestionTool(&mockQuestionService{}, nil)
	if !tool.IsBaseline() {
		t.Error("question tool should be baseline")
	}
}

func TestQuestionToolRunNoOptionsNoCustom(t *testing.T) {
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		t.Fatal("unexpected Ask call")
		return nil, nil
	}}
	tool := NewQuestionTool(svc, nil)

	customFalse := false
	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{
				Question: "Q",
				Options:  []question.Option{},
				Custom:   &customFalse,
			},
		},
	})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.IsError {
		t.Fatal("expected error for no options and custom disabled")
	}
}

type mockPermissionService struct {
	autoApproved map[string]bool
	unattended   map[string]bool
	interactive  map[string]bool
}

func (m *mockPermissionService) Grant(_ permission.PermissionRequest)           {}
func (m *mockPermissionService) GrantPersistant(_ permission.PermissionRequest) {}
func (m *mockPermissionService) Deny(_ permission.PermissionRequest)            {}
func (m *mockPermissionService) Request(_ context.Context, _ permission.CreatePermissionRequest) bool {
	return false
}
func (m *mockPermissionService) AutoApproveSession(id string) {
	m.autoApproved[id] = true
}
func (m *mockPermissionService) RemoveAutoApproveSession(id string) {
	delete(m.autoApproved, id)
}
func (m *mockPermissionService) IsAutoApproveSession(id string) bool {
	return m.autoApproved[id]
}
func (m *mockPermissionService) LinkSession(_, _ string) {}
func (m *mockPermissionService) MarkInteractiveSession(id string) {
	if m.interactive == nil {
		m.interactive = map[string]bool{}
	}
	m.interactive[id] = true
}
func (m *mockPermissionService) RemoveInteractiveSession(id string) {
	delete(m.interactive, id)
}
func (m *mockPermissionService) IsInteractiveSession(id string) bool { return m.interactive[id] }
func (m *mockPermissionService) MarkUnattendedSession(id string) {
	if m.unattended == nil {
		m.unattended = map[string]bool{}
	}
	m.unattended[id] = true
}
func (m *mockPermissionService) RemoveUnattendedSession(id string) {
	delete(m.unattended, id)
}
func (m *mockPermissionService) IsUnattendedSession(id string) bool { return m.unattended[id] }
func (m *mockPermissionService) Subscribe(_ context.Context) <-chan pubsub.Event[permission.PermissionRequest] {
	return nil
}

// An unattended session (headless `-p` run, flow step) has no surface that
// could answer, so the tool picks the first (recommended) option itself.
func TestQuestionToolAutoApprove(t *testing.T) {
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		t.Fatal("Ask should not be called for an unattended auto-approved session")
		return nil, nil
	}}
	perms := &mockPermissionService{
		autoApproved: map[string]bool{"test-session": true},
		unattended:   map[string]bool{"test-session": true},
	}
	tool := NewQuestionTool(svc, perms)

	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{
				Question: "Pick one",
				Options: []question.Option{
					{Label: "First (Recommended)", Description: "The recommended option"},
					{Label: "Second", Description: "Another option"},
				},
			},
		},
	})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.IsError {
		t.Fatalf("expected success, got error: %s", resp.Content)
	}
	if !strings.Contains(resp.Content, "First (Recommended)") {
		t.Errorf("expected auto-selected first option, got: %s", resp.Content)
	}
}

// autoApproveAskProbe drives the two "auto-approve alone must NOT auto-answer"
// cases: an attended surface (TUI with auto-approve on, chat bridge, API) and
// an interactive flow step. Both must reach Ask so a human picks the answer.
func autoApproveAskProbe(t *testing.T, perms *mockPermissionService) {
	t.Helper()
	asked := false
	svc := &mockQuestionService{
		askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
			asked = true
			return [][]string{{"Second"}}, nil
		},
	}
	tool := NewQuestionTool(svc, perms)

	input, _ := json.Marshal(questionParams{
		Questions: []question.Prompt{
			{
				Question: "Pick one",
				Options: []question.Option{
					{Label: "First (Recommended)", Description: "The recommended option"},
					{Label: "Second", Description: "Another option"},
				},
			},
		},
	})

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.IsError {
		t.Fatalf("expected success, got error: %s", resp.Content)
	}
	if !asked {
		t.Fatal("expected Ask to be called instead of auto-answering")
	}
	if !strings.Contains(resp.Content, "Second") {
		t.Errorf("expected the user's answer, got: %s", resp.Content)
	}
}

// Auto-approve is about tool permissions, not about answering for the user:
// an attended session (TUI with auto-approve, bridge chat, API client) still
// gets the real prompt.
func TestQuestionToolAutoApproveAttendedStillAsks(t *testing.T) {
	autoApproveAskProbe(t, &mockPermissionService{
		autoApproved: map[string]bool{"test-session": true},
	})
}

// An `interactive: true` flow step is unattended-marked (so its subagents keep
// auto-answering) but bound to a human reviewer — the step itself must ask.
func TestQuestionToolUnattendedInteractiveStillAsks(t *testing.T) {
	autoApproveAskProbe(t, &mockPermissionService{
		autoApproved: map[string]bool{"test-session": true},
		unattended:   map[string]bool{"test-session": true},
		interactive:  map[string]bool{"test-session": true},
	})
}

// TestQuestionToolRun_Unanswered checks that a question closed as
// unanswered returns the note as a plain (non-error) result.
func TestQuestionToolRun_Unanswered(t *testing.T) {
	const note = "The user has not answered this question yet; they sent the messages that follow."
	svc := &mockQuestionService{askFn: func(_ context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		return nil, &question.UnansweredError{Note: note}
	}}
	tool := NewQuestionTool(svc, nil)
	input, _ := json.Marshal(questionParams{Questions: []question.Prompt{{
		Question: "Pick one",
		Options:  []question.Option{{Label: "A"}, {Label: "B"}},
	}}})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	resp, err := tool.Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.IsError {
		t.Fatalf("unanswered close reported as an error: %s", resp.Content)
	}
	if resp.Content != note {
		t.Fatalf("content = %q, want the note", resp.Content)
	}
}

func TestQuestionToolDescriptionSaysThinkingIsHidden(t *testing.T) {
	desc := NewQuestionTool(nil, nil).Info().Description
	if !strings.Contains(desc, "The user never sees your thinking, and text you write before this call may not reach them.") {
		t.Errorf("description lacks the hidden-thinking note:\n%s", desc)
	}
}

func TestQuestionsAutoAnswered(t *testing.T) {
	tests := []struct {
		name                          string
		autoApprove, unattended, intr bool
		want                          bool
	}{
		{"unattended auto-approve", true, true, false, true},
		{"attended auto-approve", true, false, false, false},
		{"unattended without auto-approve", false, true, false, false},
		{"interactive flow step", true, true, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			perms := permission.NewPermissionService()
			if tt.autoApprove {
				perms.AutoApproveSession("s")
			}
			if tt.unattended {
				perms.MarkUnattendedSession("s")
			}
			if tt.intr {
				perms.MarkInteractiveSession("s")
			}
			if got := QuestionsAutoAnswered(perms, "s"); got != tt.want {
				t.Errorf("QuestionsAutoAnswered = %v; want %v", got, tt.want)
			}
		})
	}
	if QuestionsAutoAnswered(nil, "s") {
		t.Error("no permission service must mean a person answers")
	}
}

func TestQuestionToolInfoHasOptionalMessage(t *testing.T) {
	info := NewQuestionTool(&mockQuestionService{}, nil).Info()
	prop, ok := info.Parameters["message"].(map[string]any)
	if !ok || prop["type"] != "string" {
		t.Fatalf("message parameter = %#v; want a string property", info.Parameters["message"])
	}
	if len(info.Required) != 1 || info.Required[0] != "questions" {
		t.Errorf("required = %v; want only questions", info.Required)
	}
	if !strings.Contains(info.Description, "`message`") {
		t.Error("description does not name `message`")
	}
}

func TestQuestionToolRunPassesMessage(t *testing.T) {
	var got string
	svc := &mockQuestionService{askFn: func(ctx context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		got = question.MessageFromContext(ctx)
		return [][]string{{"A"}}, nil
	}}
	input, _ := json.Marshal(questionParams{
		Message:   "  Your setup is on step 3.\n",
		Questions: []question.Prompt{{Question: "Go there?", Options: []question.Option{{Label: "A", Description: "A"}}}},
	})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	if _, err := NewQuestionTool(svc, nil).Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: string(input)}); err != nil {
		t.Fatal(err)
	}
	if got != "Your setup is on step 3." {
		t.Errorf("Ask message = %q; want the trimmed message", got)
	}
}

func TestQuestionToolRunWithoutMessage(t *testing.T) {
	got := "unset"
	svc := &mockQuestionService{askFn: func(ctx context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		got = question.MessageFromContext(ctx)
		return [][]string{{"A"}}, nil
	}}
	input := `{"message":"   ","questions":[{"question":"Go there?","options":[{"label":"A","description":"A"}]}]}`
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	if _, err := NewQuestionTool(svc, nil).Run(ctx, ToolCall{ID: "1", Name: QuestionToolName, Input: input}); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("Ask message = %q; want none for a blank message", got)
	}
}
