package agent

import (
	"strings"

	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
)

// questionHeldBackMessage is the result of a question call the guard holds
// back. It is also the guard's marker: finding it in the window means the
// guard already fired there. Not an error result, because the chat bridge
// posts every error result to the user as a ✗ line.
const questionHeldBackMessage = "Not shown to the user. Since their last message you have written no reply " +
	"they can see, and your thinking is hidden from them. Write your answer as reply text now, then call " +
	"`question` again if you still need their decision."

// holdBackQuestion reports whether the answerBeforeQuestion guard holds
// back a question call of current: the agent opted in, a person answers the
// session's questions, and questionNeedsReplyFirst holds.
func (a *agent) holdBackQuestion(sessionID string, history []message.Message, current message.Message) bool {
	if !a.answerBeforeQuestion {
		return false
	}
	if tools.QuestionsAutoAnswered(a.permissions, sessionID) {
		return false
	}
	return questionNeedsReplyFirst(history, current)
}

// questionNeedsReplyFirst inspects the window since the person's latest
// message: the assistant and tool messages after the last non-synthetic user
// message in history, plus current. It is true when no assistant message in
// the window has non-blank text, at least one tool other than question was
// called, and the guard has not already held back a question there.
func questionNeedsReplyFirst(history []message.Message, current message.Message) bool {
	start := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == message.User && !history[i].Synthetic {
			start = i + 1
			break
		}
	}
	window := make([]message.Message, 0, len(history)-start+1)
	window = append(window, history[start:]...)
	window = append(window, current)

	lookedUp := false
	for _, m := range window {
		switch m.Role {
		case message.Assistant:
			if hasVisibleText(m) {
				return false
			}
			for _, tc := range m.ToolCalls() {
				if tc.Name != tools.QuestionToolName {
					lookedUp = true
				}
			}
		case message.Tool:
			for _, tr := range m.ToolResults() {
				if tr.Name == tools.QuestionToolName && tr.Content == questionHeldBackMessage {
					return false
				}
			}
		}
	}
	return lookedUp
}

func hasVisibleText(m message.Message) bool {
	for _, p := range m.Parts {
		if tc, ok := p.(message.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			return true
		}
	}
	return false
}
