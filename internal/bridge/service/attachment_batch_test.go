package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"github.com/opencode-ai/opencode/internal/flowrun"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/question"
)

func postFileBatch(t *testing.T, s *Service, items ...bridge.InboundMessage) int {
	t.Helper()
	body, e := json.Marshal(bridge.Inbound{Peer: extPeer, Messages: items})
	require.NoError(t, e)
	require.NotContains(t, string(body), `"messageId"`)
	w := httptest.NewRecorder()
	s.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(body)))
	return w.Code
}
func receiveBatch(t *testing.T, s *Service) bridge.Inbound {
	t.Helper()
	select {
	case in := <-s.inboundCh:
		return in
	case <-time.After(time.Second):
		t.Fatal("no parsed inbound")
		return bridge.Inbound{}
	}
}
func fileItem(id, text, content string) bridge.InboundMessage {
	return bridge.InboundMessage{ID: id, Text: text, Attachments: []bridge.Attachment{{FileName: id + ".pdf", MimeType: "application/pdf", Content: []byte(content)}}}
}

type batchAnswer struct {
	answers  [][]string
	followup *question.FollowUp
	err      error
}

func pendingBatchQuestion(t *testing.T, s *Service, r *QuestionRouter) <-chan batchAnswer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := s.app.Questions.Subscribe(ctx)
	done := make(chan batchAnswer, 1)
	go func() {
		var f *question.FollowUp
		ctx = question.WithFollowUpReceiver(ctx, func(v *question.FollowUp) { f = v })
		off := false
		answers, err := s.app.Questions.Ask(ctx, "S1", []question.Prompt{{Question: "Choose", Custom: &off, Options: []question.Option{{Label: "Approve"}}}})
		done <- batchAnswer{answers, f, err}
	}()
	select {
	case ev := <-events:
		r.handleNewRequest(context.Background(), ev.Payload)
	case <-time.After(time.Second):
		t.Fatal("no question")
	}
	return done
}
func takeBatchAnswer(t *testing.T, c <-chan batchAnswer) batchAnswer {
	t.Helper()
	select {
	case got := <-c:
		return got
	case <-time.After(time.Second):
		t.Fatal("question not settled")
		return batchAnswer{}
	}
}

func TestAttachmentParsedOneItemBatchAnswersAndReplays(t *testing.T) {
	s, r, acks, _ := newInboxTestService(t, false)
	answer := pendingBatchQuestion(t, s, r)
	item := fileItem("entry-a", "my typed answer", "pdf")
	require.Equal(t, 202, postFileBatch(t, s, item))
	in := receiveBatch(t, s)
	require.Empty(t, in.Messages)
	require.Equal(t, "entry-a", in.MessageID)
	s.dispatchInbound(context.Background(), in)
	got := takeBatchAnswer(t, answer)
	require.NoError(t, got.err)
	require.Equal(t, [][]string{{"my typed answer"}}, got.answers)
	require.NotNil(t, got.followup)
	require.Len(t, got.followup.Attachments, 1)
	require.Equal(t, []byte("pdf"), got.followup.Attachments[0].Data)
	require.Empty(t, acks.Acks())
	require.EqualValues(t, 3, s.attachmentBytes.Load())
	got.followup.Stored()
	got.followup.Release()
	require.Zero(t, s.attachmentBytes.Load())
	require.Eventually(t, func() bool { return len(acks.Acks()) == 1 }, time.Second, time.Millisecond)
	next := pendingBatchQuestion(t, s, r)
	require.Equal(t, 202, postFileBatch(t, s, item))
	require.Empty(t, s.inboundCh)
	select {
	case <-next:
		t.Fatal("retry settled a newer question")
	default:
	}
	require.Len(t, s.app.Questions.List(), 1)
	require.Eventually(t, func() bool { return len(acks.Acks()) == 2 }, time.Second, time.Millisecond)
}

