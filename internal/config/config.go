// Package config manages application configuration from various sources.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opencode-ai/opencode/internal/daemonmode"

	"github.com/spf13/viper"
	"golang.org/x/net/http/httpguts"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/hooks"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/redact"
	"github.com/opencode-ai/opencode/internal/toolenv"
)

// MCPType defines the type of MCP (Model Control Protocol) server.
type MCPType string

// Supported MCP types
const (
	MCPStdio MCPType = "stdio"
	MCPSse   MCPType = "sse"
	MCPHttp  MCPType = "http"
)

// MCPServer defines the configuration for a Model Control Protocol server.
type MCPServer struct {
	Command string            `json:"command"`
	Env     []string          `json:"env"`
	Args    []string          `json:"args"`
	Type    MCPType           `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	// PeerHeader names an HTTP header that carries the chat-bridge peer id
	// of the turn making the call (sse and http servers only). The value
	// comes from the bridge's authenticated inbound peer, never from the
	// model, so a server can scope its answer to the conversation the
	// peer id names. Omitted on calls not made from a bridge turn.
	PeerHeader string `json:"peerHeader,omitempty"`
	// PeerAuthorHeader names an HTTP header that carries the platform user
	// id of the person who wrote the inbound message of the turn making the
	// call (sse and http servers only), e.g. a Slack `U…` id. Like the peer
	// id it comes from the bridge's inbound message, never from the model.
	// A static header of that name is always dropped, so a call not made
	// from a bridge turn carries none.
	PeerAuthorHeader string `json:"peerAuthorHeader,omitempty"`
	// FlowArgHeaders maps an HTTP header name to the name of a top-level job
	// arg (sse and http servers only). The arg's value, taken from the job
	// args the orchestrator supplied rather than from the model, is sent in
	// that header on tool calls made under the job; a missing or unusable
	// value omits the header. Every arg named here is treated as sensitive:
	// it is kept out of persisted flow state, telemetry, logs and prompts.
	// Authorization and the server's peerHeader cannot be mapped.
	FlowArgHeaders map[string]string `json:"flowArgHeaders,omitempty"`
	Disabled       bool              `json:"disabled,omitempty"`
	// CallToolTimeoutSeconds overrides the default per-tool-call timeout for this server.
	// Set to 0 (or omit) to use the built-in default. Useful for slow MCP servers whose
	// individual tool calls can legitimately exceed the default budget.
	CallToolTimeoutSeconds int `json:"callToolTimeoutSeconds,omitempty"`
	// CallToolMaxOutputBytes caps the size (in bytes) of a single tool call's output kept
	// in the model context for this server. Output beyond the cap is spilled to a temp
	// file and replaced with a head+tail preview that points the agent at the file (which
	// it can grep/read/sed). Set to 0 (or omit) to use the built-in default; set a
	// positive value to raise or lower it; set a negative value to disable the cap
	// entirely (unbounded output — use with care, large results can overflow the context).
	CallToolMaxOutputBytes int `json:"callToolMaxOutputBytes,omitempty"`
	// ClientIdleTimeoutSeconds is how long the registry keeps this server's
	// connected client (for stdio: the running server process) after its last
	// call before closing it. Set to 0 (or omit) for the built-in default; set a
	// negative value to disable reuse, so every call starts its own client.
	ClientIdleTimeoutSeconds int `json:"clientIdleTimeoutSeconds,omitempty"`
}

// RedactedFlowArgs returns the names of the job args mapped to a header by any
// MCP server's flowArgHeaders, disabled servers included: an arg is sensitive
// whenever any config maps it. Nil when none is.
func RedactedFlowArgs() map[string]struct{} {
	cfg := Get()
	if cfg == nil {
		return nil
	}
	var names map[string]struct{}
	for _, server := range cfg.MCPServers {
		for _, arg := range server.FlowArgHeaders {
			if arg == "" {
				continue
			}
			if names == nil {
				names = map[string]struct{}{}
			}
			names[arg] = struct{}{}
		}
	}
	return names
}

// RedactedFlowArgPlaceholder replaces the value of a redacted job arg
// wherever a prompt would render it.
const RedactedFlowArgPlaceholder = "[redacted]"

func validateMCPServers(servers map[string]MCPServer) error {
	for name, server := range servers {
		if author := server.PeerAuthorHeader; author != "" {
			if !httpguts.ValidHeaderFieldName(author) {
				return fmt.Errorf("mcpServers.%s.peerAuthorHeader: invalid HTTP header name %q", name, author)
			}
			if strings.EqualFold(author, "Authorization") {
				return fmt.Errorf("mcpServers.%s.peerAuthorHeader: header %q is not allowed (Authorization is managed separately)", name, author)
			}
			if strings.EqualFold(author, server.PeerHeader) {
				return fmt.Errorf("mcpServers.%s.peerAuthorHeader: header %q collides with the server's peerHeader", name, author)
			}
			for header := range server.FlowArgHeaders {
				if strings.EqualFold(header, author) {
					return fmt.Errorf("mcpServers.%s.flowArgHeaders: header %q collides with the server's peerAuthorHeader", name, header)
				}
			}
		}
		for header, arg := range server.FlowArgHeaders {
			if strings.TrimSpace(header) == "" || strings.TrimSpace(arg) == "" {
				return fmt.Errorf("mcpServers.%s.flowArgHeaders: header and arg names must be non-empty", name)
			}
			if strings.EqualFold(header, "Authorization") {
				return fmt.Errorf("mcpServers.%s.flowArgHeaders: header %q is not allowed (Authorization is managed separately)", name, header)
			}
			if server.PeerHeader != "" && strings.EqualFold(header, server.PeerHeader) {
				return fmt.Errorf("mcpServers.%s.flowArgHeaders: header %q collides with the server's peerHeader", name, header)
			}
		}
	}
	return nil
}

// ResolveMCPServers returns only the MCP servers that are not disabled.
func ResolveMCPServers() map[string]MCPServer {
	cfg := Get()
	result := make(map[string]MCPServer, len(cfg.MCPServers))
	for name, server := range cfg.MCPServers {
		if !server.Disabled {
			result[name] = server
		}
	}
	return result
}

type AgentName = string

type AgentMode string

const (
	AgentModeAgent    AgentMode = "agent"
	AgentModeSubagent AgentMode = "subagent"
)

const (
	AgentCoder      AgentName = "coder"
	AgentSummarizer AgentName = "summarizer"
	AgentExplorer   AgentName = "explorer"
	AgentDescriptor AgentName = "descriptor"
	AgentWorkhorse  AgentName = "workhorse"
	AgentHivemind   AgentName = "hivemind"
)

// AgentOutput defines structured output configuration for an agent.
type AgentOutput struct {
	Schema map[string]any `json:"schema,omitempty"`
}

// Agent defines configuration for different LLM models and their token limits.
type Agent struct {
	Model           models.ModelID  `json:"model"`
	MaxTokens       int64           `json:"maxTokens"`
	MaxTurns        int             `json:"maxTurns,omitempty"`
	ReasoningEffort string          `json:"reasoningEffort"`      // Supported levels depend on the model
	Permission      map[string]any  `json:"permission,omitempty"` // tool name -> "allow" | {"pattern": "action"}
	Tools           map[string]bool `json:"tools,omitempty"`      // e.g., {"skill": false}
	// AllowTools is the allow-list counterpart of Tools: when non-empty the
	// agent gets exactly the tools it names (exact names or wildcards) and
	// nothing else, so a tool added to the harness later is not silently
	// granted. Mutually exclusive with Tools within one definition source —
	// see ValidateAgentToolsSource.
	AllowTools    []string        `json:"allowTools,omitempty"`    // e.g., ["read", "gitlab_*"]
	DeferredTools map[string]bool `json:"deferredTools,omitempty"` // e.g., {"jira_*": true} — schemas loaded on demand via toolsearch
	Mode          AgentMode       `json:"mode,omitempty"`          // "agent" or "subagent"
	Name          string          `json:"name,omitempty"`
	Native        bool            `json:"native,omitempty"`
	Description   string          `json:"description,omitempty"`
	Prompt        string          `json:"prompt,omitempty"`
	// LangfusePromptPath references a prompt stored in Langfuse Prompt
	// Management instead of inlining its text in Prompt. Mutually
	// exclusive with Prompt — see validateAgentPromptSource. Slashes are
	// part of the name and render as folders in the Langfuse UI.
	LangfusePromptPath string `json:"langfusePromptPath,omitempty"`
	// LangfusePromptLabel selects which labelled version of
	// LangfusePromptPath to resolve. Empty means the configured default
	// ("production"). Only legal alongside LangfusePromptPath.
	LangfusePromptLabel string       `json:"langfusePromptLabel,omitempty"`
	Color               string       `json:"color,omitempty"`
	Hidden              bool         `json:"hidden,omitempty"`
	Disabled            bool         `json:"disabled,omitempty"`
	ParallelToolUse     *bool        `json:"parallelToolUse,omitempty"`
	Output              *AgentOutput `json:"output,omitempty"`
	Skills              []string     `json:"skills,omitempty"`
	// StructOutputSchemaDelivery overrides the top-level setting of the same
	// name for this agent. Empty inherits.
	StructOutputSchemaDelivery string `json:"structOutputSchemaDelivery,omitempty"`
	TaskBudget                 int64  `json:"taskBudget,omitempty"`
	// CompactionThreshold is the fraction of the model's context window, in
	// (0, 1], at which this agent's session auto-compacts. Zero inherits the
	// default (0.95). A flow step's compact.threshold still wins, and the
	// global autoCompact flag still decides whether compaction runs at all.
	CompactionThreshold float64 `json:"compactionThreshold,omitempty"`
	// SummarizerMaxInputTokens caps, in estimated tokens, the history this
	// agent's compaction sends the summarizer. Zero means only the
	// summarizer's own window limits it.
	SummarizerMaxInputTokens int64 `json:"summarizerMaxInputTokens,omitempty"`
	// ToolCallTimeoutSeconds bounds one tool call in this agent's loop
	// (task, question and bash are exempt). Nil inherits the top-level
	// value; 0 disables the bound. See ToolCallTimeout.
	ToolCallTimeoutSeconds *int `json:"toolCallTimeoutSeconds,omitempty"`
	// SelfCompact lets the agent request compaction of its own session
	// through the compact_session tool. Nil or disabled: the tool is not
	// registered.
	SelfCompact *SelfCompact `json:"selfCompact,omitempty"`
	// MaxParallelTasks caps concurrent task-tool subagents (sync and async)
	// across a whole root session; 0 (default) is unlimited. Only the root
	// run sets it, and a flow's own limit wins. The size is fixed when the
	// session first uses it: later changes only affect new sessions.
	MaxParallelTasks int `json:"maxParallelTasks,omitempty"`

	// AnswerBeforeQuestion holds back a question call without a message
	// while a tool call since the user's message has no visible answer
	// after it; the model is told to put its answer in the message. Bounded
	// since the user last saw an answer, then the call is dropped; a second
	// drop ends the turn.
	AnswerBeforeQuestion *bool        `json:"answerBeforeQuestion,omitempty"`
	DynamicFlow          *DynamicFlow `json:"dynamicFlow,omitempty"`
	// Context scopes which context files feed this agent's system prompt
	// instead of the global contextPaths (paths, replace/append mode, and
	// the nested-disclosure opt-out). Defined in internal/contextfile so
	// the import edge points at the leaf. See docs/context.md.
	Context *contextfile.AgentContext `json:"context,omitempty"`
}

// SelfCompact configures an agent's compact_session tool: with it, the agent
// asks for its own session to be compacted when it has finished a task, and
// the compaction runs right after the turn ends. Shared by .opencode.json and
// agent markdown frontmatter.
type SelfCompact struct {
	// Enabled registers the compact_session tool for the agent.
	Enabled bool `json:"enabled" yaml:"enabled"`
	// MinTokens is the floor: a request made while the session's context is
	// below it is answered "skipped" and stores nothing. Zero means no floor.
	MinTokens int64 `json:"minTokens,omitempty" yaml:"minTokens,omitempty"`
}

// ValidSelfCompact reports whether sc is usable as is, and returns it with an
// invalid field reset (a negative minTokens is read as no floor) otherwise.
func ValidSelfCompact(sc *SelfCompact) (*SelfCompact, bool) {
	if sc == nil || sc.MinTokens >= 0 {
		return sc, true
	}
	fixed := *sc
	fixed.MinTokens = 0
	return &fixed, false
}

// LangfuseConfig defines configuration for Langfuse observability integration.
type LangfuseConfig struct {
	Enabled   bool   `json:"enabled,omitempty"`
	SecretKey string `json:"secretKey,omitempty"` // Supports "env:VAR_NAME"; falls back to LANGFUSE_SECRET_KEY
	PublicKey string `json:"publicKey,omitempty"` // Supports "env:VAR_NAME"; falls back to LANGFUSE_PUBLIC_KEY
	BaseURL   string `json:"baseURL,omitempty"`   // Supports "env:VAR_NAME"; falls back to LANGFUSE_BASE_URL

	// Environment is the Langfuse trace environment every exported span is
	// filed under (e.g. "dev", "prod"). Supports "env:VAR_NAME"; falls back
	// to LANGFUSE_TRACING_ENVIRONMENT. Empty after the fallback adds no
	// environment attribute. The langfuse package validates it where it is
	// used: an invalid value is dropped with a warning and tracing stays on.
	Environment string `json:"environment,omitempty"`

	// Prompts enables Langfuse Prompt Management: flow steps and agent
	// types may reference a prompt stored in Langfuse instead of inlining
	// its text, so wording changes ship from the Langfuse UI with no
	// deploy. See LangfusePromptsConfig.
	Prompts *LangfusePromptsConfig `json:"prompts,omitempty"`
}

// LangfusePromptsConfig controls Langfuse Prompt Management.
//
// It sits under telemetry.langfuse because that is where the credentials and
// baseURL already resolve, and duplicating them would create two ways for a
// deployment to be half-configured. It is worth naming the wart: fetching
// prompts is not observability, and this block is the one thing under
// `telemetry` that changes what the agent does rather than what is recorded
// about it.
//
// Prompt management is independent of tracing. Enabled here with resolvable
// credentials is sufficient — telemetry.langfuse.enabled may stay false.
type LangfusePromptsConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Label is the default Langfuse label resolved for references that do
	// not name one. Defaults to "production". Never set this to "latest":
	// that label moves on every save, so an unfinished edit in the UI
	// would reach a running flow immediately.
	Label string `json:"label,omitempty"`
	// CacheTTL bounds how long a resolved prompt is reused before it is
	// re-fetched, as a Go duration string. Defaults to "60s". This is the
	// upper bound on how long a UI edit takes to reach a running process.
	CacheTTL string `json:"cacheTTL,omitempty"`
	// Timeout bounds a single prompt fetch, as a Go duration string.
	// Defaults to "10s".
	Timeout string `json:"timeout,omitempty"`
	// Warmup pre-fetches every prompt referenced by the flow and agent
	// registries at startup, so the first run does not pay a cold fetch.
	// Defaults to true; failures are logged and never fail the boot.
	Warmup *bool `json:"warmup,omitempty"`
}

// CacheTTLDuration parses CacheTTL. An empty value yields 0, which the
// prompt client reads as "use the default".
func (c *LangfusePromptsConfig) CacheTTLDuration() (time.Duration, error) {
	return parseOptionalDuration(c.CacheTTL, "telemetry.langfuse.prompts.cacheTTL")
}

// TimeoutDuration parses Timeout. An empty value yields 0, which the prompt
// client reads as "use the default".
func (c *LangfusePromptsConfig) TimeoutDuration() (time.Duration, error) {
	return parseOptionalDuration(c.Timeout, "telemetry.langfuse.prompts.timeout")
}

// WarmupEnabled reports whether startup pre-fetching is on. Absent means on.
func (c *LangfusePromptsConfig) WarmupEnabled() bool {
	return c == nil || c.Warmup == nil || *c.Warmup
}

func parseOptionalDuration(value, field string) (time.Duration, error) {
	if strings.TrimSpace(value) == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration %q: %w", field, value, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s: must be positive (got %q)", field, value)
	}
	return d, nil
}

// CaptureTelemetryConfig is the shared shape of the telemetry sections that
// decide whether payloads are attached to the telemetry backend: a master
// switch plus two independent pattern lists selecting what gets its input /
// output captured. When Enabled is false nothing is captured regardless of the
// lists, and an empty list captures nothing on that side.
//
// Patterns support wildcards via permission.MatchWildcard and are matched
// case-insensitively. Use "*" to match everything.
type CaptureTelemetryConfig struct {
	Enabled   bool     `json:"enabled,omitempty"`
	LogInput  []string `json:"logInput,omitempty"`
	LogOutput []string `json:"logOutput,omitempty"`
}

// ToolTelemetryConfig controls what tool call data is logged to the telemetry
// backend. LogInput / LogOutput select tools by name.
type ToolTelemetryConfig = CaptureTelemetryConfig

// GenerationTelemetryConfig controls whether LLM request/response payloads are
// attached to the telemetry backend — the prompt sent to the model (system
// prompt + message history) and the completion it returned, plus the
// trace-level input/output of an agent turn. LogInput / LogOutput select
// agents by ID (e.g. "workhorse").
//
// Disabled by default: prompts and completions are the most sensitive and by
// far the largest payload OpenCode handles, so capturing them is opt-in.
type GenerationTelemetryConfig = CaptureTelemetryConfig

// MediaTelemetryConfig opts selected agents into storing complete attachment bytes
// in Langfuse. Text redaction does not apply to those bytes.
type MediaTelemetryConfig struct {
	Enabled              bool     `json:"enabled,omitempty"`
	Agents               []string `json:"agents,omitempty"`
	UploadTimeoutSeconds int      `json:"uploadTimeoutSeconds,omitempty"`
}

// UploadTimeout bounds the cumulative media upload work in one agent turn.
func (m *MediaTelemetryConfig) UploadTimeout() time.Duration {
	if m == nil || m.UploadTimeoutSeconds <= 0 {
		return 15 * time.Second
	}
	const maxDuration = time.Duration(1<<63 - 1)
	if int64(m.UploadTimeoutSeconds) > int64(maxDuration/time.Second) {
		return maxDuration
	}
	return time.Duration(m.UploadTimeoutSeconds) * time.Second
}

// RedactionRule is an operator-supplied redaction detector.
//
// Declared as an array element rather than a map entry on purpose: viper
// case-folds map keys, so a rule keyed by name would have its name lowercased
// and a rule keyed by pattern would have the pattern itself corrupted
// ("[A-Z]" -> "[a-z]"). Keeping every operator string in a value position is
// what makes the loader safe. See TestConfig_RedactionRulesSurviveViper.
type RedactionRule struct {
	Name        string `json:"name"`
	Pattern     string `json:"pattern"`
	Group       int    `json:"group,omitempty"`
	Replacement string `json:"replacement,omitempty"`
}

// RedactionConfig controls client-side removal of secrets from telemetry
// payloads before they are exported.
//
// Enabled is a *bool so "unset" is distinguishable from an explicit false:
// redaction defaults to ON, and a security control that silently defaults off
// when the section is present but partially filled would be a trap.
type RedactionConfig struct {
	Enabled         *bool           `json:"enabled,omitempty"`
	Mode            string          `json:"mode,omitempty"`
	DisableBuiltins []string        `json:"disableBuiltins,omitempty"`
	PII             bool            `json:"pii,omitempty"`
	Rules           []RedactionRule `json:"rules,omitempty"`
	Allowlist       []string        `json:"allowlist,omitempty"`
}

// IsEnabled reports whether redaction should run. Nil config or unset Enabled
// both mean on.
func (r *RedactionConfig) IsEnabled() bool {
	if r == nil || r.Enabled == nil {
		return true
	}
	return *r.Enabled
}

// TelemetryConfig defines telemetry configuration for identifying requests.
type TelemetryConfig struct {
	Media             *MediaTelemetryConfig      `json:"media,omitempty"`
	UserID            string                     `json:"userId,omitempty"`
	Tags              []string                   `json:"tags,omitempty"`
	DefaultTags       []string                   `json:"defaultTags,omitempty"`
	Langfuse          *LangfuseConfig            `json:"langfuse,omitempty"`
	Redaction         *RedactionConfig           `json:"redaction,omitempty"`
	Tools             *ToolTelemetryConfig       `json:"tools,omitempty"`
	Generations       *GenerationTelemetryConfig `json:"generations,omitempty"`
	FlowArgs          []string                   `json:"flowArgs,omitempty"`          // Top-level flow arg names (wildcards supported) to extract into trace metadata
	MetadataNamespace string                     `json:"metadataNamespace,omitempty"` // Prefix for custom (non-Langfuse-standard) metadata keys; empty = flat keys (default)
	// Requester is the fallback value for the trace's `requester` metadata,
	// used when neither a `requester` flow arg nor a per-turn requester (the
	// chat message's author, or a cron job's stored requester) is known.
	// Suits a single-user deployment; leave empty on a shared one.
	Requester string `json:"requester,omitempty"`
}

// ProviderMetadata defines metadata key-value pairs attached to every LLM API request.
// Keys are built-in identifiers (sessionId, userId, tags) that OpenCode resolves at runtime.
// Values are the field names used in the metadata object sent to the API.
type ProviderMetadata struct {
	SessionID string `json:"sessionId,omitempty"`
	UserID    string `json:"userId,omitempty"`
	Tags      string `json:"tags,omitempty"`
}

// Provider defines configuration for an LLM provider.
type Provider struct {
	APIKey   string            `json:"apiKey"`
	Disabled bool              `json:"disabled"`
	BaseURL  string            `json:"baseURL"`
	Headers  map[string]string `json:"headers,omitempty"`
	Metadata *ProviderMetadata `json:"metadata,omitempty"`
}

// Data defines storage configuration.
type Data struct {
	Directory string `json:"directory,omitempty"`
}

// LSPConfig defines configuration for Language Server Protocol integration.
type LSPConfig struct {
	Disabled       bool              `json:"disabled"`
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	Extensions     []string          `json:"extensions,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Initialization any               `json:"initialization,omitempty"`
}

