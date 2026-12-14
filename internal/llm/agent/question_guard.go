package agent

import (
	"encoding/json"
	"strings"

	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
)

// maxQuestionHoldBacks bounds the hold-backs in one window since the
// person's latest message; the next would-be hold-back drops the call.
const maxQuestionHoldBacks = 3

// questionHeldBackMessage and questionDroppedMessage are the results of a
// question call the guard does not run. They are also its markers: the
// hold-backs in a window are counted from them. Not error results, because
// the chat bridge posts every error result to the user as a ✗ line.
const (
	questionHeldBackMessage = "Not shown to the user. They cannot see your thinking, and text you wrote before " +
		"this call may not have reached them either. Call `question` again and put your answer or finding, " +
		"word for word, in its `message` argument; it is shown to them directly above the question."
	questionDroppedMessage = "Not shown to the user, and no question will be shown to them before their next " +
		"message. Give your answer as your final reply now and end your turn."
)

type questionGuardVerdict int

const (
	questionPass questionGuardVerdict = iota
	questionHoldBack
	questionDrop
)

// questionGuardVerdict decides the answerBeforeQuestion guard's verdict for
// current's call at index callIdx. heldInMessage counts the calls of current
// the guard already held back or dropped, whose results are not in history
// yet. It also returns the hold-backs counted in the window, for the log.
func (a *agent) questionGuardVerdict(sessionID string, history []message.Message, current message.Message, callIdx, heldInMessage int) (questionGuardVerdict, int) {
	if !a.answerBeforeQuestion || tools.QuestionsAutoAnswered(a.permissions, sessionID) {
		return questionPass, 0
	}
	calls := current.ToolCalls()
	if callIdx < 0 || callIdx >= len(calls) {
		return questionPass, 0
	}
	if questionCallMessage(calls[callIdx].Input) != "" {
		return questionPass, 0
	}
	pending, held := questionWindowState(history, current, callIdx)
	if !pending {
		return questionPass, held + heldInMessage
	}
	held += heldInMessage
	if held < maxQuestionHoldBacks {
		return questionHoldBack, held
	}
	return questionDrop, held
}

// questionWindowState walks the window since the person's latest message:
// the messages after the last non-synthetic user message in history, then
// current's text and its calls before callIdx. pending reports whether a
// call of a tool other than question has no visible text after it. Visible
// text is a non-blank text part of a later assistant message, or a later
// question call with a message that the guard did not hold back or drop.
// Text parts come before the calls of their message, so text never counts
// as after a call of its own message. held counts the guard's markers.
func questionWindowState(history []message.Message, current message.Message, callIdx int) (pending bool, held int) {
	start := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == message.User && !history[i].Synthetic {
			start = i + 1
			break
		}
	}
	window := history[start:]

	suppressed := map[string]bool{}
	for _, m := range window {
		if m.Role != message.Tool {
			continue
		}
		for _, tr := range m.ToolResults() {
			if tr.Name == tools.QuestionToolName && isQuestionGuardMarker(tr.Content) {
				suppressed[tr.ToolCallID] = true
				held++
			}
		}
	}

	walk := func(m message.Message, calls []message.ToolCall) {
		if hasVisibleText(m) {
			pending = false
		}
		for _, tc := range calls {
			switch {
			case tc.Name != tools.QuestionToolName:
				pending = true
			case !suppressed[tc.ID] && questionCallMessage(tc.Input) != "":
				pending = false
			}
		}
	}
	for _, m := range window {
		if m.Role == message.Assistant {
			walk(m, m.ToolCalls())
		}
	}
	walk(current, current.ToolCalls()[:callIdx])
	return pending, held
}

// questionNeedsReplyFirst reports whether, with no hold-backs counted, the
// guard would hold back a question call placed after every call of current.
func questionNeedsReplyFirst(history []message.Message, current message.Message) bool {
	pending, _ := questionWindowState(history, current, len(current.ToolCalls()))
	return pending
}

func isQuestionGuardMarker(content string) bool {
	return content == questionHeldBackMessage || content == questionDroppedMessage
}

// questionCallMessage returns the trimmed message argument of a question
// call's input, empty when there is none or the input does not parse.
func questionCallMessage(input string) string {
	var params struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(input), &params) != nil {
		return ""
	}
	return strings.TrimSpace(params.Message)
}

func hasVisibleText(m message.Message) bool {
	for _, p := range m.Parts {
		if tc, ok := p.(message.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			return true
		}
	}
	return false
}
