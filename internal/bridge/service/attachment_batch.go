package service

import (
	"context"
	"sort"
	"strings"

	"github.com/opencode-ai/opencode/internal/bridge"
)

// A group transfers ownership only; identity and receipts always remain per item.
type attachmentOwners []bridge.Inbound

func (owners attachmentOwners) Release() {
	for _, in := range owners {
		in.ReleaseAttachments()
	}
}

func batchItemInbound(parent bridge.Inbound, item bridge.InboundMessage) bridge.Inbound {
	if item.Input != nil {
		return *item.Input
	}
	in := parent
	in.Messages = nil
	in.Text, in.Attachments, in.MessageID = item.Text, item.Attachments, item.ID
	in.MessageIDs = []string{item.ID}
	in.AttachmentReservation = nil
	in.AttachmentAccepted, in.AttachmentFailed, in.AttachmentAnswered = nil, nil, nil
	return in
}

func attachmentContentDigest(in bridge.Inbound) string {
	return digestIdentity([]string{in.Text, followUpDigest(inboundFollowUp(in))})
}

func (s *Service) prepareAttachmentInput(ctx context.Context, in *bridge.Inbound) (replay, full bool) {
	if len(in.Messages) == 0 {
		replay, full = s.admitAttachment(ctx, in)
		if replay || full {
			return
		}
		reservation, ok := s.reserveAttachments(in.Attachments)
		if !ok {
			if in.AttachmentFailed != nil {
				in.AttachmentFailed()
			}
			return false, true
		}
		in.AttachmentReservation = reservation
		return false, false
	}
	in.BatchSize = len(in.Messages)
	if !batchHasAttachments(*in) {
		return false, false
	}
	children := make([]bridge.Inbound, len(in.Messages))
	order := make([]int, len(children))
	for i, m := range in.Messages {
		children[i] = batchItemInbound(*in, m)
		order[i] = i
	}
	// Acquire provisional per-item receipts in a stable order. Overlapping batches
	// cannot each hold one receipt while waiting for the other's earlier receipt.
	sort.SliceStable(order, func(i, j int) bool { return children[order[i]].MessageID < children[order[j]].MessageID })
	owners := attachmentOwners{}
	rollback := func() {
		for _, child := range owners {
			if child.AttachmentFailed != nil {
				child.AttachmentFailed()
			}
		}
		owners.Release()
	}
	prior := map[string]int{}
	for _, i := range order {
		child := &children[i]
		if len(child.Attachments) > 0 {
			if previous, ok := prior[child.MessageID]; ok {
				first := children[previous]
				if attachmentContentDigest(first) == attachmentContentDigest(*child) {
					in.Messages[i].Replay = true
					continue
				}
				// Same item id with changed content is not a replay. Share only the
				// provisional key's outcome, and let durable content conflict checks run.
				child.AttachmentReceiptID = first.AttachmentReceiptID
				child.AttachmentAccepted, child.AttachmentFailed = first.AttachmentAccepted, first.AttachmentFailed
			} else {
				repeated, saturated := s.admitAttachment(ctx, child)
				if saturated {
					rollback()
					return false, true
				}
				if repeated {
					in.Messages[i].Replay = true
					s.ackAttachmentReplay(ctx, *child)
					continue
				}
				prior[child.MessageID] = i
			}
		}
		reservation, ok := s.reserveAttachments(child.Attachments)
		if !ok {
			if child.AttachmentFailed != nil {
				child.AttachmentFailed()
			}
			rollback()
			return false, true
		}
		child.AttachmentReservation = reservation
		owners = append(owners, *child)
		in.Messages[i].Input = child
	}
	fresh := in.Messages[:0]
	for _, item := range in.Messages {
		if !item.Replay {
			fresh = append(fresh, item)
		}
	}
	clear(in.Messages[len(fresh):])
	in.Messages = fresh
	if len(fresh) == 0 {
		return true, false
	}
	in.AttachmentReservation = owners
	in.AttachmentAccepted = func() {
		for _, child := range owners {
			if child.AttachmentAccepted != nil {
				child.AttachmentAccepted()
			}
		}
	}
	in.AttachmentFailed = func() {
		for _, child := range owners {
			if child.AttachmentFailed != nil {
				child.AttachmentFailed()
			}
		}
	}
	if in.BatchSize == 1 && len(fresh[0].Attachments) > 0 {
		*in = *fresh[0].Input
		in.BatchSize = 1
	}
	return false, false
}

