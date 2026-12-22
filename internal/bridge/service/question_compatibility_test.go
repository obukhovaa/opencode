package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/flowrun"
)

func TestRequestBoundDurableFailurePreservesTextOnlyRefusal(t *testing.T) {
	for _, files := range []bool{false, true} {
		name := "text only"
		if files {
			name = "with files"
		}
		t.Run(name, func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			q, _ := pendingReplyRequest(t, s)
			r.handleNewRequest(context.Background(), q)
			_, conn := newOrchestratorForTest(t)
			s.app.FlowRuns = flowrun.New(conn, bridgeFlowQueries{db.New(conn)}, "proj", "sqlite")
			require.NoError(t, conn.Close()) // Force the actual durable lookup to fail.
			text := "Approve"
			in := questionReplyInput{SessionID: "S1", Text: &text}
			expected := "question_not_pending"
			if files {
				in.FollowUp = inboundFollowUp(fileInbound("file-entry"))
				expected = "question_store_unavailable"
			}
			replay, refusal := r.replyRequest(q.ID, in)
			require.False(t, replay)
			require.Equal(t, expected, refusal)
			require.Len(t, s.app.Questions.List(), 1)
			require.Empty(t, r.settledReplies)
			require.Zero(t, r.bufferedLen("S1"))
		})
	}
}

func TestHTTPPendingQuestionOneTextOnlyItemStaysQueued(t *testing.T) {
	s, r, acks, _ := newInboxTestService(t, false)
	answer := pendingBatchQuestion(t, s, r)
	item := bridge.InboundMessage{ID: "text-entry", Text: "Approve"}
	require.Equal(t, 202, postFileBatch(t, s, item))
	parsed := receiveBatch(t, s)
	require.Len(t, parsed.Messages, 1)
	s.dispatchInbound(context.Background(), parsed)
	got := takeBatchAnswer(t, answer)
	require.Error(t, got.err)
	require.Empty(t, got.answers)
	require.Nil(t, got.followup)
	require.Empty(t, s.app.Questions.List())
	queued, finish := r.boxLocked().DrainForDelivery("S1")
	defer finish()
	require.Len(t, queued, 1)
	require.Equal(t, item.Text, queued[0].Text)
	require.Equal(t, item.ID, itemInbound(queued[0]).MessageID)
	require.Empty(t, queued[0].Attachments)
	require.Empty(t, acks.Acks())
	r.boxLocked().Delivered("S1", queued)
	require.Eventually(t, func() bool { return len(acks.Acks()) == 1 }, time.Second, time.Millisecond)
	require.Equal(t, [][]string{{item.ID}}, acks.Acks())
	require.Zero(t, s.attachmentBytes.Load())
}

func TestAddressedFileStoreFailureDoesNotSettleQuestion(t *testing.T) {
	s, r, _, _ := newInboxTestService(t, false)
	q, _ := pendingReplyRequest(t, s)
	r.handleNewRequest(context.Background(), q)
	_, conn := newOrchestratorForTest(t)
	s.app.FlowRuns = flowrun.New(conn, bridgeFlowQueries{db.New(conn)}, "proj", "sqlite")
	require.NoError(t, conn.Close())
	adapter := &batchFailureAdapter{stubAdapter: newStubAdapter(extPeer.Channel, extPeer.Identity)}
	s.adapters[adapterKey(extPeer.Channel, extPeer.Identity)] = adapter
	in := fileInbound("")
	in.Peer = extPeer
	in.QuestionRequestID = q.ID
	in.Text = ""
	in.AttachmentReservation, _ = s.reserveAttachments(in.Attachments)
	require.True(t, s.routeRequestQuestionReply(context.Background(), "S1", in))
	require.Equal(t, 1, adapter.failures)
	require.Empty(t, adapter.ids)
	require.Empty(t, adapter.Sends())
	require.Len(t, s.app.Questions.List(), 1)
	require.Empty(t, r.settledReplies)
	require.Zero(t, s.attachmentBytes.Load())
}