// TUIConfig defines the configuration for the Terminal User Interface.
type TUIConfig struct {
	Theme   string `json:"theme,omitempty"`
	VimMode bool   `json:"vimMode,omitempty"`
}

// ShellConfig defines the configuration for the shell used by the bash tool.
// ToolEnvConfig is the `toolEnv` block of .opencode.json.
type ToolEnvConfig struct {
	// Deny lists variable names, or shell-style globs such as "AWS_SECRET_*",
	// removed from every child process's inherited environment. It extends
	// toolenv.Builtin and OPENCODE_TOOL_ENV_DENY; it cannot shrink them.
	Deny []string `json:"deny,omitempty"`
}

type ShellConfig struct {
	Path string   `json:"path,omitempty"`
	Args []string `json:"args,omitempty"`
	// Interactive extends the built-in list of programs that are handed the
	// real terminal when run from the TUI's shell (`!`) mode instead of having
	// their output captured into the chat. Entries are matched
	// case-insensitively against the command's leading program name.
	Interactive []string `json:"interactive,omitempty"`
}

// ProviderType defines the type of session storage provider.
type ProviderType string

// Supported provider types
const (
	ProviderSQLite ProviderType = "sqlite"
	ProviderMySQL  ProviderType = "mysql"
)

// MySQLConfig defines MySQL-specific configuration.
type MySQLConfig struct {
	DSN                string `json:"dsn,omitempty"`
	Host               string `json:"host,omitempty"`
	Port               int    `json:"port,omitempty"`
	Database           string `json:"database,omitempty"`
	Username           string `json:"username,omitempty"`
	Password           string `json:"password,omitempty"`
	MaxConnections     int    `json:"maxConnections,omitempty"`
	MaxIdleConnections int    `json:"maxIdleConnections,omitempty"`
	ConnectionTimeout  int    `json:"connectionTimeout,omitempty"`
}

