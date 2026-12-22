package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/inbox"
)

func TestAttachmentAddressedFilesOnlyEvictionFailsReceiptAndNotifies(t *testing.T) {
	s, r, ad, _ := newInboxTestService(t, false)
	q, _ := pendingReplyRequest(t, s)
	r.handleNewRequest(context.Background(), q)
	old := fileInbound("")
	old.Peer = extPeer
	old.Text = ""
	replay, full := s.admitAttachment(context.Background(), &old)
	require.False(t, replay)
	require.False(t, full)
	old.AttachmentReservation, _ = s.reserveAttachments(old.Attachments)
	old.AttachmentAccepted()
	r.box().Push("S1", s.onInboxDelivered, inboxItem("", old, 1))
	for i := 1; i < interactiveInboundBufferCap; i++ {
		r.box().Push("S1", s.onInboxDelivered, inbox.Item{Text: "queued"})
	}
	replacement := fileInbound("replacement")
	replacement.Text = ""
	replacement.Peer = extPeer
	replacement.AttachmentReservation, _ = s.reserveAttachments(replacement.Attachments)
	_, refusal := r.replyRequest(q.ID, questionReplyInput{SessionID: "S1", Text: &replacement.Text, FollowUp: inboundFollowUp(replacement)})
	require.Empty(t, refusal)
	require.Empty(t, s.attachmentReceipts)
	require.EqualValues(t, len(replacement.Attachments[0].Content), s.attachmentBytes.Load())
	require.Eventually(t, func() bool {
		for _, sent := range ad.Sends() {
			if strings.Contains(sent.Text, "lost") {
				return true
			}
		}
		return false
	}, time.Second, time.Millisecond)
	r.ClearSession("S1")
	require.Zero(t, s.attachmentBytes.Load())
}
func TestAttachmentBufferedInactiveGuardFailsReceipt(t *testing.T) {
	s, r, _, _ := newInboxTestService(t, false)
	q, _ := pendingReplyRequest(t, s)
	in := fileInbound("old")
	in.Peer = extPeer
	in.Text = "Approve"
	replay, full := s.admitAttachment(context.Background(), &in)
	require.False(t, replay)
	require.False(t, full)
	in.AttachmentReservation, _ = s.reserveAttachments(in.Attachments)
	in.AttachmentAccepted()
	r.BufferInbound(context.Background(), "S1", in)
	original := s.app.Questions
	s.app.Questions = &interleavedQuestionReply{Service: original, before: func() { r.ClearSession("S1"); require.NoError(t, original.Reject(q.ID)) }}
	r.handleNewRequest(context.Background(), q)
	require.Zero(t, r.bufferedLen("S1"))
	require.Zero(t, s.attachmentBytes.Load())
	require.Empty(t, s.attachmentReceipts)
	retry := fileInbound("old")
	retry.Peer = extPeer
	retry.Text = "Approve"
	replay, full = s.admitAttachment(context.Background(), &retry)
	require.False(t, replay)
	require.False(t, full)
	retry.AttachmentFailed()
}
func TestAttachmentNonDurableReplyRaceRetainsLegacyRefusal(t *testing.T) {
	s, r, _, _ := newInboxTestService(t, false)
	q, _ := pendingReplyRequest(t, s)
	r.handleNewRequest(context.Background(), q)
	original := s.app.Questions
	s.app.Questions = &interleavedQuestionReply{Service: original, before: func() { require.NoError(t, original.Reject(q.ID)) }}
	text := "Approve"
	_, refusal := r.replyRequest(q.ID, questionReplyInput{SessionID: "S1", Text: &text})
	require.Equal(t, "question_not_pending", refusal)
}
func TestAttachmentDeliveryEventsNeverEchoDerivedIDsWithoutSource(t *testing.T) {
	s, _, ad, _ := newInboxTestService(t, false)
	origin, err := json.Marshal(extPeer)
	require.NoError(t, err)
	controller := &testSessionFlows{}
	s.sessionFlows = controller
	messages := []app.FlowSteeringMessage{}
	for _, id := range []string{"att-file", "rb-request", "answer-files-answer"} {
		messages = append(messages, app.FlowSteeringMessage{ID: id, Origin: origin, AttachmentDigest: "stored-file-digest"})
	}
	messages = append(messages, app.FlowSteeringMessage{ID: "att-correlated", SourceID: "original", Origin: origin}, app.FlowSteeringMessage{ID: "legacy-text", Origin: origin})
	legacy := bridge.Inbound{Peer: extPeer, Messages: []bridge.InboundMessage{{ID: "att-user-chosen", Text: "a"}, {ID: "rb-user", Text: "b"}, {ID: "answer-files-user", Text: "c"}}}
	controller.run.Status = "running"
	require.True(t, s.routeSessionFlowInput(context.Background(), "S1", legacy))
	require.Len(t, controller.queued, 3)
	for _, item := range controller.queued {
		require.Empty(t, item.SourceID)
		require.Empty(t, item.AttachmentDigest)
	}
	messages = append(messages, controller.queued...)
	s.deliverSessionFlowEvent(context.Background(), app.FlowRunEvent{ID: "event", RunID: "run", ConversationID: "S1", Type: "session.flow.messages.delivered", Messages: messages})
	require.Len(t, ad.Acks(), 1)
	require.Equal(t, []string{"original", "legacy-text", "att-user-chosen", "rb-user", "answer-files-user"}, ad.Acks()[0])
}
