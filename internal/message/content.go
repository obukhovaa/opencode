package message

import (
	"encoding/base64"
	"slices"
	"strings"
	"time"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/tools"
)

type MessageRole string

const (
	Assistant MessageRole = "assistant"
	User      MessageRole = "user"
	System    MessageRole = "system"
	Tool      MessageRole = "tool"
)

type FinishReason string

const (
	FinishReasonEndTurn          FinishReason = "end_turn"
	FinishReasonMaxTokens        FinishReason = "max_tokens"
	FinishReasonToolUse          FinishReason = "tool_use"
	FinishReasonCanceled         FinishReason = "canceled"
	FinishReasonError            FinishReason = "error"
	FinishReasonPermissionDenied FinishReason = "permission_denied"

	// Should never happen
	FinishReasonUnknown FinishReason = "unknown"
)

type ContentPart interface {
	isPart()
}

// ScalarReasoningOrigin identifies the response dialect and destination that
// produced an OpenAI-compatible scalar reasoning field. Route is a digest so
// endpoint credentials never enter persisted history.
type ScalarReasoningOrigin struct {
	Field    string               `json:"field"`
	Provider models.ModelProvider `json:"provider"`
	Model    models.ModelID       `json:"model"`
	APIModel string               `json:"api_model"`
	Route    string               `json:"route"`
}

type ReasoningContent struct {
	Thinking string `json:"thinking"`
	// Signature is the provider-issued cryptographic signature over this
	// reasoning block. Replay (thinking-block echo on Anthropic-dialect
	// requests) requires the block byte-exact with this signature; parts
	// without one are never replayed on Anthropic requests. Scalar
	// reasoning uses its own origin-checked replay on compatible requests.
	Signature string                 `json:"signature,omitempty"`
	Scalar    *ScalarReasoningOrigin `json:"scalar,omitempty"`
	// Redacted marks a provider redacted_thinking block: Thinking is empty
	// and Data carries the opaque payload that must be replayed verbatim.
	Redacted bool   `json:"redacted,omitempty"`
	Data     string `json:"data,omitempty"`
}

func (tc ReasoningContent) String() string {
	return tc.Thinking
}
func (ReasoningContent) isPart() {}

// ToolSearchContent captures one Anthropic server-side tool-search
// invocation: the server_tool_use block plus its paired
// tool_search_tool_result block from the same assistant message. It is
// persisted so later requests can replay both blocks — the API re-expands
// the referenced deferred tools' schemas from the replayed references,
// keeping discovered tools loaded for the rest of the session (mirrors the
// thinking-block replay mechanism).
type ToolSearchContent struct {
	// ToolUseID links the server_tool_use block to its result block.
	ToolUseID string `json:"tool_use_id"`
	// Name is the server tool that ran (e.g. "tool_search_tool_regex").
	Name string `json:"name"`
	// Input is the JSON-encoded server_tool_use input (the search query).
	Input string `json:"input"`
	// References are the deferred tool names the search discovered.
	References []string `json:"references,omitempty"`
	// ErrorCode is set when the server search errored instead of returning
	// references; replayed as a tool_search_tool_result error block.
	ErrorCode string `json:"error_code,omitempty"`
	// ReasoningOffset records how many reasoning (thinking / redacted_thinking)
	// blocks the model emitted BEFORE this server-side search in the original
	// response. The model interleaves thinking with the search (e.g. thinking →
	// search → thinking → tool_use), and Anthropic requires the assistant turn
	// replayed unchanged — it rejects a latest turn whose thinking blocks moved
	// position. This lets the replay re-insert the search at its original index
	// within the reasoning sequence instead of grouping all reasoning first, so
	// the thinking blocks stay put and can be replayed. nil on rows persisted
	// before this was captured — those fall back to dropping the turn's reasoning.
	ReasoningOffset *int `json:"reasoning_offset,omitempty"`
}

func (ToolSearchContent) isPart() {}