func TestAttachmentParsedFilesOnlyAndMultiBatchStayQueued(t *testing.T) {
	for _, multiple := range []bool{false, true} {
		t.Run(map[bool]string{false: "one files only", true: "multi never answers"}[multiple], func(t *testing.T) {
			s, r, acks, _ := newInboxTestService(t, false)
			answer := pendingBatchQuestion(t, s, r)
			items := []bridge.InboundMessage{fileItem("a", "", "first")}
			if multiple {
				items[0].Text = "not an answer"
				items = append(items, fileItem("b", "second caption", "second"))
			}
			require.Equal(t, 202, postFileBatch(t, s, items...))
			s.dispatchInbound(context.Background(), receiveBatch(t, s))
			got := takeBatchAnswer(t, answer)
			require.Error(t, got.err)
			require.Empty(t, got.answers)
			require.Nil(t, got.followup)
			queued, finish := r.boxLocked().DrainForDelivery("S1")
			defer finish()
			require.Len(t, queued, len(items))
			require.Empty(t, acks.Acks())
			for i, it := range queued {
				require.Len(t, it.Attachments, 1)
				require.Equal(t, items[i].Attachments[0].Content, it.Attachments[0].Data)
				require.Equal(t, items[i].ID, itemInbound(it).MessageID)
			}
			r.boxLocked().Delivered("S1", queued)
			for _, it := range queued {
				it.Release()
			}
			require.Zero(t, s.attachmentBytes.Load())
			require.Eventually(t, func() bool { return len(acks.Acks()) > 0 }, time.Second, time.Millisecond)
			require.Equal(t, 202, postFileBatch(t, s, items...))
			require.Empty(t, s.inboundCh)
		})
	}
}

func TestAttachmentBatchAdmissionRollsBackEveryItem(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	for i := 0; i < 255; i++ {
		in := fileInbound(string(rune(i + 1)))
		_, full := s.admitAttachment(context.Background(), &in)
		require.False(t, full)
		in.AttachmentAccepted()
	}
	require.Equal(t, 429, postFileBatch(t, s, fileItem("fresh-a", "a", "a"), fileItem("fresh-b", "b", "b")))
	require.Len(t, s.attachmentReceipts, 255)
	require.Zero(t, s.attachmentBytes.Load())
	require.Empty(t, s.inboundCh)
}

func TestAttachmentChangedContentBypassesDeliveredCacheAndKeepsDurableID(t *testing.T) {
	s, r, _, _ := newInboxTestService(t, false)
	_ = r
	c := &testSessionFlows{run: flowrun.Run{ID: "run", ConversationID: "S1", Status: "running"}}
	s.sessionFlows = c
	first := fileItem("a", "caption", "old")
	require.Equal(t, 202, postFileBatch(t, s, first))
	parsed := receiveBatch(t, s)
	digest := attachmentContentDigest(parsed)
	s.dispatchInbound(context.Background(), parsed)
	require.Len(t, c.queued, 1)
	sum := sha256.Sum256([]byte("a"))
	require.Equal(t, "att-"+hex.EncodeToString(sum[:]), c.queued[0].ID)
	require.Equal(t, "a", c.queued[0].SourceID)
	s.delivered.addDigest(s.RemoteJobID(), extPeer, digest, "a")
	changed := fileItem("a", "caption", "new")
	require.Equal(t, 202, postFileBatch(t, s, changed))
	s.dispatchInbound(context.Background(), receiveBatch(t, s))
	require.Len(t, c.queued, 2)
	require.Equal(t, c.queued[0].ID, c.queued[1].ID)
	require.NotEqual(t, c.queued[0].AttachmentDigest, c.queued[1].AttachmentDigest)
	require.NotEqual(t, c.queued[0].SourceDigest, c.queued[1].SourceDigest)
	require.Zero(t, s.attachmentBytes.Load())
}

func TestAttachmentMultiBatchDurableItemsPreserveOrderAndCorrelation(t *testing.T) {
	s, _, _, _ := newInboxTestService(t, false)
	c := &testSessionFlows{run: flowrun.Run{ID: "run", ConversationID: "S1", Status: "running"}}
	s.sessionFlows = c
	items := []bridge.InboundMessage{fileItem("a", "A", "first"), {ID: "plain", Text: "legacy text"}, fileItem("b", "B", "second")}
	require.Equal(t, 202, postFileBatch(t, s, items...))
	s.dispatchInbound(context.Background(), receiveBatch(t, s))
	require.Len(t, c.queued, 3)
	for i, item := range items {
		got := c.queued[i]
		require.Equal(t, item.Text, got.Text)
		if len(item.Attachments) > 0 {
			require.Equal(t, item.ID, got.SourceID)
			require.Equal(t, item.Attachments[0].Content, got.Attachments[0].Content)
		} else {
			require.Equal(t, "plain", got.ID)
			require.Empty(t, got.SourceID)
		}
	}
	require.Zero(t, s.attachmentBytes.Load())
}

