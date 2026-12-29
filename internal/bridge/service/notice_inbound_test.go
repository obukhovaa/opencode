package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/permission"
)

const noticeText = "Automatic notice: the person opened the settings page. Context only."

func noticeInbound(text string) bridge.Inbound {
	return bridge.Inbound{Peer: extPeer, Text: text, Source: bridge.InboundSourceNotice}
}

func typedInbound(text string) bridge.Inbound {
	return bridge.Inbound{Peer: extPeer, Text: text, Source: bridge.InboundSourceMessage}
}

func postInbound(t *testing.T, svc *Service, body bridge.Inbound) int {
	t.Helper()
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(server.URL+"/router/inbound", "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func noticeQuestionPending(svc *Service, id string) bool {
	for _, req := range svc.app.Questions.List() {
		if req.ID == id {
			return true
		}
	}
	return false
}

func noAnswerYet(t *testing.T, errCh <-chan error, ansCh <-chan [][]string) {
	t.Helper()
	select {
	case ans := <-ansCh:
		t.Fatalf("the question was answered: %v", ans)
	case err := <-errCh:
		t.Fatalf("the question was closed: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

func wantAnswer(t *testing.T, ansCh <-chan [][]string, want string) {
	t.Helper()
	select {
	case ans := <-ansCh:
		if !reflect.DeepEqual(ans, [][]string{{want}}) {
			t.Fatalf("answer = %v, want [[%s]]", ans, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the question was never answered")
	}
}

func heldNoticeCount(r *QuestionRouter, sessionID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.heldNotices[sessionID])
}

func waitBuffered(t *testing.T, r *QuestionRouter, sessionID string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for r.bufferedLen(sessionID) != want {
		if time.Now().After(deadline) {
			t.Fatalf("buffered = %d, want %d", r.bufferedLen(sessionID), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRouterInbound_AcceptsNoticeSource(t *testing.T) {
	svc, _ := newOrchestratorForTest(t)
	if status := postInbound(t, svc, noticeInbound(noticeText)); status != http.StatusAccepted {
		t.Fatalf("status %d, want 202", status)
	}
	select {
	case got := <-svc.inboundCh:
		if got.Source != bridge.InboundSourceNotice || got.Text != noticeText {
			t.Fatalf("inbound = %+v, want the notice source and its text", got)
		}
	case <-time.After(time.Second):
		t.Fatal("inbound did not land on inboundCh")
	}
}

func TestRouterInbound_RejectsNoticeBatch(t *testing.T) {
	svc, _ := newOrchestratorForTest(t)
	body := bridge.Inbound{Peer: extPeer, Source: bridge.InboundSourceNotice, Messages: []bridge.InboundMessage{{ID: "n1", Text: noticeText}}}
	if status := postInbound(t, svc, body); status != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: a batch would close a pending question unanswered", status)
	}
}

func TestNoticeNeverAnswersPendingQuestionAndIsDeliveredAfterIt(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)

	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))

	noAnswerYet(t, errCh, ansCh)
	if !noticeQuestionPending(svc, req.ID) {
		t.Fatal("the notice settled the question")
	}
	if got := heldNoticeCount(r, "S1"); got != 1 {
		t.Fatalf("held notices = %d, want 1", got)
	}
	if n := r.bufferedLen("S1"); n != 0 {
		t.Fatalf("the notice reached the agent's input (%d queued) while the question was pending", n)
	}

	svc.dispatchInbound(context.Background(), typedInbound("Approve"))

	wantAnswer(t, ansCh, "Approve")
	waitBuffered(t, r, "S1", 1)
	items := r.box().DrainAll("S1")
	if got := itemInbound(items[0]); got.Source != bridge.InboundSourceNotice || got.Text != noticeText {
		t.Fatalf("delivered %+v, want the held notice as ordinary input", got)
	}
}

func TestNoticeCarryingPendingRequestIDStaysPending(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)

	in := noticeInbound("Approve")
	in.QuestionRequestID = req.ID
	svc.dispatchInbound(context.Background(), in)

	noAnswerYet(t, errCh, ansCh)
	if !noticeQuestionPending(svc, req.ID) {
		t.Fatal("a notice with the question's request id settled it")
	}
	if got := heldNoticeCount(r, "S1"); got != 1 {
		t.Fatalf("held notices = %d, want 1", got)
	}
}

func TestNoticeWithEncodedFlowQuestionValueStaysPending(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)
	value, err := bridge.FlowQuestionValue(req.ID, 0)
	if err != nil {
		t.Fatal(err)
	}

	svc.dispatchInbound(context.Background(), noticeInbound(value+" the person opened the settings page"))

	noAnswerYet(t, errCh, ansCh)
	if !noticeQuestionPending(svc, req.ID) {
		t.Fatal("a notice that begins with an encoded question value settled the question")
	}
	if got := heldNoticeCount(r, "S1"); got != 1 {
		t.Fatalf("held notices = %d, want 1", got)
	}
}

func TestNoticeBufferedDuringBusyTurnNeverAnswersNextQuestion(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))
	if n := r.bufferedLen("S1"); n != 1 {
		t.Fatalf("buffered = %d, want the notice queued while no question is pending", n)
	}

	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)

	noAnswerYet(t, errCh, ansCh)
	if !noticeQuestionPending(svc, req.ID) {
		t.Fatal("a buffered notice answered the new question")
	}
	r.mu.Lock()
	_, registered := r.pending["S1"]
	r.mu.Unlock()
	if !registered {
		t.Fatal("the question is not pending in the router")
	}
	if n := r.bufferedLen("S1"); n != 1 {
		t.Fatalf("buffered = %d, want the notice kept for the agent loop", n)
	}
}

