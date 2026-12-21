package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"cloud.google.com/go/auth"
	"github.com/google/uuid"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/message"
	"google.golang.org/genai"
)

type geminiOptions struct {
	disableCache bool
}

type GeminiOption func(*geminiOptions)

type geminiClient struct {
	providerOptions providerClientOptions
	options         geminiOptions
	client          *genai.Client
}

type GeminiClient ProviderClient

type tokenProvider struct {
	value string
}

func (p *tokenProvider) Token(context.Context) (*auth.Token, error) {
	return &auth.Token{Value: p.value}, nil
}

func newGeminiClient(opts providerClientOptions) GeminiClient {
	geminiOpts := geminiOptions{}
	for _, o := range opts.geminiOptions {
		o(&geminiOpts)
	}

	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{APIKey: opts.apiKey, Backend: genai.BackendGeminiAPI})
	if err != nil {
		logging.Error("Failed to create Gemini client", "error", err)
		return nil
	}

	return &geminiClient{
		providerOptions: opts,
		options:         geminiOpts,
		client:          client,
	}
}

func (g *geminiClient) convertMessages(messages []message.Message) []*genai.Content {
	var history []*genai.Content
	for i, msg := range messages {
		switch msg.Role {
		case message.User:
			var parts []*genai.Part
			hasText := false
			for _, part := range msg.Parts {
				if _, ok := part.(message.TextContent); ok {
					hasText = true
					break
				}
			}
			if !hasText {
				parts = append(parts, &genai.Part{Text: msg.Content().String()})
			}
			for _, part := range msg.Parts {
				switch v := part.(type) {
				case message.TextContent:
					parts = append(parts, &genai.Part{Text: v.Text})
				case message.BinaryContent:
					// Preserve D7 legacy wire parity; the IANA MIME correction is a separate change.
					imageFormat := strings.Split(v.MIMEType, "/")
					parts = append(parts, &genai.Part{InlineData: &genai.Blob{MIMEType: imageFormat[1], Data: v.Data}})
				}
			}
			history = append(history, &genai.Content{
				Parts: parts,
				Role:  "user",
			})
		case message.Assistant:
			var assistantParts []*genai.Part

			if strings.TrimSpace(msg.Content().String()) != "" {
				assistantParts = append(assistantParts, &genai.Part{Text: msg.Content().String()})
			}

			if len(msg.ToolCalls()) > 0 {
				for _, call := range msg.ToolCalls() {
					args, err := parseJsonToMap(call.Input)
					if err != nil {
						logging.Warn("Failed to parse tool call input, using empty args",
							"tool_call_id", call.ID,
							"tool_name", call.Name,
							"error", err,
						)
						args = map[string]any{}
					}
					part := &genai.Part{
						FunctionCall: &genai.FunctionCall{
							Name: call.Name,
							Args: args,
						},
					}
					// Preserve thought signature if present
					if call.ThoughtSignature != "" {
						part.ThoughtSignature = []byte(call.ThoughtSignature)
					}
					assistantParts = append(assistantParts, part)
				}
			}

			if len(assistantParts) == 0 {
				logging.Warn("Unexpected: assistant message with no content parts reached provider conversion",
					"message_index", i,
				)
				continue
			}
			history = append(history, &genai.Content{
				Role:  "model",
				Parts: assistantParts,
			})

		case message.Tool:
			for _, result := range msg.ToolResults() {
				response := map[string]any{"result": result.Content}
				parsed, err := parseJsonToMap(result.Content)
				if err == nil {
					response = parsed
				}

				var toolCall message.ToolCall
				for _, m := range messages {
					if m.Role == message.Assistant {
						for _, call := range m.ToolCalls() {
							if call.ID == result.ToolCallID {
								toolCall = call
								break
							}
						}
					}
				}

				history = append(history, &genai.Content{
					Parts: []*genai.Part{
						{
							FunctionResponse: &genai.FunctionResponse{
								Name:     toolCall.Name,
								Response: response,
							},
						},
					},
					Role: "user",
				})
			}
		}
	}

	return history
}

