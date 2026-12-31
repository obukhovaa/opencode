package service

import (
	"context"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
)

// The answerBeforeQuestion guard answers a held-back question call with a
// non-error tool result and never asks it. The chat must show nothing for
// that call, and the reply text the model writes next must land above the
// question it asks again.
func TestQuestionGuard_HeldBackCallPostsNothingAndTextPrecedesQuestion(t *testing.T) {
	tests := []struct {
		name string
		cfg  *bridge.Config
	}{
		{"tool updates off", &bridge.Config{}},
		{"compact tool updates", &bridge.Config{ToolUpdatesEnabled: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, d, msgs, ed := newIntermediateTestSvc(t, tt.cfg)
			svc.dispatchMu.Lock()
			svc.dispatchers["S1"] = d
			svc.dispatchMu.Unlock()

			held := finishedCall("toolu_01aaaaaa", "question")
			heldMsg := toolUseMessage("M1", "", held)
			heldMsg.Parts = append([]message.ContentPart{message.ReasoningContent{Thinking: "Step 3 of 5.", Signature: "sig"}}, heldMsg.Parts...)
			msgs.add(heldMsg)
			d.handlePartEvent(callPart("S1", "M1", held), d.textGuard.Load())
			d.handlePartEvent(pubsub.Event[message.PartEvent]{
				Type: pubsub.CreatedEvent,
				Payload: message.PartEvent{SessionID: "S1", MessageID: "M1", Part: message.ToolResult{
					ToolCallID: held.ID,
					Name:       "question",
					Content:    "Not shown to the user. Write your answer as reply text now.",
				}},
			}, d.textGuard.Load())
			if sends := ed.Sends(); len(sends) != 0 {
				t.Fatalf("held-back call posted %q; want nothing", sendTexts(sends))
			}

			asked := finishedCall("toolu_02bbbbbb", "question")
			msgs.add(toolUseMessage("M2", "Your setup is on step 3: configure the paywall.", asked))
			router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
			router.handleNewRequest(context.Background(), question.Request{
				ID:        "q1",
				SessionID: "S1",
				Questions: []question.Prompt{{Question: "Take you there?"}},
			})
			d.handlePartEvent(callPart("S1", "M2", asked), d.textGuard.Load())

			sends := ed.Sends()
			if len(sends) != 2 {
				t.Fatalf("sends = %q; want the reply text then the question", sendTexts(sends))
			}
			if chatText(sends[0]) != "⌛ question\nYour setup is on step 3: configure the paywall." {
				t.Errorf("first send = %q; want the reply text", chatText(sends[0]))
			}
			if !strings.Contains(sends[1].Text, "Take you there?") {
				t.Errorf("second send = %q; want the question", sends[1].Text)
			}
			for _, s := range sends {
				if strings.Contains(s.Text, "✗") {
					t.Errorf("send %q carries a ✗ line", s.Text)
				}
			}
		})
	}
}