// SessionProviderConfig defines configuration for session storage.
type SessionProviderConfig struct {
	Type  ProviderType `json:"type,omitempty"`
	MySQL MySQLConfig  `json:"mysql,omitempty"`
}

// DefaultSessionCleanupMaxAge is the default max age for session cleanup (30 days).
const DefaultSessionCleanupMaxAge = 30 * 24 * time.Hour

// DefaultTaskStallThreshold is the default subagent stall threshold. Chosen to
// clear the largest single tool-call budget a healthy subagent can be silent
// inside — 3x the bash foreground hard cap (10m) and 6x the default MCP
// per-call budget (5m) — so no default deployment kills working tasks.
const DefaultTaskStallThreshold = 30 * time.Minute

// SessionCleanupConfig defines configuration for session cleanup.
type SessionCleanupConfig struct {
	// MaxAge is the maximum age of sessions before they are eligible for cleanup.
	// Supports Go duration strings (e.g. "720h") plus "d" for days and "y" for years.
	// Examples: "720h", "30d", "1y". Defaults to "30d" (720h).
	MaxAge string `json:"maxAge,omitempty"`
}

// SessionCleanupMaxAge returns the configured max age duration, or the default.
func (c *Config) SessionCleanupMaxAge() time.Duration {
	if c.SessionCleanup == nil || c.SessionCleanup.MaxAge == "" {
		return DefaultSessionCleanupMaxAge
	}
	d, err := ParseDurationExtended(c.SessionCleanup.MaxAge)
	if err != nil {
		logging.Warn("invalid sessionCleanup.maxAge, using default", "value", c.SessionCleanup.MaxAge, "error", err, "default", DefaultSessionCleanupMaxAge)
		return DefaultSessionCleanupMaxAge
	}
	return d
}

// BackgroundTasksConfig tunes background-task lifecycle policy.
type BackgroundTasksConfig struct {
	// StallThreshold is how long an async subagent task may persist no new
	// message on its own session before the runtime treats it as stalled and
	// kills it. Go duration string; "" uses DefaultTaskStallThreshold, and
	// "0" (or any non-positive value) disables detection entirely.
	//
	// It MUST exceed the largest single tool-call budget reachable in the
	// deployment, or healthy work gets killed mid-call: a subagent is
	// legitimately silent for as long as its longest blocking tool call.
	// Ceilings today are the bash foreground hard cap (10m) and the MCP
	// per-call budget (5m by default but raisable without limit via
	// mcpServers.<name>.callToolTimeoutSeconds).
	//
	// Applies to async subagent tasks only. bash and monitor tasks are
	// process-backed, so their liveness is definitional rather than
	// inferred — and a monitor polling an external source is SUPPOSED to sit
	// silent until its pattern matches.
	StallThreshold string `json:"stallThreshold,omitempty"`
}

// TaskStallThreshold returns the configured subagent stall threshold. A
// non-positive configured value returns 0, which disables stall detection.
func (c *Config) TaskStallThreshold() time.Duration {
	if c.BackgroundTasks == nil || c.BackgroundTasks.StallThreshold == "" {
		return DefaultTaskStallThreshold
	}
	d, err := time.ParseDuration(c.BackgroundTasks.StallThreshold)
	if err != nil {
		logging.Warn("invalid backgroundTasks.stallThreshold, using default",
			"value", c.BackgroundTasks.StallThreshold, "error", err, "default", DefaultTaskStallThreshold)
		return DefaultTaskStallThreshold
	}
	if d <= 0 {
		return 0
	}
	return d
}

// ParseDurationExtended extends time.ParseDuration with support for "d" (days) and "y" (years).
// Negative or zero durations are rejected.
func ParseDurationExtended(s string) (time.Duration, error) {
	if len(s) == 0 {
		return 0, fmt.Errorf("empty duration string")
	}
	var d time.Duration
	suffix := s[len(s)-1]
	switch suffix {
	case 'd':
		val, err := strconv.Atoi(s[:len(s)-1])
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		d = time.Duration(val) * 24 * time.Hour
	case 'y':
		val, err := strconv.Atoi(s[:len(s)-1])
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		d = time.Duration(val) * 365 * 24 * time.Hour
	default:
		var err error
		d, err = time.ParseDuration(s)
		if err != nil {
			return 0, err
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", s)
	}
	return d, nil
}

// SkillsConfig defines configuration for skills.
type SkillsConfig struct {
	Paths []string `json:"paths,omitempty"` // Custom skill paths

	// MaxDescriptionChars truncates each skill's description inside the
	// `skill` tool's <available_skills> listing. Skill metadata is preloaded
	// into every request, so an inventory of 100+ skills with unabridged
	// descriptions costs tens of thousands of tokens of tool schema. 0 means
	// "no truncation"; the loader defaults it to
	// DefaultSkillMaxDescriptionChars.
	MaxDescriptionChars int `json:"maxDescriptionChars,omitempty"`

	// MaxListingChars caps the whole <available_skills> block. Skills past the
	// cap are omitted from the listing (alphabetically last first, so the
	// outcome is stable across runs) and the block says how many. Omitted
	// skills stay loadable by name — the `skill` tool resolves against the
	// full registry, not the listing. 0 (the default) means unbounded: losing
	// a skill from the listing is worse than the tokens, so the hard cap is
	// opt-in. Prefer per-agent `permission.skill` rules, which shrink the
	// listing without hiding anything.
	MaxListingChars int `json:"maxListingChars,omitempty"`
}

// ListingScopeConfig scopes the `skill` tool's skill listing and the `task`
// tool's subagent listing per flow run. Each list holds path globs matched
// against an item's file location relative to the working directory, and may
// contain `${args.<path>}` tokens resolved from the run's args when a step
// agent is built. Matching items are listed in full, every other permitted
// item by name only. A list with an unresolved token does not apply, and
// agents outside a flow run are never scoped. See docs/skills.md.
type ListingScopeConfig struct {
	Skills    []string `json:"skills,omitempty"`
	Subagents []string `json:"subagents,omitempty"`
}

// CLIToolsConfig governs workspace-defined CLI tools: declarative manifests
// (`.agents/tools/<name>.yaml`) that wrap a host binary as a first-class tool
// with argv-only execution. Manifests are discovered from the project, the
// user's global directories and Paths; see docs/cli-tools.md.
type CLIToolsConfig struct {
	// Paths lists extra directories scanned (non-recursively) for manifests
	// after the project and global locations. Supports "~" and relative
	// paths (resolved against the working directory), as Skills.Paths does.
	Paths []string `json:"paths,omitempty"`
	// Disabled turns the feature off: no manifest is read and no CLI tool is
	// built, so agent toolsets are identical to a workspace without
	// manifests. OPENCODE_DISABLE_CLI_TOOLS=true is the environment
	// equivalent.
	Disabled bool `json:"disabled,omitempty"`
	// Timeout is the per-call timeout a manifest inherits when it sets no
	// `timeout`: a Go duration ("90s", "2m") or a number of seconds. The
	// built-in default is 2m. OPENCODE_CLI_TOOLS_TIMEOUT overrides it. The
	// same value applies to the native tools and to `opencode tools serve`.
	Timeout string `json:"timeout,omitempty"`
	// MaxTimeout caps the per-call `timeout` parameter for manifests that
	// set no `maxTimeout`; same format, built-in default 10m, never below
	// Timeout. OPENCODE_CLI_TOOLS_MAX_TIMEOUT overrides it.
	MaxTimeout string `json:"maxTimeout,omitempty"`
	// MaxOutputBytes is the output cap a manifest inherits when it sets no
	// `maxOutputBytes`. A positive value caps the output kept in the model
	// context (the rest is spilled to a file and replaced by a head+tail
	// preview, as for webFetch.maxOutputBytes and the MCP
	// callToolMaxOutputBytes); a negative value disables the cap; zero or
	// omitted keeps the built-in 50KB. OPENCODE_CLI_TOOLS_MAX_OUTPUT_BYTES
	// overrides it.
	MaxOutputBytes int `json:"maxOutputBytes,omitempty"`
}

// WebSearchProvider defines configuration for a single web search provider.
type WebSearchProvider struct {
	BaseURL     string `json:"baseUrl"`               // Full URL to POST search queries to (required)
	APIKey      string `json:"apiKey,omitempty"`      // Per-provider API key or "env:VAR_NAME"; falls back to LOCAL_ENDPOINT_API_KEY
	Description string `json:"description,omitempty"` // Human-readable description shown to LLM; defaults generated in code
}

// WebSearchConfig defines configuration for web search providers.
type WebSearchConfig struct {
	Providers map[string]WebSearchProvider `json:"providers"`
}

// WebFetchConfig defines configuration for the webfetch tool.
type WebFetchConfig struct {
	// MaxOutputBytes caps the size, in bytes, of a single webfetch call's
	// content kept in the model context. A positive value is used as the
	// cap; a negative value disables the cap entirely (unbounded output);
	// zero or omitted falls back to the built-in default (50KB). Content
	// over the cap is spilled to the process scratch directory and replaced
	// by a head+tail preview naming the file — see
	// openspec/specs/webfetch-output-limit/spec.md.
	MaxOutputBytes int `json:"maxOutputBytes,omitempty"`
}

// PermissionConfig defines permission configuration.
// Each tool key maps to either a simple string ("allow"/"deny"/"ask")
// or an object with glob pattern keys (e.g., {"*": "ask", "git *": "allow"}).
type PermissionConfig struct {
	Skill map[string]string `json:"skill,omitempty"` // Deprecated: use Rules instead
	Rules map[string]any    `json:"rules,omitempty"` // tool name -> "allow" | {"pattern": "action"}
}

type MemoryConfig struct {
	Enabled   bool   `json:"enabled,omitempty"`
	Directory string `json:"directory,omitempty"`
	ProjectID string `json:"projectID,omitempty"`
}

// MemoryHomeEnv selects the memory root per launch, like CLAUDE_CONFIG_DIR
// selects a Claude Code profile. mem-sync reads the same variable, so both
// tools address the same store.
const MemoryHomeEnv = "AGENTS_MEMORY_HOME"

// MemoryDirectory resolves the memory root: AGENTS_MEMORY_HOME, then
// memory.directory, then ~/.agents/memory. A "~" path whose home directory
// cannot be resolved is an error rather than a path under WorkingDir, so the
// store never lands inside the checkout.
func (c *Config) MemoryDirectory() (string, error) {
	directory := "~/.agents/memory"
	if c.Memory != nil && c.Memory.Directory != "" {
		directory = c.Memory.Directory
	}
	if env := os.Getenv(MemoryHomeEnv); env != "" {
		directory = env
	}
	if directory == "~" || strings.HasPrefix(directory, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", fmt.Errorf("memory directory %q: cannot resolve home directory: %v", directory, err)
		}
		directory = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(directory, "~"), "/"))
	}
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(c.WorkingDir, directory)
	}
	return directory, nil
}