func (g *geminiClient) convertTools(ctx context.Context, allTools []tools.BaseTool) []*genai.Tool {
	// Fallback deferred-tool path — see tools.SerializableFor.
	sessionID, _ := tools.GetContextValues(ctx)
	serializable := tools.SerializableFor(sessionID, allTools)
	geminiTool := &genai.Tool{}
	geminiTool.FunctionDeclarations = make([]*genai.FunctionDeclaration, 0, len(serializable))

	for _, tool := range serializable {
		info := tool.Info()
		declaration := &genai.FunctionDeclaration{
			Name:        info.Name,
			Description: info.Description,
			Parameters: &genai.Schema{
				Type:       genai.TypeObject,
				Properties: convertSchemaProperties(info.Parameters),
				Required:   info.Required,
			},
		}

		geminiTool.FunctionDeclarations = append(geminiTool.FunctionDeclarations, declaration)
	}

	return []*genai.Tool{geminiTool}
}

func (g *geminiClient) finishReason(reason genai.FinishReason) message.FinishReason {
	switch {
	case reason == genai.FinishReasonStop:
		return message.FinishReasonEndTurn
	case reason == genai.FinishReasonMaxTokens:
		return message.FinishReasonMaxTokens
	default:
		return message.FinishReasonUnknown
	}
}

func (g *geminiClient) send(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error) {
	// Convert messages
	geminiMessages := g.convertMessages(messages)

	cfg := config.Get()
	if cfg.Debug {
		jsonData, _ := json.Marshal(geminiMessages)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}

	history := geminiMessages[:len(geminiMessages)-1] // All but last message
	lastMsg := geminiMessages[len(geminiMessages)-1]
	config := &genai.GenerateContentConfig{
		MaxOutputTokens: int32(g.providerOptions.maxTokens),
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{{Text: g.providerOptions.systemMessage}},
		},
	}
	if len(g.providerOptions.headers) != 0 {
		config.HTTPOptions = &genai.HTTPOptions{
			Headers: *g.providerOptions.asHeader(),
		}
	}
	g.applyMetadata(ctx, config)
	if len(tools) > 0 {
		config.Tools = g.convertTools(ctx, tools)
	}
	chat, _ := g.client.Chats.Create(ctx, g.providerOptions.model.APIModel, config, history)

	attempts := 0
	for {
		attempts++
		var toolCalls []message.ToolCall

		var lastMsgParts []genai.Part
		for _, part := range lastMsg.Parts {
			lastMsgParts = append(lastMsgParts, *part)
		}
		resp, err := chat.SendMessage(ctx, lastMsgParts...)
		// If there is an error we are going to see if we can retry the call
		if err != nil {
			retry, after, retryErr := g.shouldRetry(attempts, err)
			if retryErr != nil {
				return nil, retryErr
			}
			if retry {
				logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, maxRetries), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			return nil, retryErr
		}

		content := ""

		if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
			for _, part := range resp.Candidates[0].Content.Parts {
				switch {
				case part.Text != "":
					content = string(part.Text)
				case part.FunctionCall != nil:
					id := "call_" + uuid.New().String()
					args, _ := json.Marshal(part.FunctionCall.Args)
					toolCall := message.ToolCall{
						ID:       id,
						Name:     part.FunctionCall.Name,
						Input:    string(args),
						Type:     "function",
						Finished: true,
					}
					// Capture thought signature if present
					if len(part.ThoughtSignature) > 0 {
						toolCall.ThoughtSignature = string(part.ThoughtSignature)
					}
					toolCalls = append(toolCalls, toolCall)
				}
			}
		}
		finishReason := message.FinishReasonEndTurn
		if len(resp.Candidates) > 0 {
			finishReason = g.finishReason(resp.Candidates[0].FinishReason)
		}
		if len(toolCalls) > 0 {
			finishReason = message.FinishReasonToolUse
		}

		return &ProviderResponse{
			Content:      content,
			ToolCalls:    toolCalls,
			Usage:        g.usage(resp),
			FinishReason: finishReason,
		}, nil
	}
}

