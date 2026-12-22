package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/opencode-ai/opencode/internal/bridge"
)

const inboundReplayWindow = 5 * time.Minute
const inboundReceiptCap = 256

type attachmentReceipt struct {
	accepted         bool
	failed           bool
	complete         chan struct{}
	id               string
	digest           string
	at               time.Time
	answeredQuestion string
}

func digestIdentity(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func receiptPeer(p bridge.PeerRef) string {
	return digestIdentity([]string{p.Channel, p.Identity, p.PeerID})
}

// Receipt admission reserves capacity before enqueue. Receipts never own bytes.
func (s *Service) admitAttachment(ctx context.Context, in *bridge.Inbound) (replay, full bool) {
	if len(in.Attachments) == 0 || in.QuestionRequestID != "" {
		return false, false
	}
	d := followUpDigest(inboundFollowUp(*in))
	content := digestIdentity([]string{in.Text, d})
	peer := receiptPeer(in.Peer)
	pending := ""
	var pendingAt time.Time
	if in.MessageID == "" && strings.TrimSpace(in.Text) != "" && s.store != nil && s.questionRouter != nil {
		if b, e := s.store.GetBinding(ctx, s.projectID, in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID); e == nil {
			s.questionRouter.mu.Lock()
			if p := s.questionRouter.pending[b.SessionID]; p != nil {
				pending = p.requestID
				pendingAt = p.askedAt
			}
			if p := s.questionRouter.flowVisible[b.SessionID]; p != "" {
				pending = p
				for _, q := range s.questionRouter.pending {
					if q.requestID == p {
						pendingAt = q.askedAt
					}
				}
			}
			s.questionRouter.mu.Unlock()
		}
	}
	for {
		s.receiptMu.Lock()
		if s.attachmentReceipts == nil {
			s.attachmentReceipts = map[string]*attachmentReceipt{}
		}
		key := digestIdentity([]any{peer, in.MessageID})
		if in.MessageID == "" {
			key = digestIdentity([]any{peer, s.bindingGenerations[peer], content})
		}
		now := time.Now()
		for k, r := range s.attachmentReceipts {
			if r.accepted && now.Sub(r.at) >= inboundReplayWindow {
				delete(s.attachmentReceipts, k)
			}
		}
		previous := s.attachmentReceipts[key]
		if r := previous; r != nil {
			if !r.accepted {
				s.receiptMu.Unlock()
				select {
				case <-r.complete:
					continue
				case <-ctx.Done():
					return false, true
				}
			}

			if r.digest == content && !(in.MessageID == "" && pending != "" && r.answeredQuestion != "" && pending != r.answeredQuestion && pendingAt.After(r.at)) {
				s.receiptMu.Unlock()
				return true, false
			}
		} else if len(s.attachmentReceipts) >= inboundReceiptCap {
			s.receiptMu.Unlock()
			return false, true
		}
		r := &attachmentReceipt{id: uuid.NewString(), digest: content, at: now, complete: make(chan struct{})}
		s.attachmentReceipts[key] = r
		in.AttachmentReceiptID = r.id
		in.AttachmentFailed = func() {
			s.receiptMu.Lock()
			defer s.receiptMu.Unlock()
			r.failed = true
			if s.attachmentReceipts[key] != r {
				return
			}
			// Rolling back a provisional replacement must not evict an
			// earlier accepted upload whose sender may retry a lost 202.
			if previous != nil && !previous.failed && time.Since(previous.at) < inboundReplayWindow {
				s.attachmentReceipts[key] = previous
			} else {
				delete(s.attachmentReceipts, key)
			}
			if !r.accepted {
				close(r.complete)
			}
		}
		in.AttachmentAccepted = func() {
			s.receiptMu.Lock()
			defer s.receiptMu.Unlock()
			if s.attachmentReceipts[key] == r && !r.accepted {
				r.accepted = true
				close(r.complete)
			}
		}
		in.AttachmentAnswered = func(id string) {
			s.receiptMu.Lock()
			defer s.receiptMu.Unlock()
			r.answeredQuestion = id
		}
		s.receiptMu.Unlock()
		return false, false
	}
}
func (s *Service) advanceBindingGeneration(peer bridge.PeerRef) {
	s.receiptMu.Lock()
	defer s.receiptMu.Unlock()
	if s.bindingGenerations == nil {
		s.bindingGenerations = map[string]uint64{}
	}
	s.bindingGenerations[receiptPeer(peer)]++
}