// Config is the main configuration structure for the application.
type Config struct {
	MCPComposition *MCPCompositionConfig             `json:"mcpComposition,omitempty"`
	Memory         *MemoryConfig                     `json:"memory,omitempty"`
	Data           Data                              `json:"data"`
	WorkingDir     string                            `json:"wd,omitempty"`
	MCPServers     map[string]MCPServer              `json:"mcpServers,omitempty"`
	Providers      map[models.ModelProvider]Provider `json:"providers,omitempty"`
	LSP            map[string]LSPConfig              `json:"lsp,omitempty"`
	Agents         map[AgentName]Agent               `json:"agents,omitempty"`
	Debug          bool                              `json:"debug,omitempty"`
	DebugLSP       bool                              `json:"debugLSP,omitempty"`
	ContextPaths   []string                          `json:"contextPaths,omitempty"`
	// AgentPaths lists custom directories to scan for markdown agent
	// definitions (*.md) at startup, mirroring Skills.Paths. Supports "~"
	// for the home directory and relative paths (resolved against the
	// working directory). Custom-path agents have the lowest precedence
	// among discovery sources — see internal/agent/registry.go.
	AgentPaths []string `json:"agentPaths,omitempty"`
	// FlowPaths lists custom directories to scan for flow YAML
	// definitions (*.yaml / *.yml) at startup, mirroring AgentPaths.
	// Supports "~" for the home directory and relative paths (resolved
	// against the working directory). Flows discovered here get a
	// namespaced ID `<parent-dir-basename>/<file-basename>` — e.g.
	// /workspace/id/flows/fix-failing-tests.yaml → `id/fix-failing-tests`
	// — so they can never collide with or shadow a built-in (slash-free)
	// flow ID. See internal/flow/registry.go.
	FlowPaths []string    `json:"flowPaths,omitempty"`
	TUI       TUIConfig   `json:"tui"`
	Shell     ShellConfig `json:"shell,omitempty"`
	// ToolEnv names environment variables that the processes opencode starts
	// must not inherit, on top of the built-in engine secrets. See
	// internal/toolenv and openspec/specs/tool-process-environment/spec.md.
	ToolEnv            ToolEnvConfig         `json:"toolEnv,omitempty"`
	AutoCompact        bool                  `json:"autoCompact,omitempty"`
	DisableLSPDownload bool                  `json:"disableLSPDownload,omitempty"`
	SessionProvider    SessionProviderConfig `json:"sessionProvider,omitempty"`
	Skills             *SkillsConfig         `json:"skills,omitempty"`
	// ListingScope scopes skill and subagent listings per flow run.
	ListingScope *ListingScopeConfig `json:"listingScope,omitempty"`
	// CLITools configures workspace-defined CLI tools (docs/cli-tools.md).
	CLITools   *CLIToolsConfig   `json:"cliTools,omitempty"`
	Permission *PermissionConfig `json:"permission,omitempty"`
	WebSearch  *WebSearchConfig  `json:"webSearch,omitempty"`
	WebFetch   *WebFetchConfig   `json:"webFetch,omitempty"`
	MaxTurns   int               `json:"maxTurns,omitempty"`
	// ToolCallTimeoutSeconds is the default per-tool-call bound of the agent
	// loop. Nil means DefaultToolCallTimeoutSeconds; 0 disables it.
	ToolCallTimeoutSeconds *int `json:"toolCallTimeoutSeconds,omitempty"`
	// StructOutputSchemaDelivery selects where a flow step's output JSON
	// Schema is placed in the request: "message" (default) keeps the
	// struct_output tool definition invariant and ships the schema in the
	// message tail, so consecutive steps of one agent share a cached prefix;
	// "tool" restores the pre-GENAI-325 behavior of splaying the schema into
	// the tool's parameters. Overridable per agent. See
	// openspec/specs/struct-output-schema-delivery/spec.md.
	StructOutputSchemaDelivery string                 `json:"structOutputSchemaDelivery,omitempty"`
	Telemetry                  *TelemetryConfig       `json:"telemetry,omitempty"`
	SessionCleanup             *SessionCleanupConfig  `json:"sessionCleanup,omitempty"`
	BackgroundTasks            *BackgroundTasksConfig `json:"backgroundTasks,omitempty"`
	Router                     *bridge.Config         `json:"router,omitempty"`
	// Hooks is the Claude-Code-compatible PreToolUse / PostToolUse
	// subprocess hook map. Keys are event names (`PreToolUse`,
	// `PostToolUse`); values are matcher groups whose entries fire as
	// POSIX subprocesses with JSON over stdio. Loaded once at process
	// startup; restart required to pick up edits. Same shape as the
	// `hooks` block in Claude Code's `settings.json` so plugin authors
	// can copy-paste between hosts. See docs/hooks.md and
	// openspec/specs/hook-runtime/spec.md.
	Hooks map[string][]hooks.MatcherGroup `json:"hooks,omitempty"`
	// ContextDiscovery governs nested context file discovery (progressive
	// context disclosure): the walk below WorkingDir, the manifest, and the
	// injection byte budgets. Deliberately NOT named `context` — the agent
	// and flow-step `context` objects have entirely different fields.
	// Always non-nil after viper.Unmarshal (setDefaults seeds every key).
	ContextDiscovery *contextfile.DiscoveryConfig `json:"contextDiscovery,omitempty"`
	// CustomModels defines Bedrock models outside the compiled catalog;
	// Load registers them before validating agents (custom_models.go).
	CustomModels []CustomModel `json:"customModels,omitempty"`
}

// Application constants
const (
	defaultDataDirectory = ".opencode"
	defaultLogLevel      = "info"
	appName              = "opencode"

	MaxTokensFallbackDefault = 4096

	// DefaultSkillMaxDescriptionChars bounds a single skill's description in
	// the `skill` tool's <available_skills> listing. Measured against a real
	// 138-skill corpus the description lengths were p50 423 / p90 699 / max
	// 998 chars, so 500 leaves the median untouched, trims the tail that
	// dominates the block, and stays well clear of the 1024-char frontmatter
	// limit authors write against. Truncation keeps the head of the
	// description, so authors should front-load the trigger terms.
	DefaultSkillMaxDescriptionChars = 500
)

var defaultContextPaths = []string{
	".github/copilot-instructions.md",
	".cursorrules",
	".cursor/rules/",
	"CLAUDE.md",
	"CLAUDE.local.md",
	"opencode.md",
	"opencode.local.md",
	"OpenCode.md",
	"OpenCode.local.md",
	"OPENCODE.md",
	"OPENCODE.local.md",
	"AGENTS.local.md",
	"AGENTS.md",
}

// for testability, TODO: extend with other methods when needed
type Configurator interface {
	WorkingDirectory() string
}

// Global configuration instance
var cfg *Config

// Reset clears the global configuration, allowing Load to be called again.
// This is intended for use in tests only.
func Reset() {
	cfg = nil
	toolenv.SetConfigured(nil)
	models.UnregisterCustomModels()
}

