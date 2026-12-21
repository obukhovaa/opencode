package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/flow"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/question"
)

func inputRun(t *testing.T) (*App, *dynamicRun, context.Context, *sql.DB) {
	t.Helper()
	a, _, root, _, ctx, database := newStoredWorkflowDB(t)
	record, _, err := a.FlowRuns.Create(ctx, flowrun.Run{ID: "input-run", ConversationID: root, Kind: "generated", Status: "running", InvocationID: "input", Snapshot: json.RawMessage(`{}`), Origin: json.RawMessage(`{}`)})
	require.NoError(t, err)
	lease, err := a.FlowRuns.Claim(ctx, record.ID, "input-owner", time.Minute)
	require.NoError(t, err)
	run := &dynamicRun{record: &record, lease: lease, cancel: func() {}, done: make(chan struct{})}
	a.dynamicRuns = map[string]*dynamicRun{root: run}
	t.Cleanup(func() {
		delete(a.dynamicRuns, root)
		close(run.done)
		_ = a.FlowRuns.Release(context.Background(), lease, "")
	})
	return a, run, ctx, database
}
func fileInput(id string) FlowSteeringMessage {
	return FlowSteeringMessage{ID: id, Attachments: []message.Attachment{{FileName: id + ".txt", MimeType: "text/plain", Content: []byte("file-" + id)}}}
}
func persistedArgs(t *testing.T, args map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	var restored map[string]any
	require.NoError(t, json.Unmarshal(raw, &restored))
	return restored
}

func TestStoredFileInboxFrozenRecoveryAndAtomicAcknowledgement(t *testing.T) {
	a, run, ctx, database := inputRun(t)
	root := run.record.ConversationID
	child, err := a.Sessions.CreateFlowSession(ctx, "file-step", root, "step")
	require.NoError(t, err)
	queue := func(id string) {
		require.NoError(t, a.QueueFlowMessages(question.WithSteeringQuestion(ctx, ""), root, []FlowSteeringMessage{fileInput(id)}))
	}
	queue("A")
	changedA := fileInput("A")
	changedA.Attachments[0].Content = []byte("other-A")
	require.ErrorIs(t, a.QueueFlowMessages(ctx, root, []FlowSteeringMessage{changedA}), flowrun.ErrConflict)
	batch, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	args := map[string]any{}
	entry := flow.StepEntry{SessionID: child.ID, Iteration: 1}
	first, err := freezeFlowInbox(run.record.ID, entry, args, batch)
	require.NoError(t, err)
	require.Len(t, first.Attachments, 1)
	// The process dies after its delivery message commits but before its ack.
	_, err = a.Messages.Create(ctx, child.ID, message.CreateMessageParams{ID: first.MessageID, Role: message.User, Parts: message.AttachmentParts(first.Attachments...)})
	require.NoError(t, err)
	saved := persistedArgs(t, args)
	queue("B")
	batch, err = a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	recovered, err := freezeFlowInbox(run.record.ID, entry, saved, batch)
	require.NoError(t, err)
	require.Equal(t, first.MessageID, recovered.MessageID)
	require.Equal(t, first.Attachments, recovered.Attachments)
	// Inject failure after step storage: root copy and receipt must both roll back.
	_, err = database.Exec(`CREATE TRIGGER fail_root BEFORE INSERT ON messages WHEN NEW.session_id='` + root + `' BEGIN SELECT RAISE(ABORT,'injected root failure'); END`)
	require.NoError(t, err)
	require.Error(t, a.ackStoredInbox(ctx, run, saved))
	pending, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	roots, err := a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Empty(t, roots)
	events, err := a.ReplayFlowEvents(ctx, root, "", 100)
	require.NoError(t, err)
	require.Empty(t, events)
	_, err = database.Exec(`DROP TRIGGER fail_root`)
	require.NoError(t, err)
	require.NoError(t, a.ackStoredInbox(ctx, run, saved))
	require.NoError(t, a.ackStoredInbox(ctx, run, saved))
	roots, err = a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Len(t, roots, 1)
	require.True(t, flowInputPartsEqual(roots[0].Parts, flowInputParts(fileInput("A"))))
	events, err = a.ReplayFlowEvents(ctx, root, "", 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
	raw, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "attachments")
	require.NotContains(t, string(raw), "content")
	require.Equal(t, message.AttachmentDigest(fileInput("A").Attachments), events[0].Messages[0].AttachmentDigest)
	pending, err = a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	afterAck, err := freezeFlowInbox(run.record.ID, entry, saved, pending)
	require.NoError(t, err)
	require.Equal(t, first.MessageID, afterAck.MessageID)
	require.Empty(t, afterAck.Attachments)
	// A cycle/fallback iteration selects B, rather than carrying A's frozen group.
	next, err := freezeFlowInbox(run.record.ID, flow.StepEntry{SessionID: child.ID, Iteration: 2}, saved, pending)
	require.NoError(t, err)
	require.NotEqual(t, first.MessageID, next.MessageID)
	require.Equal(t, fileInput("B").Attachments, next.Attachments)
	require.NoError(t, a.ackStoredInbox(ctx, run, saved))
	roots, err = a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Len(t, roots, 2)
}

