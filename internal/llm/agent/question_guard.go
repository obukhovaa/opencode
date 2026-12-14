package agent

import (
	"encoding/json"
	"strings"

	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
)

// maxQuestionHoldBacks bounds the hold-backs since the person last saw an
// answer; the next would-be hold-back drops the call.
const maxQuestionHoldBacks = 3

// The results of a question call the guard does not run. They are also its
// markers: the hold-backs and drops in a window are counted from them. Not
// error results, because the chat bridge posts every error result to the
// user as a ✗ line.
const (
	questionHeldBackMessage = "Not shown to the user. They cannot see your thinking, and text you wrote before " +
		"this call may not have reached them either. Call `question` again and put your answer or finding, " +
		"word for word, in its `message` argument; it is shown to them directly above the question."
	questionDroppedMessage = "Not shown to the user. A question is shown to them only with your answer or finding, " +
		"word for word, in its `message` argument. Call `question` again with `message`, or give your answer as " +
		"your final reply and end your turn. Another `question` without `message` ends your turn."
	questionEndedTurnMessage = "Not shown to the user. Your turn was ended: `question` was called again without " +
		"`message` after a call without it was dropped."
)

type questionGuardVerdict int

const (
	questionPass questionGuardVerdict = iota
	questionHoldBack
	questionDrop
	// questionEndTurn drops the call and ends the run's turn after its
	// tool results (processGeneration).
	questionEndTurn
)

// questionGuardVerdict decides the answerBeforeQuestion guard's verdict for
// current's call at index callIdx. inMessage holds the verdicts of the
// calls of current the guard did not run, whose results are not in history
// yet. It also returns the hold-backs counted in the window, for the log.
func (a *agent) questionGuardVerdict(sessionID string, history []message.Message, current message.Message, callIdx int, inMessage map[string]questionGuardVerdict) (questionGuardVerdict, int) {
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
	w := questionWindowState(history, current, callIdx, inMessage)
	switch {
	case !w.pending:
		return questionPass, w.held
	case w.dropped > 0:
		return questionEndTurn, w.held
	case w.held >= maxQuestionHoldBacks:
		return questionDrop, w.held
	default:
		return questionHoldBack, w.held
	}
}

// questionWindow is what the guard reads off the window since the person's
// latest message. pending reports whether a call of a tool other than
// question has no visible answer after it. held and dropped count the calls
// the guard did not run since the person last saw an answer; dropped is the
// subset it dropped.
type questionWindow struct {
	pending       bool
	held, dropped int
}

// questionWindowState walks the window since the person's latest message:
// the messages after the last non-synthetic user message in history, then
// current's text and its calls before callIdx. A visible answer is a
// non-blank text part of a later assistant message, or a later question
// call with a message that the guard did not hold back or drop and that
// reached the person; it clears pending and the counts, so a round the model
// recovered from does not use up the bound. A question with an error result
// other than a dismissal (failed validation, loop detected) was never asked,
// so its message was not shown. Text parts come before the calls of their
// message, so text never counts as after a call of its own message.
func questionWindowState(history []message.Message, current message.Message, callIdx int, inMessage map[string]questionGuardVerdict) questionWindow {
	start := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == message.User && !history[i].Synthetic {
			start = i + 1
			break
		}
	}
	window := history[start:]

	suppressed := map[string]questionGuardVerdict{}
	notShown := map[string]bool{}
	for _, m := range window {
		if m.Role != message.Tool {
			continue
		}
		for _, tr := range m.ToolResults() {
			if tr.Name != tools.QuestionToolName {
				continue
			}
			if v := questionGuardMarkerVerdict(tr.Content); v != questionPass {
				suppressed[tr.ToolCallID] = v
			} else if tr.IsError && tr.Content != tools.QuestionDismissedMessage {
				notShown[tr.ToolCallID] = true
			}
		}
	}
	for id, v := range inMessage {
		suppressed[id] = v
	}

	var w questionWindow
	walk := func(m message.Message, calls []message.ToolCall) {
		if hasVisibleText(m) {
			w = questionWindow{}
		}
		for _, tc := range calls {
			if tc.Name != tools.QuestionToolName {
				w.pending = true
				continue
			}
			if v, ok := suppressed[tc.ID]; ok {
				w.held++
				if v != questionHoldBack {
					w.dropped++
				}
				continue
			}
			if questionCallMessage(tc.Input) != "" && !notShown[tc.ID] {
				w = questionWindow{}
			}
		}
	}
	for _, m := range window {
		if m.Role == message.Assistant {
			walk(m, m.ToolCalls())
		}
	}
	walk(current, current.ToolCalls()[:callIdx])
	return w
}

// questionNeedsReplyFirst reports whether, with no hold-backs counted, the
// guard would hold back a question call placed after every call of current.
func questionNeedsReplyFirst(history []message.Message, current message.Message) bool {
	return questionWindowState(history, current, len(current.ToolCalls()), nil).pending
}

// questionGuardResult is the result content of a call the guard did not run.
func questionGuardResult(v questionGuardVerdict) string {
	switch v {
	case questionDrop:
		return questionDroppedMessage
	case questionEndTurn:
		return questionEndedTurnMessage
	default:
		return questionHeldBackMessage
	}
}

// questionGuardMarkerVerdict maps a question result back to the verdict
// that produced it; questionPass for a result of a question that ran.
func questionGuardMarkerVerdict(content string) questionGuardVerdict {
	switch content {
	case questionHeldBackMessage:
		return questionHoldBack
	case questionDroppedMessage:
		return questionDrop
	case questionEndedTurnMessage:
		return questionEndTurn
	default:
		return questionPass
	}
}

func isQuestionGuardMarker(content string) bool {
	return questionGuardMarkerVerdict(content) != questionPass
}

// questionGuardEndedTurn reports whether results hold a question call the
// guard dropped with questionEndTurn.
func questionGuardEndedTurn(results *message.Message) bool {
	if results == nil {
		return false
	}
	for _, tr := range results.ToolResults() {
		if tr.Name == tools.QuestionToolName && tr.Content == questionEndedTurnMessage {
			return true
		}
	}
	return false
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
