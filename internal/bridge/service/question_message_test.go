package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/external"
	"github.com/opencode-ai/opencode/internal/bridge/store"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
)

const questionAnswer = "Your setup is on step 3: configure the paywall."

func takeMeThere() []question.Prompt {
	return []question.Prompt{{Question: "Take you there?", Options: []question.Option{{Label: "Yes", Description: "Open it"}}}}
}

func TestQuestionMessage_IntermediateTextThenMessageThenQuestion(t *testing.T) {
	svc, d, msgs, ed := newIntermediateTestSvc(t, &bridge.Config{})
	svc.dispatchMu.Lock()
	svc.dispatchers["S1"] = d
	svc.dispatchMu.Unlock()
	asked := finishedCall("toolu_01aaaaaa", "question")
	msgs.add(toolUseMessage("M1", "Let me sum it up.", asked))

	router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
	req := question.Request{ID: "q1", SessionID: "S1", Questions: takeMeThere(), Message: questionAnswer}
	router.handleNewRequest(context.Background(), req)

	sends := ed.Sends()
	if len(sends) != 3 {
		t.Fatalf("sends = %q; want the intermediate text, the message, the question", sendTexts(sends))
	}
	if chatText(sends[0]) != "⌛ question\nLet me sum it up." {
		t.Errorf("first send = %q; want the intermediate text", chatText(sends[0]))
	}
	if sends[1].Text != questionAnswer {
		t.Errorf("second send = %q; want the message word for word", sends[1].Text)
	}
	if !strings.Contains(sends[2].Text, "Take you there?") || strings.Contains(sends[2].Text, questionAnswer) {
		t.Errorf("third send = %q; want the question alone", sends[2].Text)
	}

	router.handleNewRequest(context.Background(), req)
	if got := countTextPosts(ed.Sends(), questionAnswer); got != 1 {
		t.Errorf("message posted %d times after reprocessing the request; want 1", got)
	}
}

func TestQuestionMessage_CancelledRequestPostsMessageOnly(t *testing.T) {
	svc, _, _, ed := newIntermediateTestSvc(t, &bridge.Config{})
	// The run was cancelled after asking: the service holds no pending request.
	svc.app.Questions = question.NewService()
	router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
	router.handleNewRequest(context.Background(), question.Request{ID: "q1", SessionID: "S1", Questions: takeMeThere(), Message: questionAnswer})

	sends := ed.Sends()
	if len(sends) != 1 || sends[0].Text != questionAnswer {
		t.Fatalf("sends = %q; want the message and no question", sendTexts(sends))
	}
	if len(router.pending) != 0 {
		t.Error("a cancelled request was registered as pending")
	}
}

func TestQuestionMessage_CancelledFlowRoutedRequestPostsMessage(t *testing.T) {
	svc, conn := newOrchestratorForTest(t)
	svc.ctx = context.Background()
	ed := newEditorStubAdapter("slack", "default")
	svc.adapters[adapterKey("slack", "default")] = ed
	if _, err := svc.store.UpsertBinding(context.Background(), store.Binding{ProjectID: "proj", Channel: "slack", IdentityID: "default", PeerID: "D1", SessionID: "S1"}); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	svc.sessionFlows = &testSessionFlows{}
	svc.app = &app.App{Questions: question.NewService(), FlowRuns: flowrun.New(conn, bridgeFlowQueries{db.New(conn)}, "proj", "sqlite")}
	router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
	// A flow step session ("step") whose conversation S1 is bound.
	router.handleNewRequest(context.Background(), question.Request{ID: "q1", SessionID: "step", Questions: takeMeThere(), Message: questionAnswer})

	sends := ed.Sends()
	if len(sends) != 1 || sends[0].Text != questionAnswer {
		t.Fatalf("sends = %q; want the message and no question", sendTexts(sends))
	}
}

// Posting the message to a channel-only binding opens a thread and rewrites
// the binding; the question follows the message into that thread, so a reply
// to it still reaches this session.
func TestQuestionMessage_ChannelBindingQuestionFollowsMessageThread(t *testing.T) {
	svc, _ := newOrchestratorForTest(t)
	svc.ctx = context.Background()
	svc.cfg = &bridge.Config{}
	svc.app = &app.App{Messages: &stubMessageSvc{}}
	ad := newStubAdapter("slack", "default")
	ad.resolveOnSend = "C1|ts-message"
	svc.adapters[adapterKey("slack", "default")] = ad
	if _, err := svc.store.UpsertBinding(context.Background(), store.Binding{ProjectID: "proj", Channel: "slack", IdentityID: "default", PeerID: "C1", SessionID: "S1"}); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
	router.handleNewRequest(context.Background(), question.Request{ID: "q1", SessionID: "S1", Questions: takeMeThere(), Message: questionAnswer})

	sends := ad.Sends()
	if len(sends) != 2 {
		t.Fatalf("sends = %q; want the message and the question", sendTexts(sends))
	}
	if sends[0].Peer.PeerID != "C1" || sends[0].Text != questionAnswer {
		t.Errorf("first send = %q to %q; want the message to the channel", sends[0].Text, sends[0].Peer.PeerID)
	}
	if sends[1].Peer.PeerID != "C1|ts-message" || !strings.Contains(sends[1].Text, "Take you there?") {
		t.Errorf("second send = %q to %q; want the question in the message's thread", sends[1].Text, sends[1].Peer.PeerID)
	}
	bindings, err := svc.store.ListBindingsBySession(context.Background(), "proj", "S1")
	if err != nil {
		t.Fatalf("ListBindingsBySession: %v", err)
	}
	if len(bindings) != 1 || bindings[0].PeerID != "C1|ts-message" {
		t.Errorf("bindings = %+v; want S1 bound to the thread", bindings)
	}
}