func (g *geminiClient) stream(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	// Convert messages
	geminiMessages := g.convertMessages(messages)

	cfg := config.Get()
	if cfg.Debug {
		jsonData, _ := json.Marshal(geminiMessages)
		logging.Debug("Prepared messages", "messages", string(jsonData))
	}

	history := geminiMessages[:len(geminiMessages)-1] // All but last message
	lastMsg := geminiMessages[len(geminiMessages)-1]
	config := &genai.GenerateContentConfig{
		MaxOutputTokens: int32(g.providerOptions.maxTokens),
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{{Text: g.providerOptions.systemMessage}},
		},
	}
	if len(g.providerOptions.headers) != 0 {
		config.HTTPOptions = &genai.HTTPOptions{
			Headers: *g.providerOptions.asHeader(),
		}
	}
	g.applyMetadata(ctx, config)
	if len(tools) > 0 {
		config.Tools = g.convertTools(ctx, tools)
	}
	chat, err := g.client.Chats.Create(ctx, g.providerOptions.model.APIModel, config, history)
	if err != nil {
		eventChan := make(chan ProviderEvent)
		go func() {
			eventChan <- ProviderEvent{Type: EventError, Error: fmt.Errorf("failed to create chat: %w", err)}
			close(eventChan)
		}()
		return eventChan
	}

	attempts := 0
	eventChan := make(chan ProviderEvent)

	go func() {
		defer close(eventChan)
		defer logging.RecoverPanic("gemini-client", func() {
			logging.ErrorPersist("gemini client has failed")
		})

	retryLoop:
		for {
			attempts++

			currentContent := ""
			toolCalls := []message.ToolCall{}
			var finalResp *genai.GenerateContentResponse

			eventChan <- ProviderEvent{Type: EventContentStart}

			var lastMsgParts []genai.Part

			for _, part := range lastMsg.Parts {
				lastMsgParts = append(lastMsgParts, *part)
			}

			type streamItem struct {
				resp *genai.GenerateContentResponse
				err  error
			}

			// Use a child context so we can cancel the iterator goroutine on stall.
			streamCtx, streamCancel := context.WithCancel(ctx)
			itemCh := make(chan streamItem, 1)
			go func() {
				defer close(itemCh)
				for resp, err := range chat.SendMessageStream(streamCtx, lastMsgParts...) {
					select {
					case itemCh <- streamItem{resp: resp, err: err}:
					case <-streamCtx.Done():
						return
					}
				}
			}()

			reader := newStreamReader(ctx, func() (streamItem, bool) {
				item, ok := <-itemCh
				if !ok {
					return streamItem{}, false
				}
				return item, true
			}, func() {
				streamCancel()
			})

			var streamErr error
			for {
				item, ok, recvErr := reader.Recv()
				if recvErr != nil {
					streamErr = recvErr
					break
				}
				if !ok {
					break
				}

				if item.err != nil {
					// Retry transient transport errors (e.g. unexpected EOF, connection reset)
					if isTransientStreamError(item.err) {
						logging.Warn("Gemini stream transport error, will retry", "attempt", attempts, "error", item.err)
						reader.Close()
						if attempts < maxRetries {
							backoffMs := 2000 * (1 << (attempts - 1))
							select {
							case <-ctx.Done():
								if ctx.Err() != nil {
									eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
								}
								return
							case <-time.After(time.Duration(backoffMs) * time.Millisecond):
								continue retryLoop
							}
						}
						eventChan <- ProviderEvent{Type: EventError, Error: item.err}
						return
					}

					retry, after, retryErr := g.shouldRetry(attempts, item.err)
					if retryErr != nil {
						eventChan <- ProviderEvent{Type: EventError, Error: retryErr}
						reader.Close()
						return
					}
					if retry {
						logging.WarnPersist(fmt.Sprintf("Retrying due to rate limit... attempt %d of %d", attempts, maxRetries), logging.PersistTimeArg, time.Millisecond*time.Duration(after+100))
						select {
						case <-ctx.Done():
							if ctx.Err() != nil {
								eventChan <- ProviderEvent{Type: EventError, Error: ctx.Err()}
							}
							reader.Close()
							return
						case <-time.After(time.Duration(after) * time.Millisecond):
						}
						// After backoff, continue reading from the same stream
						continue
					}
					eventChan <- ProviderEvent{Type: EventError, Error: item.err}
					reader.Close()
					return
				}

				finalResp = item.resp

				if item.resp != nil && len(item.resp.Candidates) > 0 && item.resp.Candidates[0].Content != nil {
					for _, part := range item.resp.Candidates[0].Content.Parts {
						switch {
						case part.Text != "":
							delta := string(part.Text)
							if delta != "" {
								eventChan <- ProviderEvent{
									Type:    EventContentDelta,
									Content: delta,
								}
								currentContent += delta
							}
						case part.FunctionCall != nil:
							id := "call_" + uuid.New().String()
							args, _ := json.Marshal(part.FunctionCall.Args)
							newCall := message.ToolCall{
								ID:       id,
								Name:     part.FunctionCall.Name,
								Input:    string(args),
								Type:     "function",
								Finished: true,
							}
							// Capture thought signature if present
							if len(part.ThoughtSignature) > 0 {
								newCall.ThoughtSignature = string(part.ThoughtSignature)
							}

							isNew := true
							for _, existing := range toolCalls {
								if existing.Name == newCall.Name && existing.Input == newCall.Input {
									isNew = false
									break
								}
							}

							if isNew {
								toolCalls = append(toolCalls, newCall)
							}
						}
					}
				}
			}
			reader.Close()

			if errors.Is(streamErr, ErrStreamStalled) {
				logging.Warn("Gemini stream stalled", "attempt", attempts)
				eventChan <- ProviderEvent{Type: EventError, Error: ErrStreamStalled}
				return
			}

			eventChan <- ProviderEvent{Type: EventContentStop}

			if finalResp != nil {

				finishReason := message.FinishReasonEndTurn
				if len(finalResp.Candidates) > 0 {
					finishReason = g.finishReason(finalResp.Candidates[0].FinishReason)
				}
				if len(toolCalls) > 0 {
					finishReason = message.FinishReasonToolUse
				}
				eventChan <- ProviderEvent{
					Type: EventComplete,
					Response: &ProviderResponse{
						Content:      currentContent,
						ToolCalls:    toolCalls,
						Usage:        g.usage(finalResp),
						FinishReason: finishReason,
					},
				}
				return
			}

			// Stream completed but finalResp is nil (truncated or empty response)
			logging.Warn("Gemini stream closed with nil finalResp (truncated response)")
			finishReason := message.FinishReasonEndTurn
			if len(toolCalls) > 0 {
				finishReason = message.FinishReasonToolUse
			}
			eventChan <- ProviderEvent{
				Type: EventComplete,
				Response: &ProviderResponse{
					Content:      currentContent,
					ToolCalls:    toolCalls,
					FinishReason: finishReason,
				},
			}
			return

		}
	}()

	return eventChan
}

