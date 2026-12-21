package flowrun

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func testAnswerFollowup(t *testing.T, setup func(*testing.T) *Store) {
	ctx := context.Background()
	s := setup(t)
	r := newRun(t, s, "named")
	l := leaseRun(t, s, r)
	q, err := s.PutQuestion(ctx, l, Question{ID: "q", RequestID: "request", SessionID: "step-session", StepID: "step", Descriptor: json.RawMessage(`{}`)})
	require.NoError(t, err)
	follow := Inbox{ID: "answer-files", Payload: json.RawMessage(`{"followUp":true,"targetSessionId":"step-session","targetStepId":"step","targetQuestionId":"q","attachments":[{"mimeType":"text/plain","content":"QQ=="}]}`)}
	answer := json.RawMessage(`{"answers":[["typed"]],"attachmentDigest":"a"}`)
	// A conflicting inbox receipt makes the entire answer transaction fail.
	_, _, err = s.QueueInbox(ctx, r.ID, follow.ID, json.RawMessage(`{"text":"older"}`))
	require.NoError(t, err)
	_, created, err := s.AnswerQuestion(ctx, r.ID, q.ID, "answer", answer, follow)
	require.ErrorIs(t, err, ErrConflict)
	require.False(t, created)
	unchanged, err := s.GetQuestion(ctx, r.ID, q.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", unchanged.Status)
	follow.ID = "new-answer-files"
	_, created, err = s.AnswerQuestion(ctx, r.ID, q.ID, "answer", answer, follow)
	require.NoError(t, err)
	require.True(t, created)
	_, created, err = s.AnswerQuestion(ctx, r.ID, q.ID, "answer", answer, follow)
	require.NoError(t, err)
	require.False(t, created)
	require.NoError(t, s.AckAnswer(ctx, l, q.ID))
	_, created, err = s.AnswerQuestion(ctx, r.ID, q.ID, "answer", answer, follow)
	require.NoError(t, err)
	require.False(t, created)
	changed := follow
	changed.Payload = json.RawMessage(`{"followUp":true,"targetSessionId":"step-session","targetStepId":"step","attachments":[{"mimeType":"text/plain","content":"Qg=="}]}`)
	_, _, err = s.AnswerQuestion(ctx, r.ID, q.ID, "answer", answer, changed)
	require.ErrorIs(t, err, ErrConflict)
	_, _, err = s.AnswerQuestion(ctx, r.ID, q.ID, "other", json.RawMessage(`{"attachmentDigest":"b"}`), changed)
	require.ErrorIs(t, err, ErrConflict)
	pending, err := s.PeekInbox(ctx, r.ID)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	// Follow-up rows do not interrupt a subsequent question, even with its target.
	q2, err := s.PutQuestion(ctx, l, Question{ID: "q2", RequestID: "request2", SessionID: "step-session", StepID: "step", Descriptor: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.NoError(t, s.AckInbox(ctx, l, []string{"answer-files"}))
	_, _, err = s.QueueInbox(ctx, r.ID, "same-question-followup", json.RawMessage(`{"followUp":true,"targetQuestionId":"q2","targetSessionId":"step-session"}`))
	require.NoError(t, err)
	_, claimed, err := s.TargetInbox(ctx, l, q2.ID, "unanswered")
	require.NoError(t, err)
	require.Empty(t, claimed)
	_, created, err = s.AnswerQuestion(ctx, r.ID, q2.ID, "a2", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.True(t, created)
}

func TestAnswerFollowupRollsBackOnQuestionWriteFailure(t *testing.T) {
	ctx := context.Background()
	s := sqliteStore(t)
	r := newRun(t, s, "named")
	l := leaseRun(t, s, r)
	q, err := s.PutQuestion(ctx, l, Question{ID: "q", RequestID: "r", SessionID: "session", Descriptor: json.RawMessage(`{}`)})
	require.NoError(t, err)
	_, err = s.conn.Exec(`CREATE TRIGGER fail_answer BEFORE UPDATE OF answer ON conversation_flow_questions BEGIN SELECT RAISE(ABORT,'injected answer failure'); END`)
	require.NoError(t, err)
	_, created, err := s.AnswerQuestion(ctx, r.ID, q.ID, "answer", json.RawMessage(`{}`), Inbox{ID: "files", Payload: json.RawMessage(`{"followUp":true,"targetSessionId":"session"}`)})
	require.Error(t, err)
	require.False(t, created)
	pending, err := s.PeekInbox(ctx, r.ID)
	require.NoError(t, err)
	require.Empty(t, pending)
	q, err = s.GetQuestion(ctx, r.ID, q.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", q.Status)
}

func testAddressedInboxReplay(t *testing.T, setup func(*testing.T) *Store) {
	ctx := context.Background()
	s := setup(t)
	r := newRun(t, s, "named")
	l := leaseRun(t, s, r)
	q, err := s.PutQuestion(ctx, l, Question{ID: "q", RequestID: "r", SessionID: "session", Descriptor: json.RawMessage(`{}`)})
	require.NoError(t, err)
	payload := json.RawMessage(`{"addressedRequestId":"r","targetQuestionId":"q","attachments":[{"content":"QQ=="}]}`)
	_, created, err := s.QueueInbox(ctx, r.ID, "rb-a", payload)
	require.NoError(t, err)
	require.True(t, created)
	_, err = s.InterruptQuestion(ctx, l, q.ID, "unanswered")
	require.NoError(t, err)
	_, created, err = s.QueueInbox(ctx, r.ID, "rb-a", payload)
	require.NoError(t, err)
	require.False(t, created)
	_, _, err = s.QueueInbox(ctx, r.ID, "rb-b", payload)
	require.ErrorIs(t, err, ErrQuestionNotPending)
}