// Load initializes the configuration from environment variables and config files.
// If debug is true, debug mode is enabled and log level is set to debug.
// It returns an error if configuration loading fails.
func Load(workingDir string, debug bool) (*Config, error) {
	if cfg != nil {
		return cfg, nil
	}
	loaded := false
	defer func() {
		if !loaded {
			cfg = nil
			models.UnregisterCustomModels()
		}
	}()

	cfg = &Config{
		WorkingDir: workingDir,
		MCPServers: make(map[string]MCPServer),
		Providers:  make(map[models.ModelProvider]Provider),
		LSP:        make(map[string]LSPConfig),
	}

	resetSecretNameWarnings()
	configureViper()
	setDefaults(debug)

	// Read global config
	if err := readConfig(viper.ReadInConfig()); err != nil {
		return nil, err
	}

	// Load and merge local config
	if err := mergeLocalConfig(workingDir); err != nil {
		return nil, err
	}

	setProviderDefaults()

	// Apply configuration to the struct
	if err := viper.Unmarshal(cfg); err != nil {
		// Decoder errors may quote resolved environment values. Keep them
		// out of diagnostics, since any field can now contain a secret.
		return nil, fmt.Errorf("failed to unmarshal config: check configuration field types")
	}
	if daemonmode.Enabled() {
		selected := models.DaemonProvider()
		if selected == "" {
			return nil, fmt.Errorf("invalid OPENCODE_DAEMON_PROVIDER")
		}
		if selected == models.ProviderKimi {
			p, ok := cfg.Providers[selected]
			if !ok || p.Disabled || !daemonmode.ValidGateway(p.BaseURL, p.APIKey, p.Headers) {
				return nil, fmt.Errorf("daemon Kimi requires the configured gateway and virtual key")
			}
		}
		for name, p := range cfg.Providers {
			if name != selected {
				p.Disabled = true
				p.APIKey = ""
				cfg.Providers[name] = p
			}
		}
	}
	// Before anything can start a child process, and before validation so a
	// config that fails validation still filters.
	toolenv.SetConfigured(cfg.ToolEnv.Deny)

	// Viper uses "." as a key delimiter, which mangles map keys containing
	// dots (e.g., "~/.openai/*" becomes nested {"~/": {"openai/*": ...}}).
	// Re-flatten any nested maps in permission configs back to dot-joined keys.
	fixPermissionKeys(cfg)

	applyDefaultValues()
	defaultLevel := slog.LevelInfo
	if cfg.Debug {
		defaultLevel = slog.LevelDebug
	}
	if os.Getenv("OPENCODE_DEV_DEBUG") == "true" {
		loggingFile := fmt.Sprintf("%s/%s", cfg.Data.Directory, "debug.log")
		messagesPath := fmt.Sprintf("%s/%s", cfg.Data.Directory, "messages")

		// if file does not exist create it
		if _, err := os.Stat(loggingFile); os.IsNotExist(err) {
			if err := os.MkdirAll(cfg.Data.Directory, 0o755); err != nil {
				return cfg, fmt.Errorf("failed to create directory: %w", err)
			}
			if _, err := os.Create(loggingFile); err != nil {
				return cfg, fmt.Errorf("failed to create log file: %w", err)
			}
		}

		if _, err := os.Stat(messagesPath); os.IsNotExist(err) {
			if err := os.MkdirAll(messagesPath, 0o756); err != nil {
				return cfg, fmt.Errorf("failed to create directory: %w", err)
			}
		}
		logging.MessageDir = messagesPath

		sloggingFileWriter, err := os.OpenFile(loggingFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
		if err != nil {
			return cfg, fmt.Errorf("failed to open log file: %w", err)
		}
		// Configure logger
		logger := slog.New(slog.NewTextHandler(sloggingFileWriter, &slog.HandlerOptions{
			Level: defaultLevel,
		}))
		slog.SetDefault(logger)
	} else {
		// Configure logger
		logger := slog.New(slog.NewTextHandler(logging.NewWriter(), &slog.HandlerOptions{
			Level: defaultLevel,
		}))
		slog.SetDefault(logger)
	}
	flushSecretNameWarnings()

	// Config-defined models join the catalog before anything resolves a
	// model id against it, agent validation first.
	if err := registerCustomModels(cfg); err != nil {
		return cfg, fmt.Errorf("config validation failed: %w", err)
	}

	// Validate configuration
	if err := Validate(); err != nil {
		return cfg, fmt.Errorf("config validation failed: %w", err)
	}

	if cfg.Agents == nil {
		cfg.Agents = make(map[AgentName]Agent)
	}

	// Backward compatibility: migrate old agent names
	migrateOldAgentNames()

	// Override the max tokens for descriptor agent
	if desc, ok := cfg.Agents[AgentDescriptor]; ok {
		desc.MaxTokens = 80
		cfg.Agents[AgentDescriptor] = desc
	}
	loaded = true
	return cfg, nil
}

// fixPermissionKeys repairs map keys that viper's dot-delimiter mangled.
// For example, {"~/.openai/*": "deny"} becomes {"~/": {"openai/*": "deny"}}
// after viper.Unmarshal. This function flattens those nested maps back into
// dot-joined keys.
func fixPermissionKeys(cfg *Config) {
	for name, agent := range cfg.Agents {
		if agent.Permission != nil {
			agent.Permission = flattenPermissionMap(agent.Permission)
			cfg.Agents[name] = agent
		}
	}
	if cfg.Permission != nil && cfg.Permission.Rules != nil {
		cfg.Permission.Rules = flattenPermissionMap(cfg.Permission.Rules)
	}
}

// flattenPermissionMap flattens nested maps created by viper's dot-key splitting.
// Top-level structure: tool name → value (string or pattern map).
// Only the inner pattern maps need flattening since tool names (read, bash, etc.)
// don't contain dots.
func flattenPermissionMap(perms map[string]any) map[string]any {
	result := make(map[string]any, len(perms))
	for toolName, value := range perms {
		switch v := value.(type) {
		case map[string]any:
			result[toolName] = flattenPatternMap(v)
		default:
			result[toolName] = value
		}
	}
	return result
}

// flattenPatternMap flattens a single pattern map. If a value is itself a
// nested map (from viper splitting on "."), the keys are joined with ".".
func flattenPatternMap(patterns map[string]any) map[string]any {
	result := make(map[string]any, len(patterns))
	for k, v := range patterns {
		switch inner := v.(type) {
		case map[string]any:
			// Viper split a dotted key — rejoin: "~/" + "." + "openai/*"
			for innerK, innerV := range flattenPatternMap(inner) {
				result[k+"."+innerK] = innerV
			}
		default:
			result[k] = v
		}
	}
	return result
}

// configureViper sets up viper's configuration paths and environment variables.
func configureViper() {
	viper.SetOptions(loadConfigDecoderOption())
	configureViperInstance(viper.GetViper())
}

func configureViperInstance(v *viper.Viper) {
	v.SetConfigName(fmt.Sprintf(".%s", appName))
	v.SetConfigType("json")
	// With an active profile, profile-scoped dirs win; the default locations
	// stay as fallback (a profile without its own file reads the base config).
	for _, dir := range ProfileConfigDirs() {
		v.AddConfigPath(dir)
	}
	v.AddConfigPath("$HOME")
	v.AddConfigPath(fmt.Sprintf("$XDG_CONFIG_HOME/%s", appName))
	v.AddConfigPath(fmt.Sprintf("$HOME/.config/%s", appName))
	v.SetEnvPrefix(strings.ToUpper(appName))
	v.AutomaticEnv()
}

// setDefaults configures default values for configuration options.
func setDefaults(debug bool) {
	viper.SetDefault("data.directory", defaultDataDirectory)
	viper.SetDefault("contextPaths", defaultContextPaths)
	// Nested context discovery is on by default: the manifest costs ~1
	// line per discovered file and repos without nested context files see
	// a byte-identical prompt. Defaults here keep Config.ContextDiscovery
	// non-nil after Unmarshal.
	viper.SetDefault("contextDiscovery.enabled", true)
	viper.SetDefault("contextDiscovery.maxFiles", contextfile.DefaultDiscoveryMaxFiles)
	viper.SetDefault("contextDiscovery.maxDepth", contextfile.DefaultDiscoveryMaxDepth)
	viper.SetDefault("contextDiscovery.maxFileBytes", contextfile.DefaultDiscoveryMaxFileBytes)
	viper.SetDefault("contextDiscovery.maxSessionBytes", contextfile.DefaultDiscoveryMaxSessionBytes)
	viper.SetDefault("tui.theme", "opencode")
	viper.SetDefault("autoCompact", true)
	// Bounding each description is safe (nothing disappears), so it is on by
	// default; the whole-block cap drops skills from the listing, so it stays
	// off until an operator asks for it.
	viper.SetDefault("skills.maxDescriptionChars", DefaultSkillMaxDescriptionChars)
	viper.SetDefault("skills.maxListingChars", 0)

	// LSP download control
	if v := os.Getenv("OPENCODE_DISABLE_LSP_DOWNLOAD"); v == "true" || v == "1" {
		viper.Set("disableLSPDownload", true)
	}

	// Set default shell from environment or fallback to /bin/bash
	shellPath := os.Getenv("SHELL")
	if shellPath == "" {
		shellPath = "/bin/bash"
	}
	viper.SetDefault("shell.path", shellPath)
	viper.SetDefault("shell.args", []string{"-l"})

	// Session provider defaults
	viper.SetDefault("sessionProvider.type", "sqlite")
	viper.SetDefault("sessionProvider.mysql.port", 3306)
	viper.SetDefault("sessionProvider.mysql.maxConnections", 10)
	viper.SetDefault("sessionProvider.mysql.maxIdleConnections", 5)
	viper.SetDefault("sessionProvider.mysql.connectionTimeout", 30)

	// Environment variable overrides for session provider
	if providerType := os.Getenv("OPENCODE_SESSION_PROVIDER_TYPE"); providerType != "" {
		viper.Set("sessionProvider.type", providerType)
	}
	if mysqlDSN := os.Getenv("OPENCODE_MYSQL_DSN"); mysqlDSN != "" {
		viper.Set("sessionProvider.mysql.dsn", mysqlDSN)
	}

	if debug {
		viper.SetDefault("debug", true)
		viper.Set("log.level", "debug")
	} else {
		viper.SetDefault("debug", false)
		viper.SetDefault("log.level", defaultLogLevel)
	}
}

// setProviderDefaults configures LLM provider defaults based on provider provided by
// environment variables and configuration file.
func setProviderDefaults() {
	if daemonmode.Enabled() {
		for _, name := range []AgentName{AgentCoder, AgentSummarizer, AgentExplorer, AgentDescriptor} {
			viper.SetDefault("agents."+string(name)+".model", models.DaemonModel())
		}
		return
	}
	// Set all API keys we can find in the environment
	// Note: Viper does not default if the json apiKey is ""
	if apiKey := os.Getenv("ANTHROPIC_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.anthropic.apiKey", apiKey)
	}
	if apiKey := os.Getenv("OPENAI_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.openai.apiKey", apiKey)
	}
	if apiKey := os.Getenv("GEMINI_API_KEY"); apiKey != "" {
		viper.SetDefault("providers.gemini.apiKey", apiKey)
	}
	if project := os.Getenv("VERTEXAI_PROJECT"); project != "" {
		viper.SetDefault("providers.vertexai.project", project)
	}
	if localtion := os.Getenv("VERTEXAI_LOCATION"); localtion != "" {
		viper.SetDefault("providers.vertexai.location", localtion)
	}
	if hasYandexCloudCredentials() {
		viper.SetDefault("providers.yandexcloud.apiKey", os.Getenv("YANDEXCLOUD_API_KEY"))
	}
	if apiKey := kimiAPIKeyFromEnv(); apiKey != "" {
		viper.SetDefault("providers.kimi.apiKey", apiKey)
	}

	// Use this order to set the default models
	// 1. Anthropic
	// 2. OpenAI
	// 3. Google Gemini
	// 4. AWS Bedrock
	// 5. Google Cloud VertexAI
	// 6. Kimi (Moonshot)

	// Anthropic configuration
	if key := viper.GetString("providers.anthropic.apiKey"); strings.TrimSpace(key) != "" {
		viper.SetDefault("agents.coder.model", models.Claude5Sonnet)
		viper.SetDefault("agents.summarizer.model", models.Claude5Sonnet)
		viper.SetDefault("agents.explorer.model", models.Claude5Sonnet)
		viper.SetDefault("agents.descriptor.model", models.Claude5Sonnet)
		viper.SetDefault("agents.workhorse.model", models.Claude5Sonnet)
		viper.SetDefault("agents.hivemind.model", models.Claude5Sonnet)
		return
	}

	// OpenAI configuration
	if key := viper.GetString("providers.openai.apiKey"); strings.TrimSpace(key) != "" {
		viper.SetDefault("agents.coder.model", models.GPT62Sol)
		viper.SetDefault("agents.summarizer.model", models.GPT62Sol)
		viper.SetDefault("agents.explorer.model", models.GPT62Sol)
		viper.SetDefault("agents.descriptor.model", models.GPT62Sol)
		viper.SetDefault("agents.workhorse.model", models.GPT62Sol)
		viper.SetDefault("agents.hivemind.model", models.GPT62Sol)
		return
	}

	// Google Gemini configuration
	if key := viper.GetString("providers.gemini.apiKey"); strings.TrimSpace(key) != "" {
		viper.SetDefault("agents.coder.model", models.Gemini30Pro)
		viper.SetDefault("agents.summarizer.model", models.Gemini30Pro)
		viper.SetDefault("agents.explorer.model", models.Gemini30Flash)
		viper.SetDefault("agents.descriptor.model", models.Gemini30Flash)
		viper.SetDefault("agents.workhorse.model", models.Gemini30Pro)
		viper.SetDefault("agents.hivemind.model", models.Gemini30Pro)
		return
	}

	// AWS Bedrock configuration
	if hasAWSCredentials() {
		viper.SetDefault("agents.coder.model", models.BedrockEUOpus46)
		viper.SetDefault("agents.summarizer.model", models.BedrockEUSonnet46)
		viper.SetDefault("agents.explorer.model", models.BedrockEUSonnet46)
		viper.SetDefault("agents.descriptor.model", models.BedrockEUSonnet46)
		viper.SetDefault("agents.workhorse.model", models.BedrockEUSonnet46)
		viper.SetDefault("agents.hivemind.model", models.BedrockEUOpus46)
		return
	}

	// Google Cloud VertexAI configuration
	if hasVertexAICredentials() {
		viper.SetDefault("agents.coder.model", models.VertexAIOpus46)
		viper.SetDefault("agents.summarizer.model", models.VertexAISonnet46)
		viper.SetDefault("agents.explorer.model", models.VertexAISonnet46)
		viper.SetDefault("agents.descriptor.model", models.VertexAISonnet46)
		viper.SetDefault("agents.workhorse.model", models.VertexAISonnet46)
		viper.SetDefault("agents.hivemind.model", models.VertexAIOpus46)
		return
	}

	// Kimi (Moonshot) configuration
	if key := viper.GetString("providers.kimi.apiKey"); strings.TrimSpace(key) != "" {
		viper.SetDefault("agents.coder.model", models.KimiK3)
		viper.SetDefault("agents.summarizer.model", models.KimiK3)
		viper.SetDefault("agents.explorer.model", models.KimiK3)
		viper.SetDefault("agents.descriptor.model", models.KimiK3)
		viper.SetDefault("agents.workhorse.model", models.KimiK3)
		viper.SetDefault("agents.hivemind.model", models.KimiK3)
		return
	}
}

// kimiAPIKeyFromEnv resolves the Kimi (Moonshot) API key: MOONSHOT_API_KEY
// is Moonshot's documented variable; KIMI_API_KEY is accepted as an alias.
func kimiAPIKeyFromEnv() string {
	if key := os.Getenv("MOONSHOT_API_KEY"); key != "" {
		return key
	}
	return os.Getenv("KIMI_API_KEY")
}

// hasAWSCredentials checks if AWS credentials are available in the environment.
func hasAWSCredentials() bool {
	// Check for explicit AWS credentials
	if os.Getenv("AWS_ACCESS_KEY_ID") != "" && os.Getenv("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}

	// Check for AWS profile
	if os.Getenv("AWS_PROFILE") != "" || os.Getenv("AWS_DEFAULT_PROFILE") != "" {
		return true
	}

	// Check for AWS region
	if os.Getenv("AWS_REGION") != "" || os.Getenv("AWS_DEFAULT_REGION") != "" {
		return true
	}

	// Check if running on EC2 with instance profile
	if os.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "" ||
		os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" {
		return true
	}

	return false
}

// hasYandexCloudCredentials checks if YandexCloud credentials are available in the environment.
func hasYandexCloudCredentials() bool {
	return os.Getenv("YANDEXCLOUD_API_KEY") != "" && os.Getenv("YANDEXCLOUD_FOLDER_ID") != ""
}

// hasVertexAICredentials checks if VertexAI credentials are available in the environment.
func hasVertexAICredentials() bool {
	// Check for explicit VertexAI parameters
	if os.Getenv("VERTEXAI_PROJECT") != "" && os.Getenv("VERTEXAI_LOCATION") != "" {
		return true
	}
	// Check for Google Cloud project and location
	if os.Getenv("GOOGLE_CLOUD_PROJECT") != "" && (os.Getenv("GOOGLE_CLOUD_REGION") != "" || os.Getenv("GOOGLE_CLOUD_LOCATION") != "") {
		return true
	}
	return false
}

// migrateOldAgentNames migrates deprecated agent names to new names.
func migrateOldAgentNames() {
	if cfg.Agents == nil {
		return
	}
	// Migrate "task" -> "explorer"
	if agent, ok := cfg.Agents["task"]; ok {
		if _, exists := cfg.Agents[AgentExplorer]; !exists {
			cfg.Agents[AgentExplorer] = agent
		}
		delete(cfg.Agents, "task")
		logging.Warn("agent name 'task' is deprecated, use 'explorer' instead")
	}
	// Migrate "title" -> "descriptor"
	if agent, ok := cfg.Agents["title"]; ok {
		if _, exists := cfg.Agents[AgentDescriptor]; !exists {
			cfg.Agents[AgentDescriptor] = agent
		}
		delete(cfg.Agents, "title")
		logging.Warn("agent name 'title' is deprecated, use 'descriptor' instead")
	}
}

