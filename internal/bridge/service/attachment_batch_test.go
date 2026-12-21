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

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/stretchr/testify/require"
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

var _ = app.FlowSteeringMessage{}