func TestAttachmentParsedBatchSlashTextIsLiteralAnswer(t *testing.T) {
	for _, text := range []string{"/help", "/stop"} {
		t.Run(text, func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			answer := pendingBatchQuestion(t, s, r)
			require.Equal(t, 202, postFileBatch(t, s, fileItem("slash", text, "pdf")))
			s.dispatchInbound(context.Background(), receiveBatch(t, s))
			got := takeBatchAnswer(t, answer)
			require.NoError(t, got.err)
			require.Equal(t, [][]string{{text}}, got.answers)
			require.NotNil(t, got.followup)
			require.Len(t, got.followup.Attachments, 1)
			got.followup.Release()
		})
	}
}

func TestAttachmentParsedBatchClearPermitsRetryWithoutAcknowledgement(t *testing.T) {
	s, r, acks, _ := newInboxTestService(t, false)
	item := fileItem("discard", "caption", "pdf")
	require.Equal(t, 202, postFileBatch(t, s, item))
	s.dispatchInbound(context.Background(), receiveBatch(t, s))
	require.Equal(t, 1, r.boxLocked().Len("S1"))
	require.Len(t, s.attachmentReceipts, 1)
	lost := r.ClearSession("S1")
	require.Len(t, lost, 1)
	require.Equal(t, "discard", itemMessageID(lost[0]))
	require.Zero(t, s.attachmentBytes.Load())
	require.Empty(t, s.attachmentReceipts)
	require.Empty(t, acks.Acks())
	require.Equal(t, 202, postFileBatch(t, s, item))
	retried := receiveBatch(t, s)
	retried.DiscardAttachments()
	require.Zero(t, s.attachmentBytes.Load())
}

func TestAttachmentParsedFreeChatBatchPersistsOrderedPartsBeforeAck(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, func(ctx context.Context, _ int) <-chan provider.ProviderEvent {
		return heldStream(ctx, started, nil, true)
	})
	items := []bridge.InboundMessage{fileItem("a", "caption A", "first"), fileItem("b", "caption B", "second")}
	raw, e := json.Marshal(bridge.Inbound{Peer: f.peer, Messages: items})
	require.NoError(t, e)
	w := httptest.NewRecorder()
	f.svc.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(raw)))
	require.Equal(t, 202, w.Code)
	f.svc.dispatchInbound(context.Background(), receiveBatch(t, f.svc))
	recvStart(t, started)
	rows, e := f.messages.List(context.Background(), "S1")
	require.NoError(t, e)
	var user message.Message
	for _, m := range rows {
		if m.Role == message.User && len(m.Parts) >= 6 {
			user = m
			break
		}
	}
	require.Len(t, user.Parts, 7)
	require.IsType(t, message.Finish{}, user.Parts[6])
	require.Equal(t, "caption A", user.Parts[0].(message.TextContent).Text)
	require.Equal(t, []byte("first"), user.Parts[2].(message.BinaryContent).Data)
	require.Equal(t, "caption B", user.Parts[3].(message.TextContent).Text)
	require.Equal(t, []byte("second"), user.Parts[5].(message.BinaryContent).Data)
	require.Zero(t, f.svc.attachmentBytes.Load())
	require.Eventually(t, func() bool { return f.relay.count("delivered") == 1 }, time.Second, time.Millisecond)
	for _, frame := range f.relay.log() {
		if frame.kind == "delivered" {
			require.Equal(t, []string{"a", "b"}, frame.ids)
		}
	}
	_, e = f.svc.StopTurn(context.Background(), f.peer, "finish-batch")
	require.NoError(t, e)
}

