package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/store"
)

func fileInbound(id string) bridge.Inbound {
	return bridge.Inbound{Peer: bridge.PeerRef{Channel: "external", Identity: "test", PeerID: "peer"}, MessageID: id, Text: "caption", Attachments: []bridge.Attachment{{FileName: "a.pdf", MimeType: "application/pdf", Content: []byte("pdf")}}}
}

func fileWire(in bridge.Inbound) bridge.Inbound {
	if in.MessageID != "" && in.QuestionRequestID == "" {
		in.Messages = []bridge.InboundMessage{{ID: in.MessageID, Text: in.Text, Attachments: in.Attachments}}
		in.Text = ""
		in.Attachments = nil
	}
	return in
}

func TestAttachmentReceiptCapacityHonorsFirstRetry(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	send := func(in bridge.Inbound) int {
		b, e := json.Marshal(fileWire(in))
		require.NoError(t, e)
		w := httptest.NewRecorder()
		s.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(b)))
		return w.Code
	}
	for i := 0; i < 256; i++ {
		require.Equal(t, 202, send(fileInbound(fmt.Sprint(i))))
		got := <-s.inboundCh
		got.ReleaseAttachments()
	}
	require.Equal(t, 429, send(fileInbound("overflow")))
	require.Equal(t, 202, send(fileInbound("0")))
	require.Empty(t, s.inboundCh)
	require.Len(t, s.attachmentReceipts, 256)
	for k, v := range s.attachmentReceipts {
		v.at = time.Now().Add(-inboundReplayWindow)
		s.attachmentReceipts[k] = v
		break
	}
	require.Equal(t, 202, send(fileInbound("overflow")))
	got := <-s.inboundCh
	got.ReleaseAttachments()
}
func TestAttachmentReceiptConcurrentAdmissionAndFailure(t *testing.T) {
	s := &Service{}
	var wg sync.WaitGroup
	for i := 0; i < 512; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := fileInbound(fmt.Sprint(i))
			s.admitAttachment(context.Background(), &in)
		}(i)
	}
	wg.Wait()
	require.Len(t, s.attachmentReceipts, 256)
	s = &Service{}
	a := fileInbound("one")
	replay, full := s.admitAttachment(context.Background(), &a)
	require.False(t, replay)
	require.False(t, full)
	a.AttachmentAccepted()
	b := fileInbound("one")
	replay, _ = s.admitAttachment(context.Background(), &b)
	require.True(t, replay)
	a.AttachmentFailed()
	replay, _ = s.admitAttachment(context.Background(), &b)
	require.False(t, replay)
	b.AttachmentAccepted()
	c := fileInbound("one")
	c.Attachments[0].Content = []byte("other")
	replay, _ = s.admitAttachment(context.Background(), &c)
	require.False(t, replay)
	// An older failed attempt cannot delete the replacement receipt.
	b.AttachmentFailed()
	require.Len(t, s.attachmentReceipts, 1)
}
func TestAttachmentReceiptBindingGenerationAndExplicitQuestion(t *testing.T) {
	s := &Service{}
	in := fileInbound("")
	a := in
	r, _ := s.admitAttachment(context.Background(), &a)
	require.False(t, r)
	a.AttachmentAccepted()
	b := in
	r, _ = s.admitAttachment(context.Background(), &b)
	require.True(t, r)
	s.advanceBindingGeneration(in.Peer)
	b = in
	r, _ = s.admitAttachment(context.Background(), &b)
	require.False(t, r)
	b.QuestionRequestID = "q"
	b.AttachmentReceiptID = ""
	r, _ = s.admitAttachment(context.Background(), &b)
	require.False(t, r)
	require.Empty(t, b.AttachmentReceiptID)
}
func TestAttachmentReservationReleaseExactlyOnce(t *testing.T) {
	s := &Service{}
	files := []bridge.Attachment{{Content: make([]byte, 32<<20)}}
	var held []*attachmentReservation
	for i := 0; i < 4; i++ {
		r, ok := s.reserveAttachments(files)
		require.True(t, ok)
		held = append(held, r)
	}
	_, ok := s.reserveAttachments(files)
	require.False(t, ok)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); held[0].Release() }()
	}
	wg.Wait()
	require.EqualValues(t, 96<<20, s.attachmentBytes.Load())
	r, ok := s.reserveAttachments(files)
	require.True(t, ok)
	r.Release()
	for _, r := range held {
		r.Release()
	}
	require.Zero(t, s.attachmentBytes.Load())
}