// readConfig handles the result of reading a configuration file.
func readConfig(err error) error {
	if err == nil {
		return nil
	}

	// It's okay if the config file doesn't exist
	if _, ok := err.(viper.ConfigFileNotFoundError); ok {
		return nil
	}

	return fmt.Errorf("failed to read config: %w", err)
}

// mergeLocalConfig loads and merges configuration from the local directory.
func mergeLocalConfig(workingDir string) error {
	return mergeLocalConfigInto(viper.GetViper(), workingDir, loadConfigDecoderOption())
}

func mergeLocalConfigInto(v *viper.Viper, workingDir string, decoder viper.Option) error {
	local := viper.NewWithOptions(decoder)
	local.SetConfigName(fmt.Sprintf(".%s", appName))
	local.SetConfigType("json")
	local.AddConfigPath(workingDir)

	// Merge local config if it exists
	if err := readConfig(local.ReadInConfig()); err != nil {
		return fmt.Errorf("failed to read project config: %w", err)
	}
	return v.MergeConfigMap(local.AllSettings())
}

// applyDefaultValues sets default values for configuration fields that need processing.
func applyDefaultValues() {
	// Set default MCP type if not specified
	for k, v := range cfg.MCPServers {
		if v.Type == "" {
			v.Type = MCPStdio
			cfg.MCPServers[k] = v
		}
	}
}

// ValidCompactionThreshold reports whether v is a usable per-agent
// compactionThreshold: a fraction of the context window in (0, 1].
func ValidCompactionThreshold(v float64) bool {
	return v > 0 && v <= 1
}

func validChatEffort(model models.Model, effort string) bool {
	if model.Provider == models.ProviderLocal {
		switch strings.ToLower(effort) {
		case "low", "medium", "high":
			return true
		}
		return false
	}
	return models.ValidateReasoningEffort(model, effort) == nil
}

// It validates model IDs and providers, ensuring they are supported.
func validateAgent(cfg *Config, name AgentName, agent Agent) error {
	if err := ValidateAgentPromptSource(string(name), agent.Prompt != "", agent.LangfusePromptPath); err != nil {
		return err
	}
	if err := ValidateAgentToolsSource(string(name), len(agent.Tools) > 0, len(agent.AllowTools) > 0); err != nil {
		return err
	}
	// Checked before the model checks below: several of them return early,
	// and an out-of-range threshold must never reach the agent loop.
	if agent.CompactionThreshold != 0 && !ValidCompactionThreshold(agent.CompactionThreshold) {
		logging.Warn("invalid compactionThreshold, must be in (0, 1]; using the default",
			"agent", name,
			"compaction_threshold", agent.CompactionThreshold)
		updatedAgent := cfg.Agents[name]
		updatedAgent.CompactionThreshold = 0
		cfg.Agents[name] = updatedAgent
	}
	if agent.SummarizerMaxInputTokens < 0 {
		logging.Warn("invalid summarizerMaxInputTokens, must be positive; ignoring it",
			"agent", name,
			"summarizer_max_input_tokens", agent.SummarizerMaxInputTokens)
		updatedAgent := cfg.Agents[name]
		updatedAgent.SummarizerMaxInputTokens = 0
		cfg.Agents[name] = updatedAgent
	}
	if agent.MaxParallelTasks < 0 {
		logging.Warn("invalid maxParallelTasks, must not be negative; treating as unlimited",
			"agent", name,
			"max_parallel_tasks", agent.MaxParallelTasks)
		updatedAgent := cfg.Agents[name]
		updatedAgent.MaxParallelTasks = 0
		cfg.Agents[name] = updatedAgent
	}
	if sc, ok := ValidSelfCompact(agent.SelfCompact); !ok {
		logging.Warn("invalid selfCompact.minTokens, must not be negative; using no floor",
			"agent", name,
			"min_tokens", agent.SelfCompact.MinTokens)
		updatedAgent := cfg.Agents[name]
		updatedAgent.SelfCompact = sc
		cfg.Agents[name] = updatedAgent
	}

	if !ValidDynamicFlow(agent.DynamicFlow) {
		return fmt.Errorf("agent %s: invalid dynamicFlow settings: check flowComplexity and namedFlows (unique, nonempty exact IDs)", name)
	}

	// Check if model exists
	model, modelExists := models.SupportedModels[agent.Model]
	if !modelExists {
		logging.Warn("unsupported model configured, reverting to default",
			"agent", name,
			"configured_model", agent.Model)

		// Set default model based on available providers
		if setDefaultModelForAgent(name) {
			logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
		} else {
			return fmt.Errorf("no valid provider available for agent %s", name)
		}
		return nil
	}

	// Check if provider for the model is configured
	provider := model.Provider
	providerCfg, providerExists := cfg.Providers[provider]

	if !provider.AllowedInRuntime() {
		return fmt.Errorf("daemon agent %s selects disabled provider %s; required provider: %s", name, provider, models.DaemonProvider())
	}
	if !providerExists {
		// Provider not configured, check if we have environment variables
		apiKey := getProviderAPIKey(provider)
		if apiKey == "" {
			logging.Warn("provider not configured for model, reverting to default",
				"agent", name,
				"model", agent.Model,
				"provider", provider)

			// Set default model based on available providers
			if setDefaultModelForAgent(name) {
				logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
			} else {
				return fmt.Errorf("no valid provider available for agent %s", name)
			}
		} else {
			// Add provider with API key from environment
			cfg.Providers[provider] = Provider{
				APIKey: apiKey,
			}
			logging.Info("added provider from environment", "provider", provider)
		}
	} else if providerCfg.Disabled || providerCfg.APIKey == "" {
		// Provider is disabled or has no API key
		logging.Warn("provider is disabled or has no API key, reverting to default",
			"agent", name,
			"model", agent.Model,
			"provider", provider)

		// Set default model based on available providers
		if setDefaultModelForAgent(name) {
			logging.Info("set default model for agent", "agent", name, "model", cfg.Agents[name].Model)
		} else {
			return fmt.Errorf("no valid provider available for agent %s", name)
		}
	}

	// Validate maxTurns
	if agent.MaxTurns < 0 {
		logging.Warn("invalid maxTurns, resetting to default",
			"agent", name,
			"maxTurns", agent.MaxTurns)
		updatedAgent := cfg.Agents[name]
		updatedAgent.MaxTurns = 0
		cfg.Agents[name] = updatedAgent
	}

	// Validate max tokens
	if agent.MaxTokens <= 0 {
		logging.Warn("invalid max tokens, setting to default",
			"agent", name,
			"model", agent.Model,
			"max_tokens", agent.MaxTokens)

		// Update the agent with default max tokens
		updatedAgent := cfg.Agents[name]
		if model.DefaultMaxTokens > 0 {
			updatedAgent.MaxTokens = model.DefaultMaxTokens
		} else {
			updatedAgent.MaxTokens = MaxTokensFallbackDefault
		}
		cfg.Agents[name] = updatedAgent
	} else if model.ContextWindow > 0 && agent.MaxTokens > model.ContextWindow/2 {
		// Ensure max tokens doesn't exceed half the context window (reasonable limit)
		logging.Warn("max tokens exceeds half the context window, adjusting",
			"agent", name,
			"model", agent.Model,
			"max_tokens", agent.MaxTokens,
			"context_window", model.ContextWindow)

		// Update the agent with adjusted max tokens
		updatedAgent := cfg.Agents[name]
		updatedAgent.MaxTokens = model.ContextWindow / 2
		cfg.Agents[name] = updatedAgent
	}

	// Validate reasoning effort for models that support reasoning
	if (model.CanReason && provider == models.ProviderOpenAI) || provider == models.ProviderLocal {
		if agent.ReasoningEffort == "" {
			// Set default reasoning effort for models that support it
			logging.Info("setting default reasoning effort for model that supports reasoning",
				"agent", name,
				"model", agent.Model)

			// Update the agent with default reasoning effort
			updatedAgent := cfg.Agents[name]
			updatedAgent.ReasoningEffort = "medium"
			cfg.Agents[name] = updatedAgent
		} else if !validChatEffort(model, agent.ReasoningEffort) {
			logging.Warn("invalid reasoning effort, setting to medium",
				"agent", name, "model", agent.Model, "reasoning_effort", agent.ReasoningEffort)
			updatedAgent := cfg.Agents[name]
			updatedAgent.ReasoningEffort = models.ReasoningEffortMedium
			cfg.Agents[name] = updatedAgent
		}
	} else if model.CanReason && (model.SupportsAdaptiveThinking || model.BedrockOpenAIChat()) {
		// Adaptive-thinking models, plus OpenAI-wire models on Bedrock: they
		// send the OpenAI-style reasoning_effort field rather than adaptive
		// thinking, but with their own levels (Kimi K3: low|high|max, max the
		// documented default on Moonshot and AWS alike; Bedrock also accepts
		// medium), so they follow these rules — the OpenAI ones above would
		// default them to medium and silently fold a configured max down to
		// medium.
		if agent.ReasoningEffort == "" {
			if effort := unsetReasoningEffortDefault(model); effort != "" {
				logging.Info("setting the model's default reasoning effort",
					"agent", name,
					"model", agent.Model,
					"reasoning_effort", effort)

				updatedAgent := cfg.Agents[name]
				updatedAgent.ReasoningEffort = effort
				cfg.Agents[name] = updatedAgent
			}
		} else {
			effort := strings.ToLower(agent.ReasoningEffort)
			if effort == "xhigh" && !model.SupportsXHighThinking {
				logging.Warn("model doesn't support 'xhigh' reasoning effort, falling back to 'high'",
					"agent", name,
					"model", agent.Model)

				updatedAgent := cfg.Agents[name]
				updatedAgent.ReasoningEffort = "high"
				cfg.Agents[name] = updatedAgent
			} else if effort == "max" && !model.SupportsMaximumThinking {
				logging.Warn("model doesn't support 'max' reasoning effort, falling back to 'high'",
					"agent", name,
					"model", agent.Model)

				updatedAgent := cfg.Agents[name]
				updatedAgent.ReasoningEffort = "high"
				cfg.Agents[name] = updatedAgent
			} else if effort != "low" && effort != "medium" && effort != "high" && effort != "xhigh" && effort != "max" {
				logging.Warn("invalid reasoning effort for adaptive thinking model, setting to high",
					"agent", name,
					"model", agent.Model,
					"reasoning_effort", agent.ReasoningEffort)

				updatedAgent := cfg.Agents[name]
				updatedAgent.ReasoningEffort = "high"
				cfg.Agents[name] = updatedAgent
			}
		}
	} else if !model.CanReason && agent.ReasoningEffort != "" {
		// Model doesn't support reasoning but reasoning effort is set
		logging.Warn("model doesn't support reasoning but reasoning effort is set, ignoring",
			"agent", name,
			"model", agent.Model,
			"reasoning_effort", agent.ReasoningEffort)

		// Update the agent to remove reasoning effort
		updatedAgent := cfg.Agents[name]
		updatedAgent.ReasoningEffort = ""
		cfg.Agents[name] = updatedAgent
	}

	// Validate task budget
	if agent.TaskBudget > 0 {
		if !model.SupportsTaskBudget {
			logging.Warn("model doesn't support task budgets, ignoring",
				"agent", name,
				"model", agent.Model,
				"task_budget", agent.TaskBudget)

			updatedAgent := cfg.Agents[name]
			updatedAgent.TaskBudget = 0
			cfg.Agents[name] = updatedAgent
		} else if agent.TaskBudget < 20000 {
			logging.Warn("task budget below minimum (20000), adjusting",
				"agent", name,
				"model", agent.Model,
				"task_budget", agent.TaskBudget)

			updatedAgent := cfg.Agents[name]
			updatedAgent.TaskBudget = 20000
			cfg.Agents[name] = updatedAgent
		}
	}

	return nil
}

