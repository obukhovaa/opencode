package service

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/question"
)

func clickInbound(text string) bridge.Inbound {
	return bridge.Inbound{Peer: extPeer, Text: text, Source: bridge.InboundSourceButton}
}

// newTypedTestService binds an external and a slack peer to S1. buttons makes
// both adapters render choices as controls; otherwise both get the numbered list.
func newTypedTestService(t *testing.T, buttons bool) (*Service, *QuestionRouter) {
	t.Helper()
	svc, r, _, _ := newInboxTestService(t, true)
	if buttons {
		svc.cfg.QuestionMode = "interactive"
		svc.adapters[adapterKey("external", "c3")] = newInteractiveStubAdapter("external", "c3")
		svc.adapters[adapterKey("slack", "default")] = newInteractiveStubAdapter("slack", "default")
	}
	return svc, r
}

// askPrompt asks one prompt in S1 and returns the channel its answer lands on.
func askPrompt(t *testing.T, svc *Service, p question.Prompt) (question.Request, <-chan [][]string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sub := svc.app.Questions.Subscribe(ctx)
	ansCh := make(chan [][]string, 1)
	go func() {
		if ans, err := svc.app.Questions.Ask(ctx, "S1", []question.Prompt{p}); err == nil {
			ansCh <- ans
		}
	}()
	select {
	case ev := <-sub:
		return ev.Payload, ansCh
	case <-time.After(2 * time.Second):
		t.Fatal("no question was asked")
	}
	return question.Request{}, nil
}

func options(labels ...string) []question.Option {
	out := make([]question.Option, len(labels))
	for i, l := range labels {
		out[i].Label = l
	}
	return out
}