func TestAttachmentReceiptLaterQuestionException(t *testing.T) {
	for _, tc := range []struct {
		name, id, text string
		answered       bool
		replay         bool
	}{
		{"answered no-id text", "", "Approve", true, false}, {"first was not answer", "", "Approve", false, true}, {"files only", "", "", true, true}, {"explicit id", "same-id", "Approve", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r, _, _ := newInboxTestService(t, false)
			in := fileInbound(tc.id)
			in.Peer = extPeer
			in.Text = tc.text
			replay, _ := s.admitAttachment(context.Background(), &in)
			require.False(t, replay)
			in.AttachmentAccepted()
			if tc.answered {
				in.AttachmentAnswered("q1")
			}
			r.mu.Lock()
			r.pending["S1"] = &pendingQuestion{requestID: "q2", askedAt: time.Now().Add(time.Millisecond)}
			r.mu.Unlock()
			retry := fileInbound(tc.id)
			retry.Peer = extPeer
			retry.Text = tc.text
			replay, _ = s.admitAttachment(context.Background(), &retry)
			require.Equal(t, tc.replay, replay)
			if tc.id != "" {
				retry.MessageID = "new-id"
				replay, _ = s.admitAttachment(context.Background(), &retry)
				require.False(t, replay)
			}
		})
	}
}
func TestAttachmentReservationHTTPRefusalsRelease(t *testing.T) {
	for _, mode := range []string{"unowned", "cancelled", "full"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := newOrchestratorForTest(t)
			in := fileInbound("id")
			body, e := json.Marshal(fileWire(in))
			require.NoError(t, e)
			request := httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(body))
			s.inboundCh = make(chan bridge.Inbound)
			if mode == "unowned" {
				s.poolMode = true
			}
			if mode == "cancelled" {
				ctx, cancel := context.WithCancel(request.Context())
				cancel()
				request = request.WithContext(ctx)
			}
			s.handleInbound(httptest.NewRecorder(), request)
			require.Zero(t, s.attachmentBytes.Load())
			require.Empty(t, s.attachmentReceipts)
		})
	}
}

type blockedOwnershipStore struct {
	store.Store
	entered, release chan struct{}
	calls            atomic.Int32
}

func (s *blockedOwnershipStore) GetBinding(ctx context.Context, p, c, i, id string) (store.Binding, error) {
	if s.calls.Add(1) == 1 {
		close(s.entered)
		<-s.release
		return store.Binding{}, errors.New("fixture ownership failure")
	}
	return store.Binding{}, store.ErrNotFound
}

// Done is evaluated when the duplicate reaches the provisional-receipt select.
// This observes the existing context boundary without a production test hook.
type receiptWaitContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *receiptWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestAttachmentProvisionalReceiptNeverAcknowledgesFailedAdmission(t *testing.T) {
	s, _ := newOrchestratorForTest(t)
	s.poolMode = true
	blocked := &blockedOwnershipStore{Store: s.store, entered: make(chan struct{}), release: make(chan struct{})}
	s.store = blocked
	body, e := json.Marshal(fileWire(fileInbound("same")))
	require.NoError(t, e)
	send := func(ctx context.Context, done chan int) {
		w := httptest.NewRecorder()
		s.handleInbound(w, httptest.NewRequest("POST", "/router/inbound", bytes.NewReader(body)).WithContext(ctx))
		done <- w.Code
	}
	first, second := make(chan int, 1), make(chan int, 1)
	go send(context.Background(), first)
	<-blocked.entered
	waiting := &receiptWaitContext{Context: context.Background(), entered: make(chan struct{})}
	go send(waiting, second)
	select {
	case <-waiting.entered:
	case <-time.After(time.Second):
		t.Fatal("duplicate did not reach provisional receipt wait")
	}
	select {
	case code := <-second:
		t.Fatalf("provisional receipt answered before ownership outcome: %d", code)
	default:
	}
	close(blocked.release)
	require.Equal(t, 500, <-first)
	require.Equal(t, 409, <-second)
	require.Empty(t, s.inboundCh)
	require.Empty(t, s.attachmentReceipts)
	require.Zero(t, s.attachmentBytes.Load())
}