func (g *geminiClient) applyMetadata(ctx context.Context, config *genai.GenerateContentConfig) {
	resolved := resolveMetadata(ctx, g.providerOptions.metadata)
	if resolved == nil {
		return
	}
	if config.HTTPOptions == nil {
		config.HTTPOptions = &genai.HTTPOptions{}
	}
	if config.HTTPOptions.ExtraBody == nil {
		config.HTTPOptions.ExtraBody = map[string]any{"metadata": resolved}
	} else {
		config.HTTPOptions.ExtraBody["metadata"] = resolved
	}
}

func (g *geminiClient) shouldRetry(attempts int, err error) (bool, int64, error) {
	// Check if error is a rate limit error
	if attempts > maxRetries {
		return false, 0, fmt.Errorf("maximum retry attempts reached for rate limit: %d retries", maxRetries)
	}

	// Gemini doesn't have a standard error type we can check against
	// So we'll check the error message for rate limit indicators
	if errors.Is(err, io.EOF) {
		return false, 0, err
	}

	errMsg := err.Error()
	isRateLimit := false

	// Check for common rate limit error messages
	if contains(errMsg, "rate limit", "quota exceeded", "too many requests") {
		isRateLimit = true
	}

	if !isRateLimit {
		return false, 0, err
	}

	// Calculate backoff with jitter
	backoffMs := 2000 * (1 << (attempts - 1))
	jitterMs := int(float64(backoffMs) * 0.2)
	retryMs := backoffMs + jitterMs

	return true, int64(retryMs), nil
}