func TestStoredTargetedFilesCommitStepRootReceiptAndMetadataTogether(t *testing.T) {
	a, run, ctx, database := inputRun(t)
	root := run.record.ConversationID
	child, err := a.Sessions.CreateFlowSession(ctx, "target-step", root, "target")
	require.NoError(t, err)
	input := fileInput("answer")
	input.Text = "The user sent these files with their answer."
	input.FollowUp = true
	input.TargetSessionID = child.ID
	payload, err := json.Marshal(input)
	require.NoError(t, err)
	_, _, err = a.FlowRuns.QueueInbox(ctx, run.record.ID, input.ID, payload)
	require.NoError(t, err)
	_, err = database.Exec(`CREATE TRIGGER fail_step BEFORE INSERT ON messages WHEN NEW.session_id='` + child.ID + `' BEGIN SELECT RAISE(ABORT,'injected step failure'); END`)
	require.NoError(t, err)
	_, err = a.drainStoredInteraction(ctx, run, child.ID)
	require.Error(t, err)
	roots, err := a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Empty(t, roots)
	pending, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	_, err = database.Exec(`DROP TRIGGER fail_step`)
	require.NoError(t, err)
	delivered, err := a.drainStoredInteraction(ctx, run, child.ID)
	require.NoError(t, err)
	require.Len(t, delivered, 1)
	require.True(t, flowInputPartsEqual(delivered[0].Parts, flowInputParts(input)))
	roots, err = a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Len(t, roots, 1)
	require.True(t, flowInputPartsEqual(roots[0].Parts, delivered[0].Parts))
	again, err := a.drainStoredInteraction(ctx, run, child.ID)
	require.NoError(t, err)
	require.Empty(t, again)
	events, err := a.ReplayFlowEvents(ctx, root, "", 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Empty(t, events[0].Messages[0].Attachments)
	// Root replay compares all parts, not the first file-name text to empty input.
	_, _, err = a.FlowRuns.QueueInbox(ctx, run.record.ID, "retry-copy", payload)
	require.NoError(t, err)
	_, err = a.drainStoredInteraction(ctx, run, child.ID)
	require.NoError(t, err)
	roots, err = a.Messages.List(ctx, root)
	require.NoError(t, err)
	require.Len(t, roots, 1)
	input.Attachments[0].Content = []byte("changed")
	changed, _ := json.Marshal(input)
	_, _, err = a.FlowRuns.QueueInbox(ctx, run.record.ID, "conflict-copy", changed)
	require.NoError(t, err)
	_, err = a.drainStoredInteraction(ctx, run, child.ID)
	require.ErrorIs(t, err, flowrun.ErrConflict)
}

func TestStoredFilesKeepAddressedAndNoVisibleTargets(t *testing.T) {
	a, run, ctx, _ := inputRun(t)
	root := run.record.ConversationID
	for _, id := range []string{"Q1", "Q2"} {
		_, err := a.FlowRuns.PutQuestion(ctx, run.lease, flowrun.Question{ID: id, RequestID: id + "-request", SessionID: id + "-step", StepID: id, Descriptor: json.RawMessage(`{}`)})
		require.NoError(t, err)
	}
	input := fileInput("request-files")
	input.AddressedRequestID = "Q1-request"
	require.NoError(t, a.QueueFlowMessages(question.WithSteeringQuestion(ctx, "Q2-request"), root, []FlowSteeringMessage{input}))
	q1, err := a.FlowRuns.GetQuestion(ctx, run.record.ID, "Q1")
	require.NoError(t, err)
	require.Equal(t, "interrupted", q1.Status)
	q2, err := a.FlowRuns.GetQuestion(ctx, run.record.ID, "Q2")
	require.NoError(t, err)
	require.Equal(t, "pending", q2.Status)
	require.NoError(t, a.QueueFlowMessages(ctx, root, []FlowSteeringMessage{input}))
	input.Attachments[0].Content = []byte("new-files")
	require.ErrorIs(t, a.QueueFlowMessages(ctx, root, []FlowSteeringMessage{input}), flowrun.ErrQuestionNotPending)
	require.NoError(t, a.QueueFlowMessages(question.WithSteeringQuestion(ctx, ""), root, []FlowSteeringMessage{fileInput("no-visible")}))
	_, claimed, err := a.FlowRuns.TargetInbox(ctx, run.lease, "Q2", "unanswered")
	require.NoError(t, err)
	require.Empty(t, claimed)
	batch, err := a.FlowRuns.PeekInbox(ctx, run.record.ID)
	require.NoError(t, err)
	require.Len(t, batch, 2)
	var addressed, hidden FlowSteeringMessage
	require.NoError(t, json.Unmarshal(batch[0].Payload, &addressed))
	require.Equal(t, "Q1-step", addressed.TargetSessionID)
	require.NoError(t, json.Unmarshal(batch[1].Payload, &hidden))
	require.True(t, hidden.NoQuestionRetarget)
	require.Empty(t, hidden.TargetSessionID)
}

func TestStoredLegacyInputPayloadStillDecodes(t *testing.T) {
	var input FlowSteeringMessage
	require.NoError(t, json.Unmarshal([]byte(`{"id":"old","text":"direction"}`), &input))
	require.Empty(t, input.Attachments)
	require.False(t, input.FollowUp)
	require.Equal(t, []message.ContentPart{message.TextContent{Text: "direction"}}, flowInputParts(input))
}