func (s *Service) ackAttachmentReplay(ctx context.Context, in bridge.Inbound) {
	if s.store == nil || !s.delivered.hasContent(in.Peer, in.MessageID, attachmentContentDigest(in)) {
		return
	}
	if binding, err := s.store.GetBinding(ctx, s.projectID, in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID); err == nil {
		s.sendDeliveryAcks(ctx, binding.SessionID, []string{in.MessageID})
	}
}

func (s *Service) attachmentDelivery(sessionID string, in bridge.Inbound) func() {
	return func() {
		if in.MessageID == "" {
			return
		}
		s.delivered.addDigest(s.RemoteJobID(), in.Peer, attachmentContentDigest(in), in.MessageID)
		ctx := s.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		s.sendDeliveryAcks(ctx, sessionID, []string{in.MessageID})
	}
}
func (s *Service) itemWasDelivered(in bridge.Inbound) bool {
	if len(in.Attachments) > 0 {
		return s.delivered.hasContent(in.Peer, in.MessageID, attachmentContentDigest(in))
	}
	return s.delivered.has(in.Peer, in.MessageID)
}

func batchHasAttachments(in bridge.Inbound) bool {
	for _, m := range in.Messages {
		if len(m.Attachments) > 0 {
			return true
		}
	}
	return false
}

// Preserve free-chat's one-turn batching while retaining each item's ordered
// text/file parts. The existing dispatcher owns the group until persistence.
func (s *Service) dispatchFileBatch(ctx context.Context, sessionID string, in bridge.Inbound) {
	defer func() { in.ReleaseAttachments() }()
	if s.questionRouter != nil && s.app != nil && s.app.Permissions != nil && s.app.Permissions.IsInteractiveSession(sessionID) {
		s.questionRouter.EnqueueBatch(ctx, sessionID, in)
		in.AttachmentReservation = nil
		return
	}
	if s.poolMode && !s.admittedSession(sessionID) {
		s.rejectAcceptedInput(ctx, sessionID, in)
		return
	}
	fresh := make([]bridge.InboundMessage, 0, len(in.Messages))
	var ids, repeats []string
	seen := map[string]bool{}
	for _, m := range in.Messages {
		child := batchItemInbound(in, m)
		key := m.ID
		if len(child.Attachments) > 0 {
			key += ":" + attachmentContentDigest(child)
		}
		if seen[key] {
			child.ReleaseAttachments()
			continue
		}
		seen[key] = true
		if s.itemWasDelivered(child) {
			repeats = append(repeats, m.ID)
			child.ReleaseAttachments()
			continue
		}
		fresh = append(fresh, m)
		ids = append(ids, m.ID)
	}
	s.sendDeliveryAcks(ctx, sessionID, repeats)
	if len(fresh) == 0 {
		return
	}
	in.Messages = fresh
	in.MessageIDs = ids
	texts := make([]string, 0, len(fresh))
	for _, m := range fresh {
		if m.Text != "" {
			texts = append(texts, m.Text)
		}
	}
	in.Text = strings.Join(texts, "\n\n")
	deliveryInput := in // Immutable capture: the caller transfers its reservation after enqueue.
	in.AttachmentDelivered = func() {
		for _, m := range fresh {
			child := batchItemInbound(deliveryInput, m)
			if len(child.Attachments) > 0 {
				s.delivered.addDigest(s.RemoteJobID(), child.Peer, attachmentContentDigest(child), m.ID)
			} else {
				s.delivered.add(s.RemoteJobID(), child.Peer, m.ID)
			}
		}
		s.sendDeliveryAcks(ctx, sessionID, ids)
	}
	disp := s.dispatcherFor(sessionID)
	disp.pushInbound(in)
	disp.preemptHeartbeat()
	in.AttachmentReservation = nil
}