func TestAttachmentParsedSingleItemStopReportsOriginalIDAndAllowsRetry(t *testing.T) {
	f := newStopFixture(t, func(context.Context, int) <-chan provider.ProviderEvent { return textStream("unused") })
	f.svc.app.Permissions = permission.NewPermissionService()
	f.svc.app.Permissions.MarkInteractiveSession("S1")
	r := newBufferRouter(f.svc)
	f.svc.questionRouter = r
	item := fileItem("stop-original", "caption", "pdf")
	send := func() {
		raw, e := json.Marshal(bridge.Inbound{Peer: f.peer, Messages: []bridge.InboundMessage{item}})
		require.NoError(t, e)
		w := httptest.NewRecorder()
		f.svc.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(raw)))
		require.Equal(t, 202, w.Code)
	}
	send()
	f.svc.dispatchInbound(context.Background(), receiveBatch(t, f.svc))
	require.Equal(t, 1, r.boxLocked().Len("S1"))
	stopped, e := f.svc.StopTurn(context.Background(), f.peer, "stop-file")
	require.NoError(t, e)
	require.Equal(t, []string{"stop-original"}, stopped.DroppedMessageIDs)
	require.Empty(t, f.svc.attachmentReceipts)
	require.Zero(t, f.svc.attachmentBytes.Load())
	require.Zero(t, f.relay.count("delivered"))
	send()
	receiveBatch(t, f.svc).DiscardAttachments()
}

func TestAttachmentBusyRequeueRetainsReceiptUntilDiscard(t *testing.T) {
	old := busyRetryBudget
	busyRetryBudget = 0
	t.Cleanup(func() { busyRetryBudget = old })
	ag := &attachmentDispatchAgent{busyRetryStubAgent: &busyRetryStubAgent{runErrors: []error{agentpkg.ErrSessionBusy}}}
	s, _ := newDispatchTestSvc(t, ag)
	d := newBareDispatch(s, "S1")
	in := fileInbound("requeue")
	in.Peer = testInbound("").Peer
	replay, full := s.admitAttachment(context.Background(), &in)
	require.False(t, replay)
	require.False(t, full)
	reservation, ok := s.reserveAttachments(in.Attachments)
	require.True(t, ok)
	in.AttachmentReservation = reservation
	in.AttachmentAccepted()
	d.handleInbound(context.Background(), in)
	require.Len(t, s.attachmentReceipts, 1)
	require.NotZero(t, s.attachmentBytes.Load())
	retry := fileInbound("requeue")
	retry.Peer = in.Peer
	replay, full = s.admitAttachment(context.Background(), &retry)
	require.True(t, replay)
	require.False(t, full)
	select {
	case queued := <-d.inbound:
		queued.DiscardAttachments()
		daemonmode.Process.Done()
	default:
		t.Fatal("input was not requeued")
	}
	require.Empty(t, s.attachmentReceipts)
	require.Zero(t, s.attachmentBytes.Load())
}

type rejectingBatchFlow struct{ *testSessionFlows }

func (c rejectingBatchFlow) QueueFlowMessages(context.Context, string, []app.FlowSteeringMessage) error {
	return flowrun.ErrConflict
}

type batchFailureAdapter struct {
	failures int
	*stubAdapter
	ids []string
}

func (a *batchFailureAdapter) SendUndelivered(_ context.Context, _ bridge.PeerRef, ids []string) error {
	a.failures++
	a.ids = append(a.ids, ids...)
	return nil
}
func TestAttachmentParsedBatchFailureCorrelatesOriginalItems(t *testing.T) {
	s, _, _, _ := newInboxTestService(t, false)
	s.sessionFlows = rejectingBatchFlow{&testSessionFlows{run: flowrun.Run{ID: "run", ConversationID: "S1", Status: "running"}}}
	ad := &batchFailureAdapter{stubAdapter: newStubAdapter(extPeer.Channel, extPeer.Identity)}
	s.adapters[adapterKey(extPeer.Channel, extPeer.Identity)] = ad
	items := []bridge.InboundMessage{fileItem("a", "A", "first"), fileItem("b", "B", "second")}
	require.Equal(t, 202, postFileBatch(t, s, items...))
	s.dispatchInbound(context.Background(), receiveBatch(t, s))
	require.Equal(t, []string{"a", "b"}, ad.ids)
	require.Zero(t, s.attachmentBytes.Load())
	require.Empty(t, s.attachmentReceipts)
	require.Equal(t, 202, postFileBatch(t, s, items...))
	receiveBatch(t, s).DiscardAttachments()
}
func TestAttachmentParsedCancellationBeforeSettlementRetainsOnlyQueuedOwner(t *testing.T) {
	s, r, acks, _ := newInboxTestService(t, false)
	q, _ := pendingReplyRequest(t, s)
	r.handleNewRequest(context.Background(), q)
	s.app.Questions = cancelBeforeUnanswered{s.app.Questions}
	require.Equal(t, 202, postFileBatch(t, s, fileItem("cancel", "", "pdf")))
	s.dispatchInbound(context.Background(), receiveBatch(t, s))
	require.Empty(t, r.settledReplies)
	require.Equal(t, 1, r.boxLocked().Len("S1"))
	require.Empty(t, acks.Acks())
	require.NotZero(t, s.attachmentBytes.Load())
	r.ClearSession("S1")
	require.Zero(t, s.attachmentBytes.Load())
	require.Empty(t, s.attachmentReceipts)
}