// Validate checks if the configuration is valid and applies defaults where needed.
// unsetReasoningEffortDefault is the effort validateAgent resolves an
// adaptive-thinking or OpenAI-wire Bedrock agent without one to, or "" to
// leave it to the client default.
//
// Kimi K3 documents low|high|max with max as the default (Moonshot's own
// Claude Code guide pins effort to max); the clients' generic empty-effort
// defaults ("high" for anthropic, "medium" for openai) are not K3's, so it
// is resolved here where the value stays visible in config. K2.7 Code takes
// every level, so it keeps the client default. An OpenAI-wire Bedrock model
// resolves to its DefaultReasoningEffort; an Anthropic-wire one keeps it out
// of config, since the Anthropic client applies it per turn and a resolved
// value would follow the agent onto another model under a step override.
func unsetReasoningEffortDefault(model models.Model) string {
	if models.IsKimiK3(model.ID) {
		return models.ReasoningEffortMax
	}
	if model.BedrockOpenAIChat() {
		return model.DefaultReasoningEffort
	}
	return ""
}

func Validate() error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	// Validate session provider configuration
	if err := validateSessionProvider(); err != nil {
		return fmt.Errorf("session provider validation failed: %w", err)
	}

	if err := validateMCPServers(cfg.MCPServers); err != nil {
		return err
	}
	if err := validateMCPComposition(cfg.MCPComposition); err != nil {
		return err
	}

	// Validate agent models
	for name, agent := range cfg.Agents {
		if err := validateAgent(cfg, name, agent); err != nil {
			return err
		}
	}

	// Validate providers
	for provider, providerCfg := range cfg.Providers {
		if providerCfg.APIKey == "" && !providerCfg.Disabled {
			logging.Warn("provider has no API key, marking as disabled", "provider", provider)
			providerCfg.Disabled = true
			cfg.Providers[provider] = providerCfg
		}
		if err := validateProviderMetadata(provider, providerCfg.Metadata); err != nil {
			return err
		}
	}

	if err := validateTelemetryConfig(cfg.Telemetry); err != nil {
		return err
	}

	// Validate LSP configurations
	for language, lspConfig := range cfg.LSP {
		if lspConfig.Command == "" && !lspConfig.Disabled && len(lspConfig.Extensions) == 0 {
			logging.Warn("LSP configuration has no command, marking as disabled", "language", language)
			lspConfig.Disabled = true
			cfg.LSP[language] = lspConfig
		}
	}

	return nil
}

// validateSessionProvider validates the session provider configuration.
func validateSessionProvider() error {
	providerType := cfg.SessionProvider.Type
	if providerType == "" {
		providerType = ProviderSQLite
	}

	// Validate provider type
	if providerType != ProviderSQLite && providerType != ProviderMySQL {
		return fmt.Errorf("invalid session provider type: %s (must be 'sqlite' or 'mysql')", providerType)
	}

	// Validate MySQL configuration if MySQL is selected
	if providerType == ProviderMySQL {
		mysql := cfg.SessionProvider.MySQL

		// If DSN is provided, it takes precedence over individual fields
		if mysql.DSN == "" {
			// Validate individual connection fields
			if mysql.Host == "" {
				return fmt.Errorf("MySQL host is required when using MySQL session provider (or provide DSN)")
			}
			if mysql.Database == "" {
				return fmt.Errorf("MySQL database is required when using MySQL session provider (or provide DSN)")
			}
			if mysql.Username == "" {
				return fmt.Errorf("MySQL username is required when using MySQL session provider (or provide DSN)")
			}
			if mysql.Password == "" {
				return fmt.Errorf("MySQL password is required when using MySQL session provider (or provide DSN)")
			}
		}
	}

	return nil
}

// validateProviderMetadata validates provider metadata configuration.
func validateProviderMetadata(provider models.ModelProvider, meta *ProviderMetadata) error {
	if meta == nil {
		return nil
	}
	if meta.SessionID != "" && strings.TrimSpace(meta.SessionID) == "" {
		return fmt.Errorf("provider %s: metadata sessionId field name must be non-empty", provider)
	}
	if meta.UserID != "" && strings.TrimSpace(meta.UserID) == "" {
		return fmt.Errorf("provider %s: metadata userId field name must be non-empty", provider)
	}
	if meta.Tags != "" && strings.TrimSpace(meta.Tags) == "" {
		return fmt.Errorf("provider %s: metadata tags field name must be non-empty", provider)
	}
	return nil
}

// ValidateAgentPromptSource enforces that an agent type declares its system
// prompt exactly one way: inline, or by Langfuse reference — never both.
//
// hasInlinePrompt is a presence bit rather than the text itself because the
// two definition forms disagree on where the inline prompt lives: a JSON
// agent puts it in `prompt`, while a markdown agent's prompt IS its body.
// Both funnel here so the rule reads identically in either form's error.
//
// Declaring neither is legal and unchanged: built-in agents fall back to
// their compiled-in prompts, and an agent that overrides only its model or
// tools has no business restating a prompt.
//
// It deliberately does NOT reject langfusePromptLabel without a path. Each
// definition layer is a PARTIAL override — a JSON entry re-labelling a path
// that a markdown agent declared is a legitimate way to point one
// environment at a `staging` prompt — so "label with no path" can only be
// judged on the merged entry. The agent registry does that in
// normalisePromptSources, where a genuinely orphaned label is dropped with a
// warning instead of refusing the boot.
func ValidateAgentPromptSource(id string, hasInlinePrompt bool, langfusePath string) error {
	if hasInlinePrompt && strings.TrimSpace(langfusePath) != "" {
		return fmt.Errorf("agent %q: prompt and langfusePromptPath are mutually exclusive — declare exactly one", id)
	}
	return nil
}

// ValidateAgentToolsSource enforces that one definition source picks a single
// tool-gating model: `tools` (a deny-list, everything unmentioned allowed) or
// `allowTools` (an allow-list, nothing unmentioned allowed) — never both.
// Together they are not a refinement of each other but two answers to the
// same question, and the map's true/false values are meaningless once the
// allow-list decides membership.
//
// Presence bits rather than the values themselves, for the same reason as
// ValidateAgentPromptSource: markdown frontmatter and `.opencode.json`
// disagree on where each field lives, and both funnel here so the rule reads
// identically in either form's error.
//
// Scope is deliberately one source. Across sources the fields are a legal
// override — allow-listing a built-in agent that carries a Tools map in Go
// code would be impossible otherwise — and the agent registry resolves that
// as last-writer-wins with a warning naming the dropped keys.
func ValidateAgentToolsSource(id string, hasTools, hasAllowTools bool) error {
	if hasTools && hasAllowTools {
		return fmt.Errorf("agent %q: tools and allowTools are mutually exclusive — declare exactly one", id)
	}
	return nil
}

// validateRedactionConfig validates telemetry redaction settings. Every failure
// here is fatal on purpose: a filter that silently drops a mistyped rule is
// worse than no filter, because the operator believes they are covered.
func validateRedactionConfig(rc *RedactionConfig) error {
	if rc == nil {
		return nil
	}
	if rc.Mode != "" && !redact.ValidMode(redact.Mode(rc.Mode)) {
		return fmt.Errorf("telemetry.redaction: unsupported mode %q (supported: %v)", rc.Mode, redact.Modes)
	}
	known := make(map[string]bool, len(redact.BuiltinNames()))
	for _, n := range redact.BuiltinNames() {
		known[n] = true
	}
	for _, n := range rc.DisableBuiltins {
		if !known[strings.ToLower(strings.TrimSpace(n))] {
			return fmt.Errorf("telemetry.redaction: disableBuiltins names unknown detector %q (known: %v)",
				n, redact.BuiltinNames())
		}
	}
	seen := make(map[string]bool, len(rc.Rules))
	for _, r := range rc.Rules {
		if err := redact.ValidateRule(redact.Rule{
			Name: r.Name, Pattern: r.Pattern, Group: r.Group, Replacement: r.Replacement,
		}); err != nil {
			return fmt.Errorf("telemetry.redaction: %w", err)
		}
		if seen[r.Name] {
			return fmt.Errorf("telemetry.redaction: duplicate rule name %q", r.Name)
		}
		seen[r.Name] = true
	}
	return nil
}

// validateTelemetryConfig validates telemetry configuration.
func validateTelemetryConfig(telemetry *TelemetryConfig) error {
	if telemetry == nil {
		return nil
	}
	if media := telemetry.Media; media != nil && media.UploadTimeoutSeconds < 0 {
		logging.Warn("telemetry.media: negative upload timeout; using default")
		media.UploadTimeoutSeconds = 0
	}
	supported := map[string]bool{}
	for _, s := range SupportedDefaultTags {
		supported[s] = true
	}
	for _, tag := range telemetry.DefaultTags {
		if !supported[tag] {
			return fmt.Errorf("telemetry: unsupported defaultTag %q (supported: %v)", tag, SupportedDefaultTags)
		}
	}
	if ns := telemetry.MetadataNamespace; ns != "" {
		for _, r := range ns {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
				return fmt.Errorf("telemetry: metadataNamespace %q contains invalid character %q (only alphanumeric and underscore allowed)", ns, string(r))
			}
		}
	}
	if err := validateRedactionConfig(telemetry.Redaction); err != nil {
		return err
	}
	if lf := telemetry.Langfuse; lf != nil && lf.Enabled {
		pk := resolveEnvValue(lf.PublicKey, "LANGFUSE_PUBLIC_KEY")
		if pk == "" {
			return fmt.Errorf("telemetry.langfuse: publicKey is required when enabled (set in config or LANGFUSE_PUBLIC_KEY env var)")
		}
		sk := resolveEnvValue(lf.SecretKey, "LANGFUSE_SECRET_KEY")
		if sk == "" {
			return fmt.Errorf("telemetry.langfuse: secretKey is required when enabled (set in config or LANGFUSE_SECRET_KEY env var)")
		}
	}
	// Prompt management is checked independently of langfuse.enabled: it
	// resolves the same credentials but is a separate capability, so a
	// deployment may run prompts without tracing.
	if lf := telemetry.Langfuse; lf != nil && lf.Prompts != nil && lf.Prompts.Enabled {
		p := lf.Prompts
		if _, err := p.CacheTTLDuration(); err != nil {
			return err
		}
		if _, err := p.TimeoutDuration(); err != nil {
			return err
		}
		if resolveEnvValue(lf.PublicKey, "LANGFUSE_PUBLIC_KEY") == "" ||
			resolveEnvValue(lf.SecretKey, "LANGFUSE_SECRET_KEY") == "" {
			return fmt.Errorf("telemetry.langfuse.prompts: publicKey and secretKey are required when prompts are enabled (set in config or LANGFUSE_PUBLIC_KEY / LANGFUSE_SECRET_KEY env vars)")
		}
	}
	return nil
}

// resolveEnvValue resolves a config value that may use "env:VAR_NAME" syntax,
// falling back to the given environment variable name.
func resolveEnvValue(value, envFallback string) string {
	if value == "" {
		return os.Getenv(envFallback)
	}
	if after, ok := strings.CutPrefix(value, "env:"); ok {
		return os.Getenv(after)
	}
	return value
}

// SupportedDefaultTags lists the tag keys that OpenCode supports for dynamic metadata.
var SupportedDefaultTags = []string{"agent"}

// getProviderAPIKey gets the API key for a provider from environment variables
func getProviderAPIKey(provider models.ModelProvider) string {
	switch provider {
	case models.ProviderAnthropic:
		return os.Getenv("ANTHROPIC_API_KEY")
	case models.ProviderOpenAI:
		return os.Getenv("OPENAI_API_KEY")
	case models.ProviderGemini:
		return os.Getenv("GEMINI_API_KEY")
	case models.ProviderBedrock:
		if hasAWSCredentials() {
			return "aws-credentials-available"
		}
	case models.ProviderVertexAI:
		if hasVertexAICredentials() {
			return "vertex-ai-credentials-available"
		}
	case models.ProviderYandexCloud:
		if hasYandexCloudCredentials() {
			return os.Getenv("YANDEXCLOUD_API_KEY")
		}
	case models.ProviderKimi:
		return kimiAPIKeyFromEnv()
	}
	return ""
}