func TestQuestionAnswerByChannelAndSource(t *testing.T) {
	off := false
	yesNo := question.Prompt{Question: "Go?", Options: options("Approve", "Reject")}
	months := question.Prompt{Question: "Months?", Options: options("3", "6", "12")}
	multi := question.Prompt{Question: "Which?", Options: options("Red", "Blue"), Multiple: true}
	closed := question.Prompt{Question: "Go?", Options: options("Approve", "Reject"), Custom: &off}
	slack := func(text string) bridge.Inbound {
		return bridge.Inbound{Peer: slackPeer, Text: text, Source: bridge.InboundSourceMessage}
	}
	unstamped := bridge.Inbound{Peer: extPeer, Text: "2"}
	withFile := typedInbound("2")
	withFile.Attachments = []bridge.Attachment{{FileName: "a.txt", MimeType: "text/plain", Content: []byte("x")}}

	for _, tc := range []struct {
		name    string
		buttons bool
		prompt  question.Prompt
		in      bridge.Inbound
		want    []string
	}{
		{"typed number, buttons shown", true, yesNo, typedInbound("2"), []string{"2"}},
		{"typed number, list shown", false, yesNo, typedInbound("2"), []string{"Reject"}},
		{"typed number outside the list", false, yesNo, typedInbound("7"), []string{"7"}},
		{"typed number that is a label, buttons shown", true, months, typedInbound("3"), []string{"3"}},
		{"typed number that is a label, list shown", false, months, typedInbound("3"), []string{"3"}},
		{"clicked label that is a number", true, months, clickInbound("3"), []string{"3"}},
		{"clicked label", true, yesNo, clickInbound("Reject"), []string{"Reject"}},
		{"typed text keeps case and spaces", true, yesNo, typedInbound(" approve \n"), []string{" approve \n"}},
		{"typed text with commas stays whole", true, multi, typedInbound("Red, but not blue"), []string{"Red, but not blue"}},
		{"typed text with commas stays whole, list shown", false, multi, typedInbound("1, but not blue"), []string{"1, but not blue"}},
		{"typed numbers on a multiple list", false, multi, typedInbound("1, 2"), []string{"Red", "Blue"}},
		{"clicked labels on a multiple prompt", true, multi, clickInbound("Red, Blue"), []string{"Red", "Blue"}},
		{"typed text where custom answers are off", true, closed, typedInbound("not yet"), []string{"not yet"}},
		{"typed number with a file, buttons shown", true, yesNo, withFile, []string{"2"}},
		{"unstamped external input as before", true, yesNo, unstamped, []string{"Reject"}},
		{"other channel, buttons shown", true, yesNo, slack("2"), []string{"Reject"}},
		{"other channel, label case", true, yesNo, slack(" approve "), []string{"Approve"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, r := newTypedTestService(t, tc.buttons)
			req, ansCh := askPrompt(t, svc, tc.prompt)
			r.handleNewRequest(context.Background(), req)

			svc.dispatchInbound(context.Background(), tc.in)

			select {
			case ans := <-ansCh:
				if !reflect.DeepEqual(ans, [][]string{tc.want}) {
					t.Fatalf("answer = %q, want %q", ans, tc.want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the question was never answered")
			}
		})
	}
}

// One peer got buttons and another the numbered list: a number names a choice
// only for the peer that saw the list.
func TestTypedNumberFollowsWhatItsOwnPeerWasShown(t *testing.T) {
	svc, r := newTypedTestService(t, true)
	svc.adapters[adapterKey("slack", "default")] = newStubAdapter("slack", "default")
	req, ansCh := askPrompt(t, svc, question.Prompt{Question: "Go?", Options: options("Approve", "Reject")})
	r.handleNewRequest(context.Background(), req)

	svc.dispatchInbound(context.Background(), typedInbound("2"))
	wantAnswer(t, ansCh, "2")
}

func TestTypedTextBufferedBeforeTheQuestionIsKeptAsTyped(t *testing.T) {
	svc, r := newTypedTestService(t, false)
	svc.dispatchInbound(context.Background(), typedInbound("2"))
	req, ansCh := askPrompt(t, svc, question.Prompt{Question: "Go?", Options: options("Approve", "Reject")})
	r.handleNewRequest(context.Background(), req)
	wantAnswer(t, ansCh, "2")
}

func TestOnlyARepeatedClickIsSuppressed(t *testing.T) {
	slack := func(source string) bridge.Inbound {
		return bridge.Inbound{Peer: slackPeer, Text: "Approve", Source: source}
	}
	for _, tc := range []struct {
		name          string
		answer, again bridge.Inbound
		suppressed    bool
	}{
		{"click repeated", clickInbound("Approve"), clickInbound("Approve"), true},
		{"click, then the same words typed", clickInbound("Approve"), typedInbound("Approve"), false},
		{"typed twice", typedInbound("Approve"), typedInbound("Approve"), false},
		{"typed, then a click", typedInbound("Approve"), clickInbound("Approve"), false},
		{"other channel typed twice, as before", slack(bridge.InboundSourceMessage), slack(bridge.InboundSourceMessage), true},
		{"other channel click repeated", slack(bridge.InboundSourceButton), slack(bridge.InboundSourceButton), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, r := newTypedTestService(t, true)
			req, ansCh := askPrompt(t, svc, question.Prompt{Question: "Go?", Options: options("Approve", "Reject")})
			r.handleNewRequest(context.Background(), req)
			svc.dispatchInbound(context.Background(), tc.answer)
			wantAnswer(t, ansCh, "Approve")

			svc.dispatchInbound(context.Background(), tc.again)

			want := 1
			if tc.suppressed {
				want = 0
			}
			if got := r.bufferedLen("S1"); got != want {
				t.Fatalf("messages passed on to the agent = %d, want %d", got, want)
			}
		})
	}
}

// A flow run's question is answered from the conversation only by text that
// names a choice. A number typed where buttons were shown names none, so it
// stays ordinary input for the conversation.
func TestTypedNumberPicksAFlowQuestionOnlyFromTheNumberedList(t *testing.T) {
	for _, tc := range []struct {
		name     string
		peer     bridge.PeerRef
		numbered bool
		text     string
		want     string
	}{
		{"external, buttons shown", extPeer, false, "2", ""},
		{"external, list shown", extPeer, true, "2", "No"},
		{"external, label typed", extPeer, false, "No", "No"},
		{"other channel, buttons shown", slackPeer, false, "2", "No"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, conn := newOrchestratorForTest(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runs := flowrun.New(conn, bridgeFlowQueries{db.New(conn)}, "proj", "sqlite")
			run, _, err := runs.Create(ctx, flowrun.Run{ConversationID: "S1", InvocationID: "typed", Kind: "generated", Snapshot: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			svc.sessionFlows = &testSessionFlows{run: run}
			svc.app = &app.App{Questions: question.NewService(), FlowRuns: runs}
			prompts := []question.Prompt{{Question: "Continue?", Options: options("Yes", "No")}}
			sub := svc.app.Questions.Subscribe(ctx)
			answer := make(chan [][]string, 1)
			go func() {
				a, _ := svc.app.Questions.Ask(question.WithFlowRunID(ctx, run.ID), "S1", prompts)
				answer <- a
			}()
			req := (<-sub).Payload
			pend := &pendingQuestion{requestID: req.ID, prompts: prompts}
			r := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{"S1": pend}, flowVisible: map[string]string{"S1": req.ID}}
			svc.questionRouter = r
			if tc.numbered {
				r.markNumbered(pend, tc.peer)
			}

			handled := svc.tryFlowQuestionReply(ctx, "S1", bridge.Inbound{Peer: tc.peer, Text: tc.text, Source: bridge.InboundSourceMessage})

			if handled != (tc.want != "") {
				t.Fatalf("handled = %v, want %v", handled, tc.want != "")
			}
			if handled {
				wantAnswer(t, answer, tc.want)
			}
		})
	}
}