func TestBufferedMessageStillAnswersPastABufferedNotice(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))
	svc.dispatchInbound(context.Background(), typedInbound("Approve"))

	_, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)

	wantAnswer(t, ansCh, "Approve")
	items := r.box().DrainAll("S1")
	if len(items) != 1 || itemInbound(items[0]).Source != bridge.InboundSourceNotice {
		t.Fatalf("left in the buffer: %v, want only the notice", items)
	}
}

func TestHeldNoticeDeliveredWhenQuestionIsRejected(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)
	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))
	noAnswerYet(t, errCh, ansCh)

	if err := svc.app.Questions.Reject(req.ID); err != nil {
		t.Fatalf("Reject: %v", err)
	}

	waitBuffered(t, r, "S1", 1)
}

func TestHeldNoticesKeepTheirOrder(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)
	for _, text := range []string{"first notice", "second notice", "third notice"} {
		svc.dispatchInbound(context.Background(), noticeInbound(text))
	}
	noAnswerYet(t, errCh, ansCh)

	svc.dispatchInbound(context.Background(), typedInbound("Reject"))

	wantAnswer(t, ansCh, "Reject")
	waitBuffered(t, r, "S1", 3)
	var got []string
	for _, it := range r.box().DrainAll("S1") {
		got = append(got, itemInbound(it).Text)
	}
	if want := []string{"first notice", "second notice", "third notice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("delivered %v, want %v", got, want)
	}
}

func TestHeldNoticeNeverAnswersASecondQuestion(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	errCh, ansCh, first := askAsync(t, svc)
	r.handleNewRequest(context.Background(), first)
	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))
	noAnswerYet(t, errCh, ansCh)

	svc.dispatchInbound(context.Background(), typedInbound("Approve"))
	wantAnswer(t, ansCh, "Approve")
	err2, ans2, second := askAsync(t, svc)
	r.handleNewRequest(context.Background(), second)

	noAnswerYet(t, err2, ans2)
	if !noticeQuestionPending(svc, second.ID) {
		t.Fatal("the held notice settled the second question")
	}

	svc.dispatchInbound(context.Background(), typedInbound("Reject"))
	wantAnswer(t, ans2, "Reject")
	waitBuffered(t, r, "S1", 1)
}

func TestHeldNoticeReachesTheDispatcherOfANonInteractiveSession(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	svc.app.Permissions = permission.NewPermissionService()
	d := newBareDispatch(svc, "S1")
	svc.dispatchMu.Lock()
	svc.dispatchers["S1"] = d
	svc.dispatchMu.Unlock()
	errCh, ansCh, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)

	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))

	noAnswerYet(t, errCh, ansCh)
	if !noticeQuestionPending(svc, req.ID) {
		t.Fatal("the notice settled the question")
	}
	if n := len(d.inbound); n != 0 {
		t.Fatalf("the notice reached the dispatcher (%d queued) while the question was pending", n)
	}
	if n := r.bufferedLen("S1"); n != 0 {
		t.Fatalf("the notice was buffered (%d queued) for a session that is not interactive", n)
	}

	svc.dispatchInbound(context.Background(), typedInbound("Approve"))

	wantAnswer(t, ansCh, "Approve")
	select {
	case got := <-d.inbound:
		if got.Source != bridge.InboundSourceNotice || got.Text != noticeText {
			t.Fatalf("dispatched %+v, want the held notice with its text unchanged", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the held notice never reached the dispatcher")
	}
	if n := len(d.inbound); n != 0 {
		t.Fatalf("%d more inbound dispatched, want only the notice", n)
	}
}

func TestNoticeWithoutQuestionIsOrdinaryInput(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)

	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))

	if n := r.bufferedLen("S1"); n != 1 {
		t.Fatalf("buffered = %d, want 1", n)
	}
	if got := heldNoticeCount(r, "S1"); got != 0 {
		t.Fatalf("held notices = %d, want 0 with no question pending", got)
	}
}

func TestNoticeNeverGetsAnAnswerAcknowledgement(t *testing.T) {
	if !(bridge.Inbound{Source: bridge.InboundSourceNotice}).AnswerWasAcknowledgedByTransport() {
		t.Fatal("a notice would be acknowledged as an answer")
	}
}

func TestClearSessionDropsHeldNotices(t *testing.T) {
	svc, r, _, _ := newInboxTestService(t, false)
	_, _, req := askAsync(t, svc)
	r.handleNewRequest(context.Background(), req)
	svc.dispatchInbound(context.Background(), noticeInbound(noticeText))

	r.ClearSession("S1")

	if got := heldNoticeCount(r, "S1"); got != 0 {
		t.Fatalf("held notices = %d after ClearSession, want 0", got)
	}
}