type attachmentDispatchAgent struct {
	*busyRetryStubAgent
	panicAfterStore bool
}

func (a *attachmentDispatchAgent) RunWith(ctx context.Context, sid, text string, n int, opts agentpkg.RunOptions, atts ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	if a.panicAfterStore {
		opts.InputStored()
		panic("fixture after persistence")
	}
	return a.Run(ctx, sid, text, n, atts...)
}
func TestAttachmentPanicAfterPersistencePreservesAcceptedReceipt(t *testing.T) {
	ag := &attachmentDispatchAgent{busyRetryStubAgent: &busyRetryStubAgent{}, panicAfterStore: true}
	s, _ := newDispatchTestSvc(t, ag)
	d := newBareDispatch(s, "S1")
	in := fileInbound("stored")
	in.Peer = testInbound("").Peer
	replay, full := s.admitAttachment(context.Background(), &in)
	require.False(t, replay)
	require.False(t, full)
	reservation, ok := s.reserveAttachments(in.Attachments)
	require.True(t, ok)
	in.AttachmentReservation = reservation
	in.AttachmentAccepted()
	d.handleInbound(context.Background(), in)
	require.Len(t, s.attachmentReceipts, 1)
	require.Zero(t, s.attachmentBytes.Load())
	retry := fileInbound("stored")
	retry.Peer = in.Peer
	replay, full = s.admitAttachment(context.Background(), &retry)
	require.True(t, replay)
	require.False(t, full)
}

func TestFileCaptionIsLiteralInput(t *testing.T) {
	for _, tc := range []struct {
		caption string
		bound   bool
	}{
		{"fq0:my caption", false},
		{"/help", true},
	} {
		t.Run(tc.caption, func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			answer := pendingBatchQuestion(t, s, r)
			item := fileItem("entry", tc.caption, "file")
			if tc.bound {
				in := bridge.Inbound{Peer: extPeer, QuestionRequestID: s.app.Questions.List()[0].ID, Text: item.Text, Attachments: item.Attachments}
				raw, err := json.Marshal(in)
				require.NoError(t, err)
				w := httptest.NewRecorder()
				s.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(raw)))
				require.Equal(t, 202, w.Code)
			} else {
				require.Equal(t, 202, postFileBatch(t, s, item))
			}
			s.dispatchInbound(context.Background(), receiveBatch(t, s))
			got := takeBatchAnswer(t, answer)
			require.NoError(t, got.err)
			require.Equal(t, [][]string{{tc.caption}}, got.answers)
			require.NotNil(t, got.followup)
			require.Equal(t, []byte("file"), got.followup.Attachments[0].Data)
			got.followup.Release()
			require.Zero(t, s.attachmentBytes.Load())
		})
	}
}

func TestRejectedReplacementKeepsAcceptedReceipt(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	first := fileItem("same", "caption", "one")
	require.Equal(t, 202, postFileBatch(t, s, first))
	original := receiveBatch(t, s)
	defer original.DiscardAttachments()
	s.attachmentBytes.Store(inboundAttachmentBudget)
	require.Equal(t, 429, postFileBatch(t, s, fileItem("same", "caption", "two")))
	require.Equal(t, 202, postFileBatch(t, s, first))
	require.Empty(t, s.inboundCh)
}