type TextContent struct {
	Text string `json:"text"`
}

func (tc TextContent) String() string {
	return tc.Text
}

func (TextContent) isPart() {}

type ImageURLContent struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func (iuc ImageURLContent) String() string {
	return iuc.URL
}

func (ImageURLContent) isPart() {}

type BinaryContent struct {
	Name     string
	Path     string
	MIMEType string
	Data     []byte
}

func (bc BinaryContent) String(provider models.ModelProvider) string {
	base64Encoded := base64.StdEncoding.EncodeToString(bc.Data)
	if provider == models.ProviderOpenAI {
		return "data:" + bc.MIMEType + ";base64," + base64Encoded
	}
	return base64Encoded
}

func (BinaryContent) isPart() {}

type ToolCall struct {
	// TaskSessionID is the runtime-reserved ID for a fresh task child. Older
	// messages used ID (the provider's correlation ID) for both purposes.
	TaskSessionID    string `json:"task_session_id,omitempty"`
	ID               string `json:"id"`
	Name             string `json:"name"`
	Input            string `json:"input"`
	Type             string `json:"type"`
	Finished         bool   `json:"finished"`
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

func (ToolCall) isPart() {}

type ToolResultType string

const (
	ToolResultTypeText  ToolResultType = "text"
	ToolResultTypeImage ToolResultType = "image"
)

type ToolResult struct {
	Type       ToolResultType `json:"type"`
	ToolCallID string         `json:"tool_call_id"`
	Name       string         `json:"name"`
	Content    string         `json:"content"`
	Metadata   string         `json:"metadata"`
	IsError    bool           `json:"is_error"`
}

func (r ToolResult) IsImageToolResponse() bool {
	return r.Type == ToolResultTypeImage
}

func (ToolResult) isPart() {}

type Finish struct {
	Reason FinishReason `json:"reason"`
	Time   int64        `json:"time"`
	// Reported marks the message of a model call whose usage was recorded
	// as the session's last report, so auto-compaction can tell the message
	// a report covers from that of a call that failed or was cancelled
	// before it completed. It survives a later finish (a call cancelled
	// during its tools was still reported).
	Reported bool `json:"reported,omitempty"`
}

func (Finish) isPart() {}

type Message struct {
	// FollowUpMessages is an in-process result of storing a question tool result.
	// Each item is already persisted separately; it is never serialized on this row.
	FollowUpMessages []Message `json:"-"`

	ID        string
	Role      MessageRole
	SessionID string
	Parts     []ContentPart
	Model     models.ModelID
	Seq       int64
	CreatedAt int64
	UpdatedAt int64
	// Synthetic marks messages injected by the system on the agent's behalf
	// (cron-fired completions, background bash/task/monitor completions).
	// Bridge tool-update indicator emission is suppressed for synthetic
	// Assistant messages.
	Synthetic bool
}

func (m *Message) Content() TextContent {
	for _, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			return c
		}
	}
	return TextContent{}
}

// ReasoningContent returns a display-oriented view of the message's
// reasoning: the concatenated thinking text across all reasoning blocks.
// For replay-accurate per-block access use ReasoningParts.
func (m *Message) ReasoningContent() ReasoningContent {
	var sb strings.Builder
	for _, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			sb.WriteString(c.Thinking)
		}
	}
	return ReasoningContent{Thinking: sb.String()}
}

// ReasoningParts returns the reasoning blocks in emission order, verbatim.
func (m *Message) ReasoningParts() []ReasoningContent {
	parts := make([]ReasoningContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			parts = append(parts, c)
		}
	}
	return parts
}

// ToolSearchParts returns the server-side tool-search invocations captured
// on this assistant message, in emission order.
func (m *Message) ToolSearchParts() []ToolSearchContent {
	parts := make([]ToolSearchContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolSearchContent); ok {
			parts = append(parts, c)
		}
	}
	return parts
}