func TestQuestionMessage_NoMessageNoExtraPost(t *testing.T) {
	svc, _, _, ed := newIntermediateTestSvc(t, &bridge.Config{})
	router := &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}}
	router.handleNewRequest(context.Background(), question.Request{ID: "q1", SessionID: "S1", Questions: takeMeThere()})
	if sends := ed.Sends(); len(sends) != 1 || !strings.Contains(sends[0].Text, "Take you there?") {
		t.Fatalf("sends = %q; want the question only", sendTexts(sends))
	}
}

// The external relay receives the message as an ordinary message frame,
// then the question frame, from a real Ask.
func TestQuestionMessage_ExternalRelayFrames(t *testing.T) {
	var mu sync.Mutex
	var frames []map[string]any
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var f map[string]any
		_ = json.Unmarshal(body, &f)
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(relay.Close)
	snapshot := func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), frames...)
	}

	svc, _ := newOrchestratorForTest(t)
	svc.cfg = &bridge.Config{QuestionMode: "interactive"}
	svc.app = &app.App{Permissions: permission.NewPermissionService(), Questions: question.NewService()}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ad, err := external.New(external.Identity{ID: "c3", RelayBaseURL: relay.URL, RelayCredential: "s3cret"}, external.Options{})
	if err != nil {
		t.Fatalf("external.New: %v", err)
	}
	if err := svc.RegisterAdapter(context.Background(), ad); err != nil {
		t.Fatalf("RegisterAdapter: %v", err)
	}
	peer := bridge.PeerRef{Channel: "external", Identity: "c3", PeerID: "aid1:flow1:run1"}
	if _, err := svc.Bind(context.Background(), "S1", []bridge.PeerRef{peer}); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	ctx, cancel := context.WithCancel(question.WithMessage(context.Background(), questionAnswer))
	defer cancel()
	go func() { _, _ = svc.app.Questions.Ask(ctx, "S1", takeMeThere()) }()

	waitFor(t, "message and question frames", func() bool { return len(snapshot()) >= 2 })
	got := snapshot()
	if got[0]["kind"] != "message" || got[0]["text"] != questionAnswer {
		t.Errorf("first frame = %v; want a message frame carrying the message", got[0])
	}
	if got[1]["kind"] != "question" {
		t.Errorf("second frame = %v; want the question frame", got[1])
	}
	if _, ok := got[1]["message"]; ok {
		t.Errorf("question frame carries a message field: %v", got[1])
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(snapshot()); n != 2 {
		t.Errorf("frames = %d; want 2", n)
	}
}

// A question result that only reports the question closed, and the guard's
// held-back and dropped results, post nothing to chat.
func TestQuestionMessage_ClosedAndGuardedResultsPostNothing(t *testing.T) {
	results := []message.ToolResult{
		{ToolCallID: "cancel-in-flight", Name: tools.QuestionToolName, Content: "Tool returned error: context canceled", IsError: true},
		{ToolCallID: "toolu_01aaaaaa", Name: tools.QuestionToolName, Content: tools.QuestionDismissedMessage, IsError: true},
		{ToolCallID: "toolu_02bbbbbb", Name: tools.QuestionToolName, Content: agent.ToolExecutionCanceledMessage, IsError: true},
		{ToolCallID: "toolu_03cccccc", Name: tools.QuestionToolName, Content: "Not shown to the user. Call `question` again and put your answer in its `message` argument."},
		{ToolCallID: "toolu_04dddddd", Name: tools.QuestionToolName, Content: "Not shown to the user, and no question will be shown to them before their next message."},
	}
	for _, cfg := range []*bridge.Config{{}, {ToolUpdatesEnabled: true}} {
		svc, d, _, ed := newIntermediateTestSvc(t, cfg)
		svc.dispatchMu.Lock()
		svc.dispatchers["S1"] = d
		svc.dispatchMu.Unlock()
		// A cancelled bash call in the same run still fails visibly; once its
		// line is in, any line the question results caused would be too.
		results = append(results, message.ToolResult{
			ToolCallID: "toolu_05eeeeee", Name: "bash", Content: agent.ToolExecutionCanceledMessage, IsError: true,
		})
		for _, r := range results {
			d.handlePartEvent(pubsub.Event[message.PartEvent]{
				Type:    pubsub.CreatedEvent,
				Payload: message.PartEvent{SessionID: "S1", MessageID: "M1", Part: r},
			}, d.textGuard.Load())
		}
		waitFor(t, "the bash failure line", func() bool { return countTextPosts(ed.Sends(), "✗ bash") == 1 })
		time.Sleep(50 * time.Millisecond)
		if sends := ed.Sends(); len(sends) != 1 {
			t.Errorf("tool updates %v: posted %q; want only the bash failure", cfg.ToolUpdatesEnabled, sendTexts(sends))
		}
		results = results[:len(results)-1]
	}
}

func TestFormatToolParams_QuestionOmitsMessage(t *testing.T) {
	input := `{"message":"` + questionAnswer + `","questions":[{"question":"Take you there?","options":[]}]}`
	if got := formatToolParams(tools.QuestionToolName, input); strings.Contains(got, "paywall") || got != "questions=1" {
		t.Errorf("formatToolParams = %q; want questions=1 without the message", got)
	}
	if got := formatToolParamMap(tools.QuestionToolName, input); got["questions"] != "1" || len(got) != 1 {
		t.Errorf("formatToolParamMap = %v; want only questions=1", got)
	}
}