// setDefaultModelForAgent sets a default model for an agent based on available providers in desired preference order
// setAgentModelDefaults updates only the model-related fields (Model, MaxTokens,
// ReasoningEffort) on an existing agent config entry, preserving all other
// user-configured fields like Skills, Permission, Tools, Color, etc.
func setAgentModelDefaults(agent AgentName, model models.ModelID, maxTokens int64, reasoningEffort string) {
	existing := cfg.Agents[agent]
	existing.Model = model
	existing.MaxTokens = maxTokens
	existing.ReasoningEffort = reasoningEffort
	cfg.Agents[agent] = existing
}

func setDefaultModelForAgent(agent AgentName) bool {
	if daemonmode.Enabled() {
		p, ok := cfg.Providers[models.DaemonProvider()]
		if !ok || p.Disabled || p.APIKey == "" {
			return false
		}
		maxTokens := int64(5000)
		if agent == AgentDescriptor {
			maxTokens = 80
		}
		setAgentModelDefaults(agent, models.DaemonModel(), maxTokens, "medium")
		return true
	}
	if hasVertexAICredentials() {
		switch agent {
		case AgentDescriptor:
			setAgentModelDefaults(agent, models.VertexAISonnet46, 80, "")
		case AgentExplorer, AgentSummarizer:
			setAgentModelDefaults(agent, models.VertexAISonnet46, models.VertexAIAnthropicModels[models.VertexAISonnet46].DefaultMaxTokens, "medium")
		case AgentWorkhorse:
			setAgentModelDefaults(agent, models.VertexAISonnet46, models.VertexAIAnthropicModels[models.VertexAISonnet46].DefaultMaxTokens, "high")
		default:
			setAgentModelDefaults(agent, models.VertexAIOpus46, models.VertexAIAnthropicModels[models.VertexAIOpus46].DefaultMaxTokens, "")
		}
		return true
	}

	if apiKey := os.Getenv("ANTHROPIC_API_KEY"); apiKey != "" {
		switch agent {
		case AgentDescriptor:
			setAgentModelDefaults(agent, models.Claude46Sonnet, 80, "")
		case AgentExplorer, AgentSummarizer:
			setAgentModelDefaults(agent, models.Claude46Sonnet, models.AnthropicModels[models.Claude46Sonnet].DefaultMaxTokens, "medium")
		case AgentWorkhorse:
			setAgentModelDefaults(agent, models.Claude46Sonnet, models.AnthropicModels[models.Claude46Sonnet].DefaultMaxTokens, "high")
		default:
			setAgentModelDefaults(agent, models.Claude46Opus, models.AnthropicModels[models.Claude46Opus].DefaultMaxTokens, "high")
		}
		return true
	}

	if apiKey := os.Getenv("OPENAI_API_KEY"); apiKey != "" {
		maxTokens := models.OpenAIModels[models.GPT62Sol].DefaultMaxTokens
		if agent == AgentDescriptor {
			maxTokens = 80
		}
		setAgentModelDefaults(agent, models.GPT62Sol, maxTokens, models.ReasoningEffortMedium)
		return true
	}

	if apiKey := os.Getenv("GEMINI_API_KEY"); apiKey != "" {
		switch agent {
		case AgentDescriptor:
			setAgentModelDefaults(agent, models.Gemini30Flash, 80, "")
		case AgentSummarizer:
			setAgentModelDefaults(agent, models.Gemini30Flash, models.GeminiModels[models.Gemini30Flash].DefaultMaxTokens, "")
		default:
			setAgentModelDefaults(agent, models.Gemini30Pro, models.GeminiModels[models.Gemini30Pro].DefaultMaxTokens, "high")
		}
		return true
	}

	if hasAWSCredentials() {
		maxTokens := int64(5000)
		if agent == AgentDescriptor {
			maxTokens = 80
		}

		setAgentModelDefaults(agent, models.DaemonModel(), maxTokens, "medium")
		return true
	}

	if kimiAPIKeyFromEnv() != "" {
		maxTokens := models.KimiModels[models.KimiK3].DefaultMaxTokens
		if agent == AgentDescriptor {
			maxTokens = 80
		}

		setAgentModelDefaults(agent, models.KimiK3, maxTokens, "max")
		return true
	}

	return false
}

// UpdateCfgFile atomically rewrites .opencode.json by applying the provided
// closure to the on-disk copy of the configuration.
//
// Atomicity guarantee: the function writes to <configFile>.tmp in the same
// directory, fsyncs it, atomically renames it over the target, and fsyncs the
// parent directory. A crash at any point leaves either the prior file or the
// new file on disk — never a truncated/invalid JSON.
//
// File mode: when the resulting configuration contains any token-bearing
// field (cfg.Router.* tokens — see bridge.Config.HasTokenBearingFields), the
// file is written with mode 0o600. Otherwise the existing file's mode is
// preserved via os.Stat; new files default to 0o600. The intent is to
// upgrade pre-existing 0o644 installs the moment they gain secrets, and
// never silently widen an operator-tightened mode.
//
// Live-state contract: UpdateCfgFile does NOT refresh the in-memory cfg
// singleton returned by config.Get(). Every caller MUST mutate config.cfg in
// process alongside this call if subsequent reads must reflect the change
// without a process restart. The existing callers (UpdateTheme,
// UpdateVimMode, UpdateAgentModel) and the bridge HTTP handlers under
// internal/bridge/* follow this contract — mutating cfg.X first, then
// invoking UpdateCfgFile to persist the same change.
func UpdateCfgFile(updateCfg func(config *Config)) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	// Resolve the config file path. When viper hasn't observed a file
	// (first ever write on a clean install), default to ~/.opencode.json —
	// or the profile-scoped path when a profile is active.
	configFile := viper.ConfigFileUsed()
	createdFresh := false
	var configData []byte
	if configFile == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to get home directory: %w", err)
		}
		if ActiveProfile() != "" {
			dir := filepath.Join(homeDir, ".config", ProfileAppName())
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("failed to create profile config dir: %w", err)
			}
			configFile = filepath.Join(dir, fmt.Sprintf(".%s.json", appName))
		} else {
			configFile = filepath.Join(homeDir, fmt.Sprintf(".%s.json", appName))
		}
		logging.Info("config file not found, creating new one", "path", configFile)
		configData = []byte(`{}`)
		createdFresh = true
	} else {
		data, err := os.ReadFile(configFile)
		if err != nil {
			return fmt.Errorf("failed to read config file: %w", err)
		}
		configData = data
	}

	userCfg, document, err := editConfigFile(configData, updateCfg)
	if err != nil {
		return err
	}

	// SetEscapeHTML(false) preserves characters like <, >, & in MCP server
	// args (e.g. "--with 'fakeredis<2.26'") that JSON-default escaping would
	// mangle.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(document); err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	mode := resolveCfgFileMode(userCfg, configFile, createdFresh)
	return atomicWriteFile(configFile, buf.Bytes(), mode)
}

// resolveCfgFileMode picks the file mode for an UpdateCfgFile write per the
// rules documented on UpdateCfgFile: 0o600 when token-bearing fields are
// present or for a brand-new file; otherwise preserve the existing mode via
// os.Stat. Errors stating the existing file degrade to 0o600 (safer default).
func resolveCfgFileMode(userCfg *Config, configFile string, createdFresh bool) os.FileMode {
	if userCfg != nil && userCfg.Router.HasTokenBearingFields() {
		return 0o600
	}
	if createdFresh {
		return 0o600
	}
	st, err := os.Stat(configFile)
	if err != nil {
		// If we can't stat the existing file (rare — we just read it),
		// fall back to the conservative default.
		return 0o600
	}
	return st.Mode().Perm()
}

// atomicWriteFile writes payload to target using the canonical POSIX
// safe-replace sequence: temp file in the same directory, fsync, rename,
// parent-dir fsync. The parent-dir fsync is required — without it a
// power-loss-class crash can lose the rename even after the file contents
// have been fsync'd.
//
// On Windows, os.Rename calls MoveFileEx(MOVEFILE_REPLACE_EXISTING) which is
// best-effort atomic on NTFS; the parent-dir fsync is a no-op (opening a
// directory and calling Sync() returns an error which we ignore). POSIX is
// the production target.
func atomicWriteFile(target string, payload []byte, mode os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp config file: %w", err)
	}
	tmpName := tmp.Name()
	// Tidy up the temp file if anything below fails before the rename.
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to write temp config: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to chmod temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to fsync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp config: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("failed to rename temp config: %w", err)
	}
	// Successful rename — don't remove the now-target file.
	cleanup = nil

	// Parent-directory fsync. The spec calls this REQUIRED on POSIX —
	// without it a crash between rename and a future power loss can
	// leave the directory entry still pointing at the temp file even
	// though the target file's data is already on disk. On Windows it's
	// effectively a no-op (NTFS doesn't expose dir handles the same
	// way), so failures here are logged at info-level rather than
	// surfaced as caller errors.
	if d, err := os.Open(dir); err == nil {
		if syncErr := d.Sync(); syncErr != nil {
			logging.Info("config: parent-dir fsync failed (write succeeded; durability may be reduced)",
				"dir", dir, "err", syncErr)
		}
		_ = d.Close()
	} else {
		logging.Info("config: parent-dir open for fsync failed (write succeeded; durability may be reduced)",
			"dir", dir, "err", err)
	}
	return nil
}

// Get returns the current configuration.
// It's safe to call this function multiple times.
func Get() *Config {
	return cfg
}

// WorkingDirectory returns the current working directory from the configuration.
func WorkingDirectory() string {
	if cfg == nil {
		panic("config not loaded")
	}
	return cfg.WorkingDir
}

func (c *Config) WorkingDirectory() string {
	return WorkingDirectory()
}

// EffectiveContextDiscovery returns the contextDiscovery block (or the
// enabled-with-defaults fallback when none was loaded) with the configured
// data directory populated into the walk's skip set — so a non-hidden
// `data.directory` is never scanned for nested context files. BOTH
// consumers — the prompt manifest builder and the disclosure wrapper
// state — MUST obtain the discovery config through this accessor so the
// manifest and the injection always agree on the candidate set. The
// returned value is a copy; the stored config is never mutated.
func (c *Config) EffectiveContextDiscovery() contextfile.DiscoveryConfig {
	discovery := contextfile.DefaultDiscoveryConfig()
	if c.ContextDiscovery != nil {
		discovery = *c.ContextDiscovery
	}
	if c.Data.Directory != "" {
		skips := make([]string, 0, len(discovery.SkipDirs)+1)
		skips = append(skips, discovery.SkipDirs...)
		discovery.SkipDirs = append(skips, c.Data.Directory)
	}
	return discovery
}

func UpdateAgentModel(agentName AgentName, modelID models.ModelID) error {
	if cfg == nil {
		panic("config not loaded")
	}

	existingAgentCfg := cfg.Agents[agentName]

	model, ok := models.SupportedModels[modelID]
	if !ok {
		return fmt.Errorf("model %s not supported", modelID)
	}

	maxTokens := existingAgentCfg.MaxTokens
	if model.DefaultMaxTokens > 0 {
		maxTokens = model.DefaultMaxTokens
	}

	newAgentCfg := existingAgentCfg
	newAgentCfg.Model = modelID
	newAgentCfg.MaxTokens = maxTokens
	cfg.Agents[agentName] = newAgentCfg

	if err := validateAgent(cfg, agentName, newAgentCfg); err != nil {
		// revert config update on failure
		cfg.Agents[agentName] = existingAgentCfg
		return fmt.Errorf("failed to update agent model: %w", err)
	}

	return UpdateCfgFile(func(config *Config) {
		if config.Agents == nil {
			config.Agents = make(map[AgentName]Agent)
		}
		config.Agents[agentName] = newAgentCfg
	})
}

// UpdateTheme updates the theme in the configuration and writes it to the config file.
func UpdateTheme(themeName string) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	// Update the in-memory config
	cfg.TUI.Theme = themeName

	// Update the file config
	return UpdateCfgFile(func(config *Config) {
		config.TUI.Theme = themeName
	})
}

// UpdateVimMode updates the vim mode setting and writes it to the config file.
func UpdateVimMode(enabled bool) error {
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	cfg.TUI.VimMode = enabled

	return UpdateCfgFile(func(config *Config) {
		config.TUI.VimMode = enabled
	})
}