// SetToolSearchParts replaces any existing tool-search parts with the
// authoritative list from the provider response. Parts are inserted after
// the last reasoning part (or ahead of everything else when none exists),
// matching Anthropic's emission order: thinking, then server_tool_use +
// tool_search_tool_result, then text/tool_use.
func (m *Message) SetToolSearchParts(blocks []ToolSearchContent) {
	kept := make([]ContentPart, 0, len(m.Parts)+len(blocks))
	insertAt := -1
	for _, part := range m.Parts {
		if _, ok := part.(ToolSearchContent); ok {
			if insertAt == -1 {
				insertAt = len(kept)
			}
			continue
		}
		kept = append(kept, part)
	}
	if insertAt == -1 {
		insertAt = 0
		for i, part := range kept {
			if _, ok := part.(ReasoningContent); ok {
				insertAt = i + 1
			}
		}
	}
	replaced := make([]ContentPart, 0, len(kept)+len(blocks))
	replaced = append(replaced, kept[:insertAt]...)
	for _, b := range blocks {
		replaced = append(replaced, b)
	}
	replaced = append(replaced, kept[insertAt:]...)
	m.Parts = replaced
}

func (m *Message) ImageURLContent() []ImageURLContent {
	imageURLContents := make([]ImageURLContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ImageURLContent); ok {
			imageURLContents = append(imageURLContents, c)
		}
	}
	return imageURLContents
}

func (m *Message) BinaryContent() []BinaryContent {
	binaryContents := make([]BinaryContent, 0)
	for _, part := range m.Parts {
		if c, ok := part.(BinaryContent); ok {
			binaryContents = append(binaryContents, c)
		}
	}
	return binaryContents
}

func (m *Message) ToolCalls() []ToolCall {
	toolCalls := make([]ToolCall, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			toolCalls = append(toolCalls, c)
		}
	}
	return toolCalls
}

// FindToolCall returns the ToolCall with the given ID and true if found.
// Used by SSE part-event emission to snapshot the current state of a tool
// after AddToolCall / FinishToolCall mutates the parts slice.
func (m *Message) FindToolCall(id string) (ToolCall, bool) {
	for _, part := range m.Parts {
		if c, ok := part.(ToolCall); ok && c.ID == id {
			return c, true
		}
	}
	return ToolCall{}, false
}

func (m *Message) ToolResults() []ToolResult {
	return m.ToolResultsByToolName("")
}

func (m *Message) ToolResultsByToolName(name string) []ToolResult {
	toolResults := make([]ToolResult, 0)
	for _, part := range m.Parts {
		if c, ok := part.(ToolResult); ok && (name == "" || c.Name == name) {
			toolResults = append(toolResults, c)
		}
	}
	return toolResults
}

// StructOutput searches session message parts for a struct_output tool result
// ok is indicating error result (which could also mean no result)
func (m *Message) StructOutput() (result *ToolResult, ok bool) {
	for _, tr := range m.ToolResultsByToolName(tools.StructOutputToolName) {
		if !tr.IsError {
			return &tr, true
		} else {
			result = &tr
		}
	}
	return result, false
}

func (m *Message) IsFinished() bool {
	for _, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			return true
		}
	}
	return false
}

func (m *Message) FinishPart() *Finish {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return &c
		}
	}
	return nil
}

func (m *Message) FinishReason() FinishReason {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return c.Reason
		}
	}
	return ""
}

func (m *Message) IsThinking() bool {
	if m.ReasoningContent().Thinking != "" && m.Content().Text == "" && !m.IsFinished() {
		return true
	}
	return false
}

func (m *Message) AppendContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(TextContent); ok {
			m.Parts[i] = TextContent{Text: c.Text + delta}
			found = true
		}
	}
	if !found {
		m.Parts = append(m.Parts, TextContent{Text: delta})
	}
}

