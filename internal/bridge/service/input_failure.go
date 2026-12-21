package service

import (
	"context"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/logging"
)

const inputFailureCopy = "Something went wrong. Piano has been alerted."

func (s *Service) rejectAcceptedInput(ctx context.Context, conversation string, in bridge.Inbound) {
	if in.AttachmentFailed != nil {
		in.AttachmentFailed()
	}
	in.ReleaseAttachments()
	ids := []string{}
	if in.MessageID != "" {
		ids = append(ids, in.MessageID)
	}
	for _, m := range in.Messages {
		ids = append(ids, m.ID)
	}
	types := make([]string, 0, len(in.Attachments))
	sizes := make([]int, 0, len(in.Attachments))
	for _, a := range in.Attachments {
		types = append(types, safeMediaType(a.MimeType))
		sizes = append(sizes, len(a.Content))
	}
	logging.Warn("bridge: accepted input rejected", "status", "rejected", "reason", "flow_input_rejected", "conversation", conversation, "messageIds", ids, "fileCount", len(in.Attachments), "mediaTypes", types, "sizes", sizes)
	if notifier, ok := s.Adapter(in.Peer.Channel, in.Peer.Identity).(bridge.InputFailureNotifier); ok {
		_ = notifier.SendUndelivered(bridge.ContextWithSessionID(ctx, conversation), in.Peer, ids)
	} else {
		s.replyToPeer(ctx, in.Peer, inputFailureCopy, false, conversation)
	}
}
func safeMediaType(v string) string {
	switch v {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "application/pdf", "text/csv":
		return v
	default:
		return "other"
	}
}
