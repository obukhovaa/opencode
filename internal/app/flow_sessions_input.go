package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/opencode-ai/opencode/internal/flow"
	"github.com/opencode-ai/opencode/internal/flowrun"
	"github.com/opencode-ai/opencode/internal/message"
)

type flowInboxGroup struct {
	SessionID string   `json:"sessionId"`
	Iteration int      `json:"iteration"`
	IDs       []string `json:"ids"`
}

func readFlowInboxGroup(args map[string]any) (flowInboxGroup, error) {
	var group flowInboxGroup
	if value, ok := args["_flow_inbox_group"]; ok {
		data, err := json.Marshal(value)
		if err != nil {
			return group, err
		}
		if err := json.Unmarshal(data, &group); err != nil {
			return group, err
		}
	}
	return group, nil
}
func flowGroupDeliveryID(runID string, group flowInboxGroup) string {
	return "steer-" + flowInputKey(runID+"\x00"+group.SessionID+"\x00"+strings.Join(group.IDs, "\x00"))
}

// freezeFlowInbox preserves a persisted selection of inbox items.
// New rows cannot join an execution that may already have stored its input.
func freezeFlowInbox(runID string, entry flow.StepEntry, args map[string]any, batch []flowrun.Inbox) (flow.StepDelivery, error) {
	group, err := readFlowInboxGroup(args)
	if err != nil {
		return flow.StepDelivery{}, err
	}
	if entry.SessionID == "" {
		return flow.StepDelivery{}, fmt.Errorf("missing step entry identity")
	}
	recoverGroup := group.SessionID == entry.SessionID && group.Iteration == entry.Iteration
	pending := make(map[string]FlowSteeringMessage, len(batch))
	var texts []string
	if !recoverGroup {
		group = flowInboxGroup{SessionID: entry.SessionID, Iteration: entry.Iteration}
	}
	for _, row := range batch {
		var input FlowSteeringMessage
		if err := json.Unmarshal(row.Payload, &input); err != nil {
			return flow.StepDelivery{}, err
		}
		pending[row.ID] = input
		if !recoverGroup && input.TargetSessionID == "" && !input.FollowUp {
			group.IDs = append(group.IDs, row.ID)
			texts = append(texts, input.Text)
		}
	}
	if !recoverGroup {
		args["user_steering"] = strings.Join(texts, "\n\n")
	}
	if len(group.IDs) > 0 {
		args["_flow_inbox_group"] = group
	} else {
		delete(args, "_flow_inbox_group")
	}
	delete(args, "_flow_inbox_ids")
	var delivery flow.StepDelivery
	if len(group.IDs) > 0 {
		delivery.MessageID = flowGroupDeliveryID(runID, group)
		for _, id := range group.IDs {
			delivery.Attachments = append(delivery.Attachments, pending[id].Attachments...)
		}
	}
	return delivery, nil
}

func flowInputParts(input FlowSteeringMessage) []message.ContentPart {
	var parts []message.ContentPart
	if input.Text != "" {
		parts = append(parts, message.TextContent{Text: input.Text})
	}
	return append(parts, message.AttachmentParts(input.Attachments...)...)
}
func flowInputPartsEqual(a, b []message.ContentPart) bool {
	// Message persistence appends a terminal Finish, which is not input content.
	if len(a) > 0 {
		if _, ok := a[len(a)-1].(message.Finish); ok {
			a = a[:len(a)-1]
		}
	}
	if len(b) > 0 {
		if _, ok := b[len(b)-1].(message.Finish); ok {
			b = b[:len(b)-1]
		}
	}
	if len(a) != len(b) {
		return false
	}
	for i, part := range a {
		switch old := part.(type) {
		case message.TextContent:
			next, ok := b[i].(message.TextContent)
			if !ok || old.Text != next.Text {
				return false
			}
		case message.BinaryContent:
			next, ok := b[i].(message.BinaryContent)
			if !ok || old.Name != next.Name || old.MIMEType != next.MIMEType || sha256.Sum256(old.Data) != sha256.Sum256(next.Data) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
func flowMessageMetadata(inputs []FlowSteeringMessage) []FlowSteeringMessage {
	result := make([]FlowSteeringMessage, len(inputs))
	for i, input := range inputs {
		result[i] = input
		if len(input.Attachments) > 0 {
			result[i].AttachmentDigest = message.AttachmentDigest(input.Attachments)
		}
		result[i].Attachments = nil
	}
	return result
}

func flowInputKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
