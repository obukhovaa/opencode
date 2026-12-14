package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/opencode-ai/opencode/internal/message"
)

func TestRenderAssistantMessage_EmptyContentNoTextBlock(t *testing.T) {
	tests := []struct {
		name             string
		parts            []message.ContentPart
		wantTextMessage  bool
		wantToolMessages int
	}{
		{
			name: "tool call only, no text",
			parts: []message.ContentPart{
				message.ToolCall{ID: "1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
			wantTextMessage:  false,
			wantToolMessages: 1,
		},
		{
			name: "empty string text + tool call",
			parts: []message.ContentPart{
				message.TextContent{Text: ""},
				message.ToolCall{ID: "1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
			wantTextMessage:  false,
			wantToolMessages: 1,
		},
		{
			name: "whitespace-only text + tool call",
			parts: []message.ContentPart{
				message.TextContent{Text: "\n"},
				message.ToolCall{ID: "1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
			wantTextMessage:  false,
			wantToolMessages: 1,
		},
		{
			name: "spaces-only text + tool call",
			parts: []message.ContentPart{
				message.TextContent{Text: "   "},
				message.ToolCall{ID: "1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
			wantTextMessage:  false,
			wantToolMessages: 1,
		},
		{
			name: "real text + tool call",
			parts: []message.ContentPart{
				message.TextContent{Text: "Let me check that for you."},
				message.ToolCall{ID: "1", Name: "bash", Input: `{"command":"ls"}`, Finished: true},
			},
			wantTextMessage:  true,
			wantToolMessages: 1,
		},
		{
			name: "finished without output",
			parts: []message.ContentPart{
				message.Finish{Reason: message.FinishReasonEndTurn},
			},
			wantTextMessage: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := message.Message{
				ID:    "test-msg",
				Role:  message.Assistant,
				Parts: tt.parts,
			}

			results := renderAssistantMessage(msg, 0, nil, nil, "", false, 80, 0, false)

			var textMessages, toolMessages int
			for _, r := range results {
				switch r.messageType {
				case assistantMessageType:
					textMessages++
				case toolMessageType:
					toolMessages++
				}
			}

			if tt.wantTextMessage && textMessages == 0 {
				t.Errorf("expected an assistant text message, got none")
			}
			if !tt.wantTextMessage && textMessages > 0 {
				t.Errorf("expected no assistant text message, got %d", textMessages)
			}
			if toolMessages != tt.wantToolMessages {
				t.Errorf("expected %d tool messages, got %d", tt.wantToolMessages, toolMessages)
			}
		})
	}
}

func TestCollapseSkillBlocks(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "no block is byte-identical",
			text: "just a message\nwith two lines\n",
			want: "just a message\nwith two lines\n",
		},
		{
			name: "single block collapses",
			text: "<skill_content name=\"reviewer\">\nline one\nline two\n</skill_content>",
			want: "⚡ skill:reviewer · 2 lines",
		},
		{
			name: "one-line body is singular",
			text: "<skill_content name=\"reviewer\">\nonly line\n</skill_content>",
			want: "⚡ skill:reviewer · 1 line",
		},
		{
			name: "empty body counts zero",
			text: "<skill_content name=\"reviewer\">\n\n</skill_content>",
			want: "⚡ skill:reviewer · 0 lines",
		},
		{
			name: "two blocks keep the prose between them",
			text: "<skill_content name=\"a\">\nx\n</skill_content>\nmind the tests\n<skill_content name=\"b\">\ny\nz\n</skill_content>",
			want: "⚡ skill:a · 1 line\nmind the tests\n⚡ skill:b · 2 lines",
		},
		{
			name: "prose before and after is preserved",
			text: "before\n<skill_content name=\"a\">\nx\n</skill_content>\nafter",
			want: "before\n⚡ skill:a · 1 line\nafter",
		},
		{
			// Better to show the raw text than to swallow the rest of the message.
			name: "unterminated opening tag is left verbatim",
			text: "<skill_content name=\"a\">\nx\ny",
			want: "<skill_content name=\"a\">\nx\ny",
		},
		{
			name: "a body that mentions the tag does not terminate early",
			text: "<skill_content name=\"a\">\nwrap in <skill_content name=\"x\"> tags\ndone\n</skill_content>",
			want: "⚡ skill:a · 2 lines",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := collapseSkillBlocks(tt.text); got != tt.want {
				t.Errorf("collapseSkillBlocks() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// TestRenderUserMessageLeavesStoredContentIntact: collapsing is a display
// transform, so the message the session stores (and the model receives) must be
// untouched by rendering it.
func TestRenderUserMessageLeavesStoredContentIntact(t *testing.T) {
	content := "<skill_content name=\"reviewer\">\nReview the diff.\n</skill_content>\nmind the tests"
	msg := message.Message{
		ID:   "m1",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: content},
		},
	}

	rendered := renderUserMessage(msg, false, 80, 0, false)
	if !strings.Contains(rendered.content, "skill:reviewer") {
		t.Errorf("rendered message does not show the collapsed summary:\n%s", rendered.content)
	}
	if strings.Contains(rendered.content, "Review the diff.") {
		t.Errorf("rendered message still shows the skill body:\n%s", rendered.content)
	}
	if msg.Content().String() != content {
		t.Errorf("stored content changed to %q", msg.Content().String())
	}
}

func TestTaskDisplayWhenProviderReusesCallID(t *testing.T) {
	old := message.ToolCall{ID: "task_54", Name: "task", Finished: true}
	fresh := old
	fresh.TaskSessionID = "reserved-child"
	if taskChildID(old) != old.ID || taskChildID(fresh) != fresh.TaskSessionID {
		t.Fatal("child session identity lost")
	}
	history := []message.Message{
		{Role: message.Assistant, Parts: []message.ContentPart{old}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: old.ID, Content: "first"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{fresh}},
	}
	if c := countToolsWithoutResponse(history); c.subagents != 1 {
		t.Fatalf("new task hidden by old result: %+v", c)
	}
	if got := findToolResponse(old.ID, history[1:]); got == nil || got.Content != "first" {
		t.Fatal("missing first response")
	}
	if got := findToolResponse(fresh.ID, history[3:]); got != nil {
		t.Fatal("pending task matched another turn")
	}
}

func TestRenderAssistantMessage_QuestionMessageAboveCall(t *testing.T) {
	msg := message.Message{ID: "test-msg", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "q1", Name: "question", Finished: true,
			Input: `{"message":"Your setup is on step 3.","questions":[{"question":"Take you there?","options":[]}]}`},
	}}
	results := renderAssistantMessage(msg, 0, []message.Message{msg}, nil, "", false, 80, 0, false)
	if len(results) != 2 {
		t.Fatalf("rendered %d entries; want the message, then the call", len(results))
	}
	if results[0].messageType != assistantMessageType || !strings.Contains(ansi.Strip(results[0].content), "Your setup is on step 3.") {
		t.Errorf("first entry = %q; want the message as assistant text", ansi.Strip(results[0].content))
	}
	if results[1].messageType != toolMessageType {
		t.Fatalf("second entry type = %v; want the question call", results[1].messageType)
	}
	call := ansi.Strip(results[1].content)
	if strings.Contains(call, "step 3") || !strings.Contains(call, "Take you there?") {
		t.Errorf("question call render = %q; want its question and not the message", call)
	}
	if results[1].position <= results[0].position {
		t.Errorf("call position %d not below message position %d", results[1].position, results[0].position)
	}
}

func TestRenderAssistantMessage_QuestionWithoutMessage(t *testing.T) {
	msg := message.Message{ID: "test-msg", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "q1", Name: "question", Finished: true, Input: `{"questions":[{"question":"Take you there?","options":[]}]}`},
	}}
	if results := renderAssistantMessage(msg, 0, []message.Message{msg}, nil, "", false, 80, 0, false); len(results) != 1 {
		t.Fatalf("rendered %d entries; want the call only", len(results))
	}
}