func (m *Message) AppendReasoningContent(delta string) {
	found := false
	for i, part := range m.Parts {
		if c, ok := part.(ReasoningContent); ok {
			c.Thinking += delta
			m.Parts[i] = c
			found = true
		}
	}
	if !found {
		m.Parts = append(m.Parts, ReasoningContent{Thinking: delta})
	}
}

// SetReasoningParts replaces any streamed reasoning preview parts with the
// authoritative per-block list (text + signature exactly as produced by the
// provider). Blocks are inserted at the position of the first existing
// reasoning part, or ahead of all other parts when none exists — reasoning
// precedes text/tool_use in provider emission order and is replayed in the
// same position.
func (m *Message) SetReasoningParts(blocks []ReasoningContent) {
	insertAt := -1
	kept := make([]ContentPart, 0, len(m.Parts)+len(blocks))
	for _, part := range m.Parts {
		if _, ok := part.(ReasoningContent); ok {
			if insertAt == -1 {
				insertAt = len(kept)
			}
			continue
		}
		kept = append(kept, part)
	}
	if insertAt == -1 {
		insertAt = 0
	}
	replaced := make([]ContentPart, 0, len(kept)+len(blocks))
	replaced = append(replaced, kept[:insertAt]...)
	for _, b := range blocks {
		replaced = append(replaced, b)
	}
	replaced = append(replaced, kept[insertAt:]...)
	m.Parts = replaced
}

func (m *Message) FinishToolCall(toolCallID string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				c.Finished = true
				m.Parts[i] = c
				return
			}
		}
	}
}

func (m *Message) AppendToolCallInput(toolCallID string, inputDelta string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == toolCallID {
				c.Input += inputDelta
				m.Parts[i] = c
				return
			}
		}
	}
}

func (m *Message) AddToolCall(tc ToolCall) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == tc.ID {
				m.Parts[i] = tc
				return
			}
		}
	}
	m.Parts = append(m.Parts, tc)
}

// UpdateToolCall updates an existing tool call by ID. If the tool call is not found, it does nothing.
func (m *Message) UpdateToolCall(tc ToolCall) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == tc.ID {
				m.Parts[i] = tc
				return
			}
		}
	}
}

func (m *Message) SetToolCalls(tc []ToolCall) {
	// remove any existing tool call part it could have multiple
	parts := make([]ContentPart, 0)
	for _, part := range m.Parts {
		if _, ok := part.(ToolCall); ok {
			continue
		}
		parts = append(parts, part)
	}
	m.Parts = parts
	for _, toolCall := range tc {
		m.Parts = append(m.Parts, toolCall)
	}
}

func (m *Message) AddToolResult(tr ToolResult) {
	m.Parts = append(m.Parts, tr)
}

func (m *Message) SetToolResults(tr []ToolResult) {
	for _, toolResult := range tr {
		m.Parts = append(m.Parts, toolResult)
	}
}

func (m *Message) AddFinish(reason FinishReason) {
	// remove any existing finish part, keeping whether it was reported
	reported := false
	for i, part := range m.Parts {
		if f, ok := part.(Finish); ok {
			reported = f.Reported
			m.Parts = slices.Delete(m.Parts, i, i+1)
			break
		}
	}
	m.Parts = append(m.Parts, Finish{Reason: reason, Time: time.Now().Unix(), Reported: reported})
}

// MarkReported marks the finished message as the one the session's last
// usage report covers (see Finish.Reported).
func (m *Message) MarkReported() {
	for i, part := range m.Parts {
		if f, ok := part.(Finish); ok {
			f.Reported = true
			m.Parts[i] = f
			return
		}
	}
}

func (m *Message) AddImageURL(url, detail string) {
	m.Parts = append(m.Parts, ImageURLContent{URL: url, Detail: detail})
}

func (m *Message) AddBinary(mimeType string, data []byte) {
	m.Parts = append(m.Parts, BinaryContent{MIMEType: mimeType, Data: data})
}
