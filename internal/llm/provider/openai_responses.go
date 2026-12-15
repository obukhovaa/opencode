package provider

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/message"
)

// Direct GPT-6 models require Responses to combine reasoning with function
// tools. Keep tool results on that API even if tools are hidden on the last turn.
func (o *openaiClient) needsResponses(p openai.ChatCompletionNewParams) bool {
	m := o.providerOptions.model
	if m.Provider != models.ProviderOpenAI || o.options.useBedrock || (m.ID != models.GPT63Astra && m.ID != models.GPT62Sol) {
		return false
	}
	if len(p.Tools) > 0 {
		return true
	}
	for _, m := range p.Messages {
		if m.OfTool != nil || (m.OfAssistant != nil && len(m.OfAssistant.ToolCalls) > 0) {
			return true
		}
	}
	return false
}

// Reuse the filtered tools and normalized attachments from the chat converter.
// Send history explicitly so resumed runs need no server-side conversation.
func responseParams(p openai.ChatCompletionNewParams) responses.ResponseNewParams {
	params := responses.ResponseNewParams{
		Model: p.Model, Store: openai.Bool(false), MaxOutputTokens: p.MaxCompletionTokens,
		Metadata: p.Metadata, Reasoning: shared.ReasoningParam{Effort: p.ReasoningEffort},
	}
	for _, tool := range p.Tools {
		fn := tool.Function
		t := responses.ToolParamOfFunction(fn.Name, fn.Parameters, false)
		t.OfFunction.Description = fn.Description
		params.Tools = append(params.Tools, t)
	}
	var input responses.ResponseInputParam
	for _, m := range p.Messages {
		switch {
		case m.OfSystem != nil:
			params.Instructions = m.OfSystem.Content.OfString
		case m.OfUser != nil:
			var parts responses.ResponseInputMessageContentListParam
			for _, part := range m.OfUser.Content.OfArrayOfContentParts {
				switch {
				case part.OfText != nil:
					parts = append(parts, responses.ResponseInputContentParamOfInputText(part.OfText.Text))
				case part.OfImageURL != nil:
					image := responses.ResponseInputContentParamOfInputImage("auto")
					image.OfInputImage.ImageURL = openai.String(part.OfImageURL.ImageURL.URL)
					parts = append(parts, image)
				case part.OfFile != nil:
					file := part.OfFile.File
					parts = append(parts, responses.ResponseInputContentUnionParam{OfInputFile: &responses.ResponseInputFileParam{
						FileData: file.FileData, Filename: file.Filename,
					}})
				}
			}
			input = append(input, responses.ResponseInputItemParamOfMessage(parts, "user"))
		case m.OfAssistant != nil:
			if text := m.OfAssistant.Content.OfString.Value; text != "" {
				input = append(input, responses.ResponseInputItemParamOfMessage(text, "assistant"))
			}
			for _, call := range m.OfAssistant.ToolCalls {
				input = append(input, responses.ResponseInputItemParamOfFunctionCall(call.Function.Arguments, call.ID, call.Function.Name))
			}
		case m.OfTool != nil:
			input = append(input, responses.ResponseInputItemParamOfFunctionCallOutput(m.OfTool.ToolCallID, m.OfTool.Content.OfString.Value))
		}
	}
	params.Input.OfInputItemList = input
	return params
}

func completedResponse(r *responses.Response) (*ProviderResponse, error) {
	if r.Status != "completed" && r.Status != "incomplete" {
		return nil, fmt.Errorf("OpenAI response %s: %s", r.Status, r.Error.Message)
	}
	usage := r.Usage
	cached := usage.InputTokensDetails.CachedTokens
	result := &ProviderResponse{
		FinishReason: message.FinishReasonEndTurn,
		Usage: TokenUsage{
			InputTokens: usage.InputTokens - cached, CacheReadTokens: cached,
			OutputTokens: usage.OutputTokens, ThinkingTokens: usage.OutputTokensDetails.ReasoningTokens,
		},
	}
	for _, item := range r.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				result.Content += part.Text + part.Refusal
			}
		case "function_call":
			if r.Status == "incomplete" {
				continue
			}
			args := item.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			result.ToolCalls = append(result.ToolCalls, message.ToolCall{
				ID: item.CallID, Name: item.Name, Input: args, Finished: true, Type: "function",
			})
			result.FinishReason = message.FinishReasonToolUse
		}
	}
	if r.Status == "incomplete" {
		if r.IncompleteDetails.Reason != "max_output_tokens" {
			return nil, fmt.Errorf("OpenAI response incomplete: %s", r.IncompleteDetails.Reason)
		}
		result.FinishReason = message.FinishReasonMaxTokens
	}
	return result, nil
}

func (o *openaiClient) streamResponses(ctx context.Context, params responses.ResponseNewParams, events chan<- ProviderEvent) (bool, error) {
	stream := o.client.Responses.NewStreaming(ctx, params)
	reader := newStreamReader(ctx, func() (responses.ResponseStreamEventUnion, bool) {
		ok := stream.Next()
		return stream.Current(), ok
	}, func() { stream.Close() })
	defer reader.Close()
	emitted := false
	for {
		event, ok, err := reader.Recv()
		if err != nil {
			return emitted, err
		}
		if !ok {
			if err := stream.Err(); err != nil {
				return emitted, err
			}
			return emitted, io.ErrUnexpectedEOF
		}
		switch event.Type {
		case "response.output_text.delta", "response.refusal.delta":
			if text := event.Delta.OfString; text != "" {
				emitted = true
				events <- ProviderEvent{Type: EventContentDelta, Content: text}
			}
		case "error":
			return emitted, fmt.Errorf("OpenAI stream error: %s", event.Message)
		case "response.completed", "response.incomplete", "response.failed":
			result, err := completedResponse(&event.Response)
			if err != nil {
				return emitted, err
			}
			if !emitted && result.Content != "" {
				events <- ProviderEvent{Type: EventContentDelta, Content: result.Content}
			}
			events <- ProviderEvent{Type: EventComplete, Response: result}
			return true, nil
		}
	}
}