func (g *geminiClient) toolCalls(resp *genai.GenerateContentResponse) []message.ToolCall {
	var toolCalls []message.ToolCall

	if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
		for _, part := range resp.Candidates[0].Content.Parts {
			if part.FunctionCall != nil {
				id := "call_" + uuid.New().String()
				args, _ := json.Marshal(part.FunctionCall.Args)
				toolCalls = append(toolCalls, message.ToolCall{
					ID:    id,
					Name:  part.FunctionCall.Name,
					Input: string(args),
					Type:  "function",
				})
			}
		}
	}

	return toolCalls
}

func (g *geminiClient) usage(resp *genai.GenerateContentResponse) TokenUsage {
	if resp == nil || resp.UsageMetadata == nil {
		return TokenUsage{}
	}

	// PromptTokenCount already includes CachedContentTokenCount. Split them
	// as openai.go does, so InputTokens is the uncached part only: otherwise
	// the cached prefix is billed twice and TrackUsage's session total (the
	// compaction floor) counts it twice.
	cached := int64(resp.UsageMetadata.CachedContentTokenCount)
	return TokenUsage{
		InputTokens:         max(int64(resp.UsageMetadata.PromptTokenCount)-cached, 0),
		OutputTokens:        int64(resp.UsageMetadata.CandidatesTokenCount),
		CacheCreationTokens: 0, // Not directly provided by Gemini
		CacheReadTokens:     cached,
	}
}

func (a *geminiClient) countTokens(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (int64, error) {
	cfg := genai.CountTokensConfig{
		Tools: a.convertTools(ctx, tools),
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{
				{Text: a.providerOptions.systemMessage},
			},
		},
	}
	response, err := a.client.Models.CountTokens(ctx, a.providerOptions.model.APIModel, a.convertMessages(messages), &cfg)
	if err != nil {
		return 0, fmt.Errorf("countTokens has failed by gemini client: %w", err)
	}
	return int64(response.TotalTokens), nil
}

func (a *geminiClient) setMaxTokens(maxTokens int64) {
	a.providerOptions.maxTokens = maxTokens
}

func (a *geminiClient) maxTokens() int64 {
	return a.providerOptions.maxTokens
}

func WithGeminiDisableCache() GeminiOption {
	return func(options *geminiOptions) {
		options.disableCache = true
	}
}

// Helper functions
func parseJsonToMap(jsonStr string) (map[string]interface{}, error) {
	var result map[string]interface{}
	err := json.Unmarshal([]byte(jsonStr), &result)
	return result, err
}

func convertSchemaProperties(parameters map[string]interface{}) map[string]*genai.Schema {
	properties := make(map[string]*genai.Schema)

	for name, param := range parameters {
		properties[name] = convertToSchema(param)
	}

	return properties
}

func convertToSchema(param interface{}) *genai.Schema {
	schema := &genai.Schema{Type: genai.TypeString}

	paramMap, ok := param.(map[string]interface{})
	if !ok {
		return schema
	}

	if desc, ok := paramMap["description"].(string); ok {
		schema.Description = desc
	}

	typeVal, hasType := paramMap["type"]
	if !hasType {
		return schema
	}

	typeStr, ok := typeVal.(string)
	if !ok {
		return schema
	}

	schema.Type = mapJSONTypeToGenAI(typeStr)

	switch typeStr {
	case "array":
		schema.Items = processArrayItems(paramMap)
	case "object":
		if props, ok := paramMap["properties"].(map[string]interface{}); ok {
			schema.Properties = convertSchemaProperties(props)
		}
	}

	return schema
}

func processArrayItems(paramMap map[string]interface{}) *genai.Schema {
	items, ok := paramMap["items"].(map[string]interface{})
	if !ok {
		return nil
	}

	return convertToSchema(items)
}

func mapJSONTypeToGenAI(jsonType string) genai.Type {
	switch jsonType {
	case "string":
		return genai.TypeString
	case "number":
		return genai.TypeNumber
	case "integer":
		return genai.TypeInteger
	case "boolean":
		return genai.TypeBoolean
	case "array":
		return genai.TypeArray
	case "object":
		return genai.TypeObject
	default:
		return genai.TypeString // Default to string for unknown types
	}
}
