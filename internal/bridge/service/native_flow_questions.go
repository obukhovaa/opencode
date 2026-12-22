package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/question"
)

// routeRequestQuestionReply consumes exact native callback identities even once
// their flow completed. A stale callback must never turn into an ordinary prompt
// or select the same label in a later question.
func (s *Service) routeRequestQuestionReply(ctx context.Context, conversation string, in bridge.Inbound) bool {
	tokens := strings.Split(in.Text, ",")
	// File captions are typed input, even when they resemble a button value.
	encoded := len(in.Attachments) == 0 && len(tokens) > 0 && bridge.IsFlowQuestionValue(strings.TrimSpace(tokens[0]))
	requestID := in.QuestionRequestID
	if !encoded && requestID == "" {
		return false
	}
	defer func() { in.ReleaseAttachments() }()
	indices := []int{}
	if encoded {
		for _, token := range tokens {
			id, index, err := bridge.DecodeFlowQuestionValue(strings.TrimSpace(token))
			if err != nil || requestID != "" && requestID != id {
				return true
			}
			requestID = id
			indices = append(indices, index)
		}
	}
	if s.app == nil || s.app.Questions == nil || s.questionRouter == nil {
		return true
	}
	followUp := inboundFollowUp(in)
	if s.app.FlowRuns != nil {
		record, err := s.app.FlowRuns.FindQuestionByRequest(ctx, requestID)
		if err != nil && !errors.Is(err, flowrun.ErrNotFound) && followUp != nil {
			// A lookup failure cannot establish that a local-only reply is safe.
			s.rejectAcceptedInput(ctx, conversation, in)
			return true
		}
		if err == nil {
			input := questionReplyInput{FollowUp: followUp, AttachmentDigest: followUpDigest(followUp), SessionID: record.SessionID, ConversationID: conversation, Peer: &in.Peer, JobID: s.RemoteJobID()}
			if encoded {
				var descriptor question.DurableDescriptor
				if json.Unmarshal(record.Descriptor, &descriptor) != nil || len(descriptor.Questions) != 1 {
					return true
				}
				labels := []string{}
				for _, index := range indices {
					if index >= len(descriptor.Questions[0].Options) {
						return true
					}
					labels = append(labels, descriptor.Questions[0].Options[index].Label)
				}
				input.Answers = [][]string{labels}
			} else {
				input.Text = &in.Text
			}
			handled, replayed, refusal := s.durableFlowReply(ctx, requestID, input)
			if refusal == "question_store_unavailable" && followUp != nil {
				s.rejectAcceptedInput(ctx, conversation, in)
			} else if !handled || refusal != "" {
				s.replyToPeer(ctx, in.Peer, staleQuestionAnswer(), true, conversation)
			} else if !replayed && in.Source == bridge.InboundSourceModal {
				s.replyToPeer(ctx, in.Peer, answerRecorded(), true, conversation)
			}
			return true
		}
	}
	if encoded {
		return true
	}
	// Let replyRequest check the scoped settled receipt before its live guard.
	input := questionReplyInput{SessionID: conversation, Text: &in.Text, FollowUp: followUp, AttachmentDigest: followUpDigest(followUp)}
	replay, refusal := s.questionRouter.replyRequest(requestID, input)
	if refusal == "question_store_unavailable" {
		s.rejectAcceptedInput(ctx, conversation, in)
	} else if refusal != "" {
		s.replyToPeer(ctx, in.Peer, staleQuestionAnswer(), true, conversation)
	} else if !replay {
		in.AttachmentReservation = nil
	}
	return true
}
