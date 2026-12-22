package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/question"
)

func TestAttachmentQuestionTypedAnswerIgnoresCustomRestriction(t *testing.T) {
	for _, text := range []string{"my typed answer", "1", "Approve, unknown"} {
		t.Run(text, func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			off := false
			q, result := pendingReplyPrompts(t, s, []question.Prompt{{Question: "Approve?", Custom: &off, Options: []question.Option{{Label: "Approve"}, {Label: "Reject"}}}})
			r.handleNewRequest(context.Background(), q)
			in := fileInbound("transport")
			in.Text = text
			require.True(t, r.TryHandleQuestionReply(context.Background(), "S1", in))
			select {
			case answers := <-result:
				want := text
				if text == "1" {
					want = "Approve"
				}
				require.Equal(t, [][]string{{want}}, answers)
			case <-time.After(time.Second):
				t.Fatal("answer not delivered")
			}
		})
	}
}
func TestAttachmentRequestSettlementReplayAndConflict(t *testing.T) {
	for _, filesOnly := range []bool{false, true} {
		t.Run(map[bool]string{true: "files only", false: "typed"}[filesOnly], func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			q, _ := pendingReplyRequest(t, s)
			r.handleNewRequest(context.Background(), q)
			in := fileInbound("transport")
			in.QuestionRequestID = q.ID
			in.Text = "Approve"
			if filesOnly {
				in.Text = ""
			}
			input := questionReplyInput{SessionID: "S1", Text: &in.Text, FollowUp: inboundFollowUp(in), AttachmentDigest: followUpDigest(inboundFollowUp(in))}
			replay, refusal := r.replyRequest(q.ID, input)
			require.False(t, replay)
			require.Empty(t, refusal)
			next, _ := pendingReplyRequest(t, s)
			// Do not fan out Q2 while Q1's files remain queued: the exact request guard
			// must still leave the live Q2 untouched even before its Created event.
			replay, refusal = r.replyRequest(q.ID, input)
			require.True(t, replay)
			require.Empty(t, refusal)
			changed := in
			changed.Attachments = []bridge.Attachment{{FileName: "other.pdf", MimeType: "application/pdf", Content: []byte("other")}}
			input.FollowUp = inboundFollowUp(changed)
			input.AttachmentDigest = followUpDigest(input.FollowUp)
			_, refusal = r.replyRequest(q.ID, input)
			require.Equal(t, "reply_conflict", refusal)
			input.SessionID = "other"
			_, refusal = r.replyRequest(q.ID, input)
			require.Equal(t, "session_mismatch", refusal)
			require.Len(t, s.app.Questions.List(), 1)
			require.Equal(t, next.ID, s.app.Questions.List()[0].ID)
		})
	}
}
func TestAttachmentInboundValidation(t *testing.T) {
	in := fileInbound("id")
	in.QuestionRequestID = "q"
	require.Empty(t, validateInboundBody(in))
	in.Text = ""
	require.Empty(t, validateInboundBody(in))
	in.Attachments = nil
	require.NotEmpty(t, validateInboundBody(in))
	in = bridge.Inbound{Messages: []bridge.InboundMessage{{ID: "a", Attachments: fileInbound("").Attachments}}}
	require.Empty(t, validateInboundBody(in))
	in.Messages[0].Attachments = nil
	require.NotEmpty(t, validateInboundBody(in))
}

type cancelBeforeUnanswered struct{ question.Service }

func (s cancelBeforeUnanswered) Unanswered(id, note string, beforeWake ...func()) error {
	_ = s.Service.Reject(id)
	return s.Service.Unanswered(id, note, beforeWake...)
}
func TestAttachmentFilesOnlyCancellationBeforeSettlementDoesNotQueue(t *testing.T) {
	for _, bound := range []bool{true, false} {
		t.Run(map[bool]string{true: "request bound", false: "ordinary"}[bound], func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			q, _ := pendingReplyRequest(t, s)
			r.handleNewRequest(context.Background(), q)
			in := fileInbound("id")
			in.Peer = extPeer
			in.Text = ""
			reservation, ok := s.reserveAttachments(in.Attachments)
			require.True(t, ok)
			in.AttachmentReservation = reservation
			s.app.Questions = cancelBeforeUnanswered{s.app.Questions}
			if bound {
				in.QuestionRequestID = q.ID
				require.True(t, s.routeRequestQuestionReply(context.Background(), "S1", in))
				require.Zero(t, s.attachmentBytes.Load())
			} else {
				require.False(t, r.TryHandleQuestionReply(context.Background(), "S1", in))
				require.NotZero(t, s.attachmentBytes.Load())
			}
			require.Zero(t, r.boxLocked().Len("S1"))
			require.Empty(t, r.settledReplies)
			if !bound {
				r.BufferInbound(context.Background(), "S1", in)
				require.Equal(t, 1, r.boxLocked().Len("S1"))
				r.ClearSession("S1")
				require.Zero(t, s.attachmentBytes.Load())
			}
		})
	}
}
