package agent

import (
	"context"
	"strings"

	"github.com/opencode-ai/opencode/internal/langfuse"
	"github.com/opencode-ai/opencode/internal/message"
)

// ensureMediaTelemetry runs after the trace and user message exist, and after
// inbox drains, before a provider call. Both slices are read-only borrowed
// inputs: history is what the model will receive; traceInputs is only this
// turn's input (nil preserves the existing trace input).
func (a *agent) ensureMediaTelemetry(ctx context.Context, history, traceInputs []message.Message) {
	agentID := telemetryAgentID(ctx, string(a.AgentID()))
	if !langfuse.ShouldUploadMedia(agentID) {
		return
	}
	var attachments []langfuse.MediaAttachment
	for _, msg := range history {
		for _, part := range msg.Parts {
			if b, ok := part.(message.BinaryContent); ok {
				attachments = append(attachments, langfuse.MediaAttachment{MIMEType: b.MIMEType, Data: b.Data})
			}
		}
	}
	langfuse.EnsureMedia(ctx, agentID, attachments)
	if len(traceInputs) == 0 || !langfuse.ShouldLogGenerationInput(agentID) {
		return
	}
	langfuse.SetTraceInput(ctx, mediaTraceInput(agentID, traceInputs))
}

// Rendering never writes tokens into message history or a provider request.
func mediaTraceInput(agentID string, inputs []message.Message) string {
	var lines []string
	for _, msg := range inputs {
		for _, part := range msg.Parts {
			switch p := part.(type) {
			case message.TextContent:
				if p.Text != "" {
					lines = append(lines, p.Text)
				}
			case message.BinaryContent:
				lines = append(lines, langfuse.MediaReference(agentID, p.Name, p.MIMEType, p.Data))
			}
		}
	}
	return strings.Join(lines, "\n")
}
