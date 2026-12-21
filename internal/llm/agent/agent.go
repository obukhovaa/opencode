package agent

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/daemonmode"
	"github.com/opencode-ai/opencode/internal/history"
	"github.com/opencode-ai/opencode/internal/hooks"
	"github.com/opencode-ai/opencode/internal/inbox"
	"github.com/opencode-ai/opencode/internal/langfuse"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/prompt"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/runidentity"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/lsp"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/task"
	"github.com/opencode-ai/opencode/internal/version"
)

// ToolExecutionCanceledMessage is the error result of a tool call the run's
// cancellation ended or kept from running.
const ToolExecutionCanceledMessage = "Tool execution canceled by user"

// Common errors
var (
	ErrRequestCancelled = errors.New("request cancelled by user")
	ErrSessionBusy      = errors.New("session is currently processing another request")
	// ErrTurnStopped is the cancellation cause of a run ended by
	// CancelWithCause(sessionID, ErrTurnStopped): one turn stopped on a
	// person's request, the session and its flow step staying usable. A run
	// cancelled any other way ends with the cause context.Canceled (or the
	// cause of the context it derives from).
	ErrTurnStopped = errors.New("turn stopped by the person")
	// ErrAgentBusy is returned by agent.Update when called while the agent
	// is mid-request. Callers (notably the API /agent/model/select handler)
	// match against this sentinel via errors.Is to surface a 409 Conflict.
	ErrAgentBusy = errors.New("cannot change model while processing requests")

	//go:embed prompts/*.md
	AgentPrompts embed.FS
)

// TurnStopped reports whether ev ends a run that CancelWithCause cut short
// with ErrTurnStopped: an error result or a response finished as cancelled,
// whose cause is ErrTurnStopped. A run that finished before the stop took
// effect is not one.
func (e AgentEvent) TurnStopped() bool {
	if !errors.Is(e.Cause, ErrTurnStopped) {
		return false
	}
	switch e.Type {
	case AgentEventTypeError:
		return errors.Is(e.Error, ErrRequestCancelled) || errors.Is(e.Error, context.Canceled)
	case AgentEventTypeResponse:
		return e.Message.FinishReason() == message.FinishReasonCanceled
	}
	return false
}

type AgentEventType string

const (
	AgentEventTypeError     AgentEventType = "error"
	AgentEventTypeResponse  AgentEventType = "response"
	AgentEventTypeSummarize AgentEventType = "summarize"
)

const (
	AutoCompactionThreshold = 0.95

	// summarizerWindowFraction caps the summarizer's input at this share of
	// its own context window, leaving room for the summary it writes back.
	summarizerWindowFraction = 0.9

	// contextOverflowWarnRatio is the estimate-to-window ratio above which a
	// failed model call is reported as a likely context overflow. Proxies
	// (LiteLLM → Bedrock) reset the stream instead of returning "prompt too
	// long", so without this the failure reads as a transport error.
	contextOverflowWarnRatio = 0.9
)

var errNoMessagesToSummarize = errors.New("no messages to summarize")

// effectiveCompactionThreshold applies RunOptions.CompactionThreshold as an
// override to the global AutoCompactionThreshold. A zero override means
// "use the default"; values outside (0, 1] are clamped and warned so a
// misconfigured flow step can't silently disable compaction or force it
// on every turn. Kept as a top-level helper (not a RunOptions method) so
// hot-path calls compile inline without an extra receiver load.
func effectiveCompactionThreshold(override float64) float64 {
	if override == 0 {
		return AutoCompactionThreshold
	}
	if override < 0 {
		logging.Warn("negative compaction threshold clamped to default",
			"got", override, "default", AutoCompactionThreshold)
		return AutoCompactionThreshold
	}
	if override > 1 {
		logging.Warn("compaction threshold > 1 clamped to 1",
			"got", override)
		return 1
	}
	return override
}

type AgentEvent struct {
	Type    AgentEventType
	Message message.Message
	Error   error

	// Internal handoff to post-turn compaction: which synthetic messages
	// and completion calls the model actually observed during this run.
	compactionSeen compactionObservation

	// Cause is context.Cause of the run's context when the run ended with
	// that context cancelled, nil otherwise. CancelWithCause sets it to the
	// cause it was given; a plain Cancel leaves context.Canceled, and a
	// cancelled caller context its own cause.
	Cause error

	// When has structured output
	StructOutput *message.ToolResult

	// When summarizing
	SessionID string
	Progress  string
	Done      bool

	// TurnsExhausted is true when the run ended because the agentic loop
	// hit its turn budget (effectiveMaxTurns) rather than because the model
	// chose to end its turn. Both budget gates set it: the inner-loop
	// max-turns wrap-up and the outer-cycle (background-task re-entry) cap.
	//
	// The flow runner reads this to tell "the agent ended a turn without a
	// qualifying tool call" (recoverable — worth one re-prompt) apart from
	// "the agent ran out of turns" (a re-prompt has no budget to spend, so
	// retrying just burns a request). See internal/flow/service.go's
	// missing-struct_output handling.
	//
	// The two gates differ in what they already paid for, and only the first
	// has a forced wrap-up to point at: the inner-loop max-turns gate spends
	// its own forced struct_output turn before returning, while the
	// outer-cycle cap breaks out with no extra turn at all. The exemption
	// rests on "out of budget" in both cases, not on a wrap-up having run.
	TurnsExhausted bool

	// FlowStepID is set when event originates from a Flow step
	FlowStepID string
}

// RunOptions configures a single agent.Run invocation. New options should
// be added here rather than as new positional parameters on Run/RunWith so
// existing call sites stay terse.
type RunOptions struct {
	// InputParts preserves ordered parts when a free-chat batch shares one turn.
	InputParts []message.ContentPart
	// DeliveryMessageID lets a durable inbox recover the same stored user input.
	DeliveryMessageID string
	// InputStored releases an inbound's in-memory reservation once persisted.
	InputStored func()

	// NonInteractive marks the calling context as a one-shot (flow step,
	// headless CLI, ACP one-shot). When true, processGeneration holds the
	// turn open at the end of each agentic cycle until pending background
	// tasks (bash run_in_background, task async, monitor) for the session
	// reach terminal state, then re-enters the agentic loop so the model
	// can react to the synthetic completion(s) within the same RunWith
	// invocation. Default (false) preserves the original interactive
	// auto-resume behaviour where ResumeSession kicks a fresh agent.Run.
	NonInteractive bool

	// CompactionThreshold overrides the compaction threshold for this Run
	// only. Set to a value in (0, 1] to trigger synchronous compaction
	// earlier — e.g. a flow step processing a lot of tool output can set 0.7
	// to compact well before the hard limit. Zero means "not set": the
	// agent's own compactionThreshold applies, else AutoCompactionThreshold
	// (0.95) — see resolveCompactionThreshold. Values outside (0, 1] are
	// clamped to the closest valid endpoint and a warn is logged. Consulted
	// by the pre-turn gate and the tool-use loop's pre-model-call check;
	// provider-side hard limits remain unchanged.
	CompactionThreshold float64

	// ForceStructOutput, when true, forces the model to call the
	// struct_output tool on this run (via provider tool_choice) and disables
	// extended thinking for the request. Used by the flow runner's forcing
	// wrap-up turn for a schema-bearing step that ended in prose. Best-effort:
	// providers that don't support forced tool choice ignore it, and the flow
	// runner falls back to the prose. Pair with maxTurnsOverride=1.
	ForceStructOutput bool
}

type Service interface {
	pubsub.Suscriber[AgentEvent]
	AgentID() config.AgentName
	Model() models.Model
	Tools() []tools.BaseTool
	ResolvedTools() ([]tools.BaseTool, bool)
	// Run starts an agent turn for the given session. Backward-compat shim
	// that calls RunWith with the zero-value RunOptions (interactive mode).
	// maxTurnsOverride > 0 caps the agentic loop to that many turns for THIS call
	// only (e.g. a flow step's Step.MaxTurns). Pass 0 to inherit the agent /
	// global / default precedence.
	Run(ctx context.Context, sessionID string, content string, maxTurnsOverride int, attachments ...message.Attachment) (<-chan AgentEvent, error)
	// RunWith is the full-options entry point. See RunOptions for available
	// flags. Use this from non-interactive callers (flow runner, headless
	// CLI / ACP) to engage the end-of-turn wait on pending background tasks.
	RunWith(ctx context.Context, sessionID string, content string, maxTurnsOverride int, opts RunOptions, attachments ...message.Attachment) (<-chan AgentEvent, error)
	Cancel(sessionID string)
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	// TryLockSession attempts to acquire the session-busy slot used by Run().
	// Returns true if the slot was free and is now held by the caller (which
	// must release it via UnlockSession). Returns false if a Run is already in
	// flight or another caller holds the lock. Used by the cron scheduler to
	// stop an agent turn from starting while it commits its synthetic
	// tool_call/tool_result pair to the parent session.
	TryLockSession(sessionID string) bool
	UnlockSession(sessionID string)
	Update(agentName config.AgentName, modelID models.ModelID) (models.Model, error)
	Summarize(ctx context.Context, sessionID string) error
	// SummarizeSync compacts the session and blocks until the summary has been
	// written (unlike Summarize, which is event-driven and returns immediately).
	// It holds the session-busy lock for the duration so a concurrent Run can't
	// interleave, and returns ErrSessionBusy if the session is already in use.
	SummarizeSync(ctx context.Context, sessionID string) error
	GenerateRecap(ctx context.Context, sessionID string) (string, error)
}

type agent struct {
	reg agentregistry.Registry
	*pubsub.Broker[AgentEvent]
	sessions session.Service
	messages message.Service

	agentID          config.AgentName
	toolsCh          <-chan tools.BaseTool
	toolsOnce        sync.Once
	toolsMu          sync.RWMutex
	tools            []tools.BaseTool
	toolsResolved    atomic.Bool
	provider         provider.Provider
	allowParallelism bool

	// basePrompt is the system prompt this agent was CONSTRUCTED with,
	// which for a Langfuse-managed agent is the resolved text rather than
	// anything the registry holds. Update rebuilds the provider and must
	// re-supply it: the prompt builder re-reads the registry entry by name,
	// whose Prompt is empty for a referencing agent, so a model switch
	// would otherwise silently swap the managed prompt for the built-in one
	// for the rest of the process. Empty for agents with no prompt of their
	// own, which is what the builder expects.
	basePrompt string

	// compactionThreshold is the registry-merged per-agent threshold
	// (config overlay and markdown frontmatter), zero when unset.
	compactionThreshold float64
	// summarizerMaxInputTokens is the registry-merged per-agent cap on the
	// summarizer's input, zero when unset.
	summarizerMaxInputTokens int64
	// toolCallTimeoutSeconds is the registry-merged per-agent tool call
	// bound (markdown frontmatter and config overlay), nil when unset.
	toolCallTimeoutSeconds *int
	// selfCompact is the agent's compact_session setting; see
	// compaction_self.go.
	selfCompact config.SelfCompact
	// answerBeforeQuestion turns on the question reply guard; see
	// question_guard.go.
	answerBeforeQuestion bool
	// compactionBackoff throttles auto-compaction after a failed summarizer
	// call; see compaction_backoff.go.
	compactionBackoff compactionBackoffs
	// maxParallelTasks is the registry-merged per-agent cap on task-tool
	// subagents running concurrently anywhere in a session rooted at this
	// agent (config.Agent.MaxParallelTasks). Zero means unlimited; see
	// session_task_limit.go.
	maxParallelTasks int

	titleProvider     provider.Provider
	summarizeProvider provider.Provider

	// permissions is read for the session's attendance marks (titleWanted);
	// the tools get their own reference at construction. Nil in tests that
	// build the struct directly.
	permissions permission.Service

	// factory exposes services that are late-injected on the factory
	// after agent construction. Today we read HookRegistry off it at
	// tool-dispatch time (per claude-code-hooks-plugin-system); future
	// late-injected services (e.g. additional hook surfaces) would
	// reach the agent the same way without enlarging this struct.
	factory AgentFactory

	activeRequests sync.Map

	// deferredAnnounced tracks, per session, which deferred external (MCP)
	// tool names have already been announced via a delta message. Keyed by
	// sessionID because this agent instance outlives sessions: a
	// process-global set would suppress announcements for every session
	// after the first. Values are map[string]bool, mutated only under
	// deferredAnnouncedMu (Go maps are not safe for concurrent writes, and
	// two Run calls for one session can briefly overlap).
	deferredAnnounced   sync.Map
	deferredAnnouncedMu sync.Mutex

	// structOutputEnvelope is the pre-rendered <struct_output_schema> block
	// this agent injects into the message tail, and structOutputFingerprint
	// is the digest a history scan looks for to decide it has already been
	// injected. Both empty when the agent has no output schema, or when it
	// runs in `tool` delivery mode — there the schema rides in the tool
	// parameters and there is nothing to inject.
	//
	// Rendered once at construction rather than per run: the schema is fixed
	// for the agent's lifetime (a flow step gets its own agent instance), and
	// re-rendering per turn would burn a JSON marshal and a sha256 on the hot
	// path for a value that cannot change.
	flowPrefix              *primaryFlowPrefix
	structOutputEnvelope    string
	structOutputFingerprint string
}

func newAgent(
	agentInfo *agentregistry.AgentInfo,
	sessions session.Service,
	messages message.Service,
	permissions permission.Service,
	historyService history.Service,
	lspService lsp.LspService,
	reg agentregistry.Registry,
	mcpReg MCPRegistry,
	factory AgentFactory,
	override ModelOverride,
	prefix ...*primaryFlowPrefix,
) (Service, error) {
	var agentTools <-chan tools.BaseTool
	var pinned *primaryFlowPrefix
	if len(prefix) > 0 {
		pinned = prefix[0]
	}
	if pinned != nil {
		agentTools = pinned.toolsFor(agentInfo, override.Model, reg.IsToolEnabled(agentInfo.ID, tools.StructOutputToolName))
	} else {
		agentTools = NewToolSet(agentInfo, reg, permissions, historyService, lspService, sessions, messages, mcpReg, factory, override.Model)
	}

	agentProvider, err := createAgentProvider(
		agentInfo.ID,
		withInteractive(agentInfo.Interactive),
		withBoundPeers(agentInfo.BoundPeers),
		withHasOutputSchema(agentInfo.Output != nil && agentInfo.Output.Schema != nil),
		withBasePrompt(agentInfo.Prompt),
		withStepContext(agentInfo.StepContext),
		withContextVars(agentInfo.ContextVars),
		withModelOverride(override),
		withPrimaryFlowPrefix(pinned),
	)
	if err != nil {
		return nil, err
	}

	var titleProvider, summarizeProvider provider.Provider
	if agentInfo.Mode == config.AgentModeAgent {
		// These two are built by name, not through the factory, so their
		// prompt source has to be resolved here. Without it a
		// langfusePromptPath on summarizer/descriptor is silently ignored
		// while an inline `prompt` on the same agent works — the same
		// registry-re-read trap AgentPromptOptions.BasePrompt exists for.
		summarizerPrompt, promptErr := resolveRegisteredPrompt(reg, config.AgentSummarizer)
		if promptErr != nil {
			return nil, promptErr
		}
		summarizeProvider, err = createAgentProvider(config.AgentSummarizer,
			withDisableCache(), withBasePrompt(summarizerPrompt))
		if err != nil {
			return nil, err
		}
		descriptorPrompt, promptErr := resolveRegisteredPrompt(reg, config.AgentDescriptor)
		if promptErr != nil {
			return nil, promptErr
		}
		titleProvider, err = createAgentProvider(config.AgentDescriptor,
			withDisableCache(), withBasePrompt(descriptorPrompt))
		if err != nil {
			return nil, err
		}
	}

	agent := &agent{
		reg:               reg,
		Broker:            pubsub.NewBroker[AgentEvent](),
		agentID:           agentInfo.ID,
		provider:          agentProvider,
		messages:          messages,
		sessions:          sessions,
		toolsCh:           agentTools,
		titleProvider:     titleProvider,
		summarizeProvider: summarizeProvider,
		permissions:       permissions,
		activeRequests:    sync.Map{},
		allowParallelism:  agentInfo.AllowsParallelToolUse(),
		factory:           factory,
		basePrompt:        agentInfo.Prompt,
		flowPrefix:        pinned,

		compactionThreshold:      agentInfo.CompactionThreshold,
		summarizerMaxInputTokens: agentInfo.SummarizerMaxInputTokens,
		toolCallTimeoutSeconds:   agentInfo.ToolCallTimeoutSeconds,
		selfCompact:              selfCompactSettings(agentInfo),
		maxParallelTasks:         agentInfo.MaxParallelTasks,
		answerBeforeQuestion:     agentInfo.RequiresAnswerBeforeQuestion(),
	}

	// Message-delivery mode moves the output schema out of the tool block (which
	// sits in the provider's cached prefix, ahead of the system prompt and every
	// message) and into a message at the tail. Without this the tool definition
	// differs per step, and two consecutive steps of one agent share no cache at
	// all — see openspec/specs/struct-output-schema-delivery/spec.md.
	//
	// Gated on IsToolEnabled for the same reason NewToolSet and the prompt
	// builder are: an agent with `tools: {"struct_output": false}` and an output
	// schema is documented to run with free-form output, and must not be handed
	// a schema block telling it to call a tool it does not have.
	if reg.IsToolEnabled(string(agentInfo.ID), tools.StructOutputToolName) {
		if schema, ok := ResolveOutputSchema(agentInfo); ok && ResolveSchemaDelivery(agentInfo, override.Model) == tools.SchemaDeliveryMessage {
			agent.structOutputEnvelope = tools.RenderSchemaEnvelope(schema)
			agent.structOutputFingerprint = tools.SchemaFingerprint(schema)
		}
	}

	// Resolve tools in background so they're ready before first Run() call
	// and so TUI can show MCP status without blocking.
	go func() {
		defer logging.RecoverPanic("agent.resolveTools", nil)
		agent.resolveTools()
	}()

	return agent, nil
}

// hookCall is the result of a PreToolUse evaluation that the dispatch
// code branches on. It collapses "no hooks registered" / "no matching
// hooks" / "hooks ran but returned no decision" into a single zero value
// so the call sites don't repeat the nil-check three times.
type hookCall struct {
	registry *hooks.Registry
	decision hooks.PreToolDecision
}

// firePreTool evaluates PreToolUse for the given tool call. Returns the
// (possibly-mutated) input JSON string to pass to the tool, plus the
// hookCall capturing whether a block / explicit-allow / additional-context
// applies. When no registry is installed or no hooks match, the returned
// hookCall has registry=nil and the original input is returned unchanged.
//
// On JSON-parse failure (rare — input strings come from the LLM provider
// already JSON-validated) we skip the hook entirely and return the
// original input, logging a debug message. We never crash the agent loop
// over a malformed hook input.
func (a *agent) firePreTool(ctx context.Context, sessionID, toolCallName, toolCallInput string) (string, hookCall) {
	if err := tools.CheckFlowOwnership(ctx); err != nil {
		return toolCallInput, hookCall{decision: hooks.PreToolDecision{Block: true, BlockReason: "Flow ownership lost: " + err.Error()}}
	}
	if a.factory == nil {
		return toolCallInput, hookCall{}
	}
	reg := a.factory.HookRegistry()
	if reg == nil {
		return toolCallInput, hookCall{}
	}
	// Fast-path: skip JSON parse + os.Getwd() when no PreToolUse hooks
	// are configured for any tool. This is the common case for users
	// who don't configure hooks at all — most tool calls in most
	// sessions. Without this gate the helper unmarshals every tool
	// input for nothing, costing a few µs per call across a hot loop.
	if !reg.HasEvent(hooks.EventPreToolUse) {
		return toolCallInput, hookCall{}
	}
	var inputMap map[string]any
	if toolCallInput != "" {
		if err := decodeToolJSON(toolCallInput, &inputMap); err != nil {
			logging.Debug("hook PreToolUse: tool input was not a JSON object; skipping hook",
				"tool", toolCallName, "error", err)
			return toolCallInput, hookCall{}
		}
	}
	cwd := hookCWD(reg)
	dec := reg.RunPreTool(ctx, sessionID, cwd, toolCallName, inputMap)
	if dec.UpdatedInput != nil {
		if rewritten, err := json.Marshal(dec.UpdatedInput); err == nil {
			toolCallInput = string(rewritten)
		} else {
			logging.Warn("hook PreToolUse: failed to re-serialize updatedInput; using original",
				"tool", toolCallName, "error", err)
		}
	}
	return toolCallInput, hookCall{registry: reg, decision: dec}
}

// appendHookContext glues a tool's content with a hook's additionalContext.
// Format: "<content>\n\n[hook context: <ctx>]". When ctx is empty, returns
// the content unchanged. Applied at every record(...) site so PreToolUse
// (block path and non-block path) and PostToolUse contexts all reach the
// agent on the next turn — spec requires additionalContext to be visible
// to the agent regardless of whether the hook blocked.
func appendHookContext(content, ctx string) string {
	if ctx == "" {
		return content
	}
	if content == "" {
		return "[hook context: " + ctx + "]"
	}
	return content + "\n\n[hook context: " + ctx + "]"
}

// joinHookContext combines a PreToolUse additionalContext with a
// PostToolUse additionalContext. Either may be empty; the result is
// `\n`-separated when both are present so the agent sees them as
// distinct lines.
func joinHookContext(pre, post string) string {
	switch {
	case pre == "":
		return post
	case post == "":
		return pre
	default:
		return pre + "\n" + post
	}
}

// hookCWD resolves the working directory passed to hooks. Prefers the
// live process cwd (`os.Getwd`) so a flow that `chdir`'d sees its real
// location; falls back to the registry's project root if `os.Getwd`
// fails (rare — only when the working directory was unlinked, e.g. a
// flow stepped into a tempdir that was later cleaned).
func hookCWD(reg *hooks.Registry) string {
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return reg.ProjectRoot()
}

// firePostTool evaluates PostToolUse for a successful tool call. Returns
// the (possibly-mutated) tool output plus any additionalContext the hook
// chain accumulated — callers MUST apply the context via appendHookContext
// before recording the result so the agent sees it on its next turn.
// A nil registry / no matching hooks / no decision degrades to the
// original output and empty context.
func (a *agent) firePostTool(ctx context.Context, sessionID, toolCallName, toolCallInput, toolOutput string) (string, string) {
	out, hc, _ := a.firePostToolDetailed(ctx, sessionID, toolCallName, toolCallInput, toolOutput)
	return out, hc
}

func (a *agent) firePostToolDetailed(ctx context.Context, sessionID, toolCallName, toolCallInput, toolOutput string) (string, string, bool) {
	if a.factory == nil {
		return toolOutput, "", false
	}
	reg := a.factory.HookRegistry()
	if reg == nil {
		return toolOutput, "", false
	}
	// Fast-path: same rationale as firePreTool — most tool calls don't
	// have PostToolUse hooks configured. Avoid the JSON unmarshal and
	// the os.Getwd syscall when there's no event to dispatch.
	if !reg.HasEvent(hooks.EventPostToolUse) {
		return toolOutput, "", false
	}
	var inputMap map[string]any
	if toolCallInput != "" {
		_ = decodeToolJSON(toolCallInput, &inputMap) // best-effort; nil map is fine
	}
	cwd := hookCWD(reg)
	dec := reg.RunPostTool(ctx, sessionID, cwd, toolCallName, inputMap, toolOutput)
	out := toolOutput
	switch {
	case dec.BlockReason != "":
		out = dec.BlockReason
	case dec.UpdatedOutput != nil:
		out = *dec.UpdatedOutput
	}
	return out, dec.AdditionalContext, dec.BlockReason != ""
}

func (a *agent) AgentID() config.AgentName {
	return a.agentID
}

func (a *agent) Model() models.Model {
	return a.provider.Model()
}

func (a *agent) Cancel(sessionID string) {
	// Cancel regular requests. Skip the cron sentinel — user-initiated cancel
	// must not strip the lock the cron scheduler is holding around its
	// synthetic message commit.
	if val, exists := a.activeRequests.Load(sessionID); exists {
		if cancel, ok := val.(context.CancelFunc); ok {
			a.activeRequests.Delete(sessionID)
			logging.InfoPersist(fmt.Sprintf("Request cancellation initiated for session: %s", sessionID))
			cancel()
		}
	} else if val, exists := globalSessionSlots.Load(sessionID); exists {
		// The session's Run is held by ANOTHER agent instance (flow-step
		// agents run sessions the primary instance never sees). Cancel it
		// through the global slot's holder; the owning goroutine's deferred
		// cleanup releases both ledger entries. The cron sentinel is not a
		// CancelFunc, so it is naturally skipped.
		switch holder := val.(type) {
		case *runSlot:
			logging.InfoPersist(fmt.Sprintf("Cross-instance cancellation initiated for session: %s", sessionID))
			holder.cancel(nil)
		case context.CancelFunc:
			holder()
		}
	}

	// Also check for summarize requests
	if cancelFunc, exists := a.activeRequests.LoadAndDelete(sessionID + "-summarize"); exists {
		if cancel, ok := cancelFunc.(context.CancelFunc); ok {
			logging.InfoPersist(fmt.Sprintf("Summarize cancellation initiated for session: %s", sessionID))
			cancel()
		}
	}
}

// CauseCanceller is implemented by the agent returned from the factory, beside
// Service: Cancel with the run context's cancellation cause (context.Cause) set
// to cause, which also becomes AgentEvent.Cause of the run's terminal event. A
// nil cause is context.Canceled. Callers that need a cause look it up with a
// type assertion and fall back to Cancel, as test doubles of Service do not
// implement it.
type CauseCanceller interface {
	CancelWithCause(sessionID string, cause error)
}

var _ CauseCanceller = (*agent)(nil)

// CancelWithCause implements CauseCanceller. The cause is set on the run's context
// before anything else cancels it, so a stop and a later cancel landing in
// the same window cannot swap causes: the first one wins. A session whose
// slot is not held by a Run (idle, or the cron sentinel) has no run to give
// a cause to and is left alone.
func (a *agent) CancelWithCause(sessionID string, cause error) {
	if cancelRun, _ := a.CurrentRun(sessionID); cancelRun != nil {
		cancelRun(cause)
	}
}

func (a *agent) IsBusy() bool {
	busy := false
	a.activeRequests.Range(func(key, value any) bool {
		// Only CancelFuncs live here now — the cron sentinel moved to the
		// global ledger (see TryLockSession), so it is checked separately
		// below rather than as a case in this switch.
		if v, ok := value.(context.CancelFunc); ok && v != nil {
			busy = true
			return false // Stop iterating
		}
		return true // Continue iterating
	})
	if busy {
		return true
	}
	// The cron scheduler's synthetic-commit lock still has to read as busy:
	// Update() gates a model swap on it and the TUI drives its working
	// indicators off it. Before the global ledger the sentinel sat in
	// activeRequests and the Range above found it.
	return cronLockHeld()
}

// IsSessionBusy reports whether the session's run slot is held anywhere in
// the process. Despite being a method, the answer is instance-independent:
// mutual exclusion lives in the global ledger (see session_locks.go), so a
// session run by a per-step flow agent reads as busy from every instance.
func (a *agent) IsSessionBusy(sessionID string) bool {
	return SessionBusy(sessionID)
}

// cronLock is a sentinel stored in the global session-slot ledger when the
// cron scheduler holds a session-busy slot. It is distinguishable from a
// real Run's context.CancelFunc by type, so UnlockSession never deletes a
// live cancel and Cancel never invokes it.
type cronLock struct{}

// TryLockSession attempts to acquire the session's run slot. Returns false
// if the slot is already held (by an in-flight Run on ANY agent instance,
// or another lock holder). While held, IsSessionBusy reports true and a
// concurrent Run() returns ErrSessionBusy — preventing the agent from
// starting a turn that would interleave with the cron scheduler's synthetic
// tool_call/tool_result pair.
//
// The sentinel lands in the global ledger only, NOT in the per-instance
// activeRequests map — so IsBusy consults cronLockHeld() to keep reporting
// busy while it is held. Storing it per-instance instead would leak the
// entry whenever lock and unlock resolve through different ActiveAgent()
// instances (a TUI agent switch mid-commit).
func (a *agent) TryLockSession(sessionID string) bool {
	return acquireSessionSlot(sessionID, cronLock{})
}

// UnlockSession releases a slot acquired via TryLockSession. It is a no-op
// if the slot is not held by the cron sentinel — never deletes a live Run's
// cancel func.
func (a *agent) UnlockSession(sessionID string) {
	if val, ok := globalSessionSlots.Load(sessionID); ok {
		if _, isLock := val.(cronLock); isLock {
			releaseSessionSlot(sessionID)
		}
	}
}

// titleWanted reports whether a session's first turn generates a title.
// Unattended sessions skip it: flow steps, headless `-p` runs, cron jobs and
// the subagents they spawn (which inherit the mark through the permission
// session link). Nobody reads their titles, and each one costs a descriptor
// model call. An interactive flow step is bound to a human over chat and
// keeps its title, as do the TUI, the chat bridge and the API.
func (a *agent) titleWanted(sessionID string) bool {
	if a.permissions == nil {
		return true
	}
	return !a.permissions.IsUnattendedSession(sessionID) || a.permissions.IsInteractiveSession(sessionID)
}

func (a *agent) generateTitle(ctx context.Context, sessionID string, content string) error {
	if content == "" {
		return nil
	}
	if a.titleProvider == nil {
		return nil
	}
	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	// A user-set title is authoritative — skip generation entirely so we don't
	// waste a descriptor call. The write below is also guarded at the DB level
	// (SetGeneratedTitle) to close the race where a rename lands after this read.
	if sess.UserSetTitle {
		return nil
	}
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	ctx = context.WithValue(ctx, tools.AgentIDContextKey, config.AgentName("descriptor"))
	ctx = a.createLangfuseTrace(ctx, sess, content)
	defer langfuse.EndTrace(ctx)
	parts := []message.ContentPart{message.TextContent{Text: content}}
	response, err := a.titleProvider.SendMessages(
		ctx,
		[]message.Message{
			{
				Role:  message.User,
				Parts: parts,
			},
		},
		make([]tools.BaseTool, 0),
	)
	if err != nil {
		return err
	}

	title := strings.TrimSpace(strings.ReplaceAll(response.Content, "\n", " "))
	a.setTraceOutput(ctx, func() any { return title })
	if title == "" {
		return nil
	}

	// Guarded write: only lands if the session is still not user-titled, so a
	// rename that commits while this descriptor call was in flight wins.
	_, err = a.sessions.SetGeneratedTitle(ctx, sessionID, title)
	return err
}

const recapMessageWindow = 30

// Minimum thresholds for generating a recap. Sessions below either threshold
// are too short to warrant the cost of a summarization call.
const (
	recapMinMessages    = 5
	recapMinTotalTokens = 8000
)

func (a *agent) GenerateRecap(ctx context.Context, sessionID string) (string, error) {
	if a.summarizeProvider == nil {
		return "", fmt.Errorf("summarize provider not available")
	}

	recent, err := a.messages.ListLatest(ctx, sessionID, recapMessageWindow)
	if err != nil {
		return "", fmt.Errorf("failed to list messages: %w", err)
	}
	if len(recent) == 0 {
		return "", nil
	}

	sess, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("failed to get session: %w", err)
	}

	totalTokens := sess.TotalPromptTokens + sess.TotalCompletionTokens
	if len(recent) < recapMinMessages {
		logging.Debug("recap: session too short, skipping",
			"session_id", sessionID,
			"messages", len(recent),
			"tokens", totalTokens,
		)
		return "", nil
	}
	if totalTokens > 0 && totalTokens < recapMinTotalTokens {
		logging.Debug("recap: session too few tokens, skipping",
			"session_id", sessionID,
			"messages", len(recent),
			"tokens", totalTokens,
		)
		return "", nil
	}

	ctx = context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	ctx = context.WithValue(ctx, tools.AgentIDContextKey, config.AgentName("summarizer"))
	ctx = a.createLangfuseTrace(ctx, sess, fmt.Sprintf("generate recap over the last %d messages", len(recent)))
	defer langfuse.EndTrace(ctx)

	recapPrompt, err := AgentPrompts.ReadFile("prompts/recap.md")
	if err != nil {
		return "", fmt.Errorf("failed to load recap prompt: %w", err)
	}

	promptMsg := message.Message{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: string(recapPrompt)}},
	}

	msgsWithPrompt := append(recent, promptMsg)
	response, err := a.streamSummary(
		ctx,
		msgsWithPrompt,
	)
	if err != nil {
		return "", fmt.Errorf("failed to generate recap: %w", err)
	}

	recap := strings.TrimSpace(response.Content)
	a.setTraceOutput(ctx, func() any { return recap })
	return recap, nil
}

// streamSummary gives each auxiliary request its own bounded stall budget.
// These calls have no tools or inbox delivery and must not spend or reset the
// main agent iteration's stall budget. Provider HTTP retries remain unchanged.
func (a *agent) streamSummary(ctx context.Context, msgs []message.Message) (*provider.ProviderResponse, error) {
	for resends := 0; ; resends++ {
		response, err := provider.StreamToResponse(a.summarizeProvider.StreamResponse(ctx, msgs, nil))
		if !errors.Is(err, provider.ErrStreamStalled) || ctx.Err() != nil {
			return response, err
		}
		if resends >= maxStallResends {
			return nil, fmt.Errorf("summary stream stalled after %d resends: %w", maxStallResends, err)
		}
	}
}

func (a *agent) err(err error) AgentEvent {
	return AgentEvent{
		Type:  AgentEventTypeError,
		Error: err,
	}
}

// Run is the backward-compat shim — see Service.Run. Delegates to RunWith
// with zero-value RunOptions (interactive mode, no end-of-turn wait).
func (a *agent) Run(ctx context.Context, sessionID string, content string, maxTurnsOverride int, attachments ...message.Attachment) (<-chan AgentEvent, error) {
	return a.RunWith(ctx, sessionID, content, maxTurnsOverride, RunOptions{}, attachments...)
}

// RunWith is the full-options entry point. See RunOptions for available flags.
func (a *agent) RunWith(ctx context.Context, sessionID string, content string, maxTurnsOverride int, opts RunOptions, attachments ...message.Attachment) (<-chan AgentEvent, error) {
	// The session ID is the session-run ledger's key. An empty one would make
	// two unrelated runs claim the same slot and exclude each other
	// process-wide, so reject it here rather than let it corrupt the ledger.
	if sessionID == "" {
		return nil, fmt.Errorf("agent.Run: empty session id")
	}
	if gate, ok := a.factory.(interface {
		CheckTurnAdmission(context.Context, string) error
	}); ok {
		if err := gate.CheckTurnAdmission(ctx, sessionID); err != nil {
			return nil, err
		}
	}
	if !a.provider.Model().SupportsAttachments && attachments != nil {
		attachments = nil
	}
	// Events channel is buffered (cap 1) so the recover handler — and
	// the normal-path send below — can never block on a consumer that
	// has gone away (ctx cancellation, caller stopped ranging). agent.Run
	// emits exactly one terminal event, so cap 1 is sufficient. A blocked
	// send in the panic path would prevent the deferred cleanup
	// (activeRequests.Delete + cancel) from running and leak the
	// session's busy lock — that's the regression scenario the deferred
	// cleanup was added to prevent in the first place.
	events := make(chan AgentEvent, 1)

	genCtx, cancelGen := context.WithCancelCause(ctx)
	// agentStop ends only through cancel (the agent's own Cancel, or the
	// run's end), never through the caller's ctx. The post-turn compaction
	// runs on it, so a caller that stops listening once it has the terminal
	// event does not abort the compaction (compaction_self.go).
	agentStop, stopAgent := context.WithCancel(context.Background())
	cancelWith := func(cause error) {
		stopAgent()
		cancelGen(cause)
	}
	var cancel context.CancelFunc = func() { cancelWith(nil) }
	// Translate the flow↔agent ForceStructOutput contract into the provider
	// ctx signal. It rides genCtx through processGeneration →
	// streamAndHandleEvents → provider.StreamResponse → preparedMessages,
	// which forces tool_choice to struct_output and disables thinking for the
	// request. Best-effort — providers that don't read the key ignore it.
	if opts.ForceStructOutput {
		genCtx = provider.WithForcedTool(genCtx, tools.StructOutputToolName)
	}

	// Claim the process-wide session slot atomically (see session_locks.go).
	// This replaces the old check-then-store on the per-instance map, which
	// was (a) racy within one instance and (b) blind to Runs held by OTHER
	// agent instances — in flow mode a step's session runs on a per-step
	// instance while auto-resume/cron/bridge consult the primary one, and
	// that false-negative let a second Run interleave the session's message
	// log (GENAI-239).
	if !acquireSessionSlot(sessionID, &runSlot{cancel: cancelWith, done: make(chan struct{})}) {
		cancel()
		return nil, ErrSessionBusy
	}
	a.activeRequests.Store(sessionID, cancel)
	go func() {
		logging.Info("Agent started", "sessionID", sessionID, "agent", a.AgentID(), "nonInteractive", opts.NonInteractive)
		now := time.Now()
		// Cleanup MUST run regardless of how the goroutine exits.
		// Defer LIFO order: RecoverPanic registered LAST runs FIRST
		// on panic. With the events channel now buffered, the recover
		// handler's send + close never block, so the subsequent
		// cancel + Delete defers always get to run and the session's
		// busy lock is released. The global slot is registered FIRST so
		// it releases LAST — the instance-map entry never outlives it.
		// Only afterRelease is registered before it, so it runs once the
		// slot is free: an unobserved completion arriving as an interactive
		// turn yields or compacts skipped auto-resume while busy, and
		// afterRelease starts it.
		var afterRelease func()
		defer func() { releaseSessionSlotThen(sessionID, afterRelease) }()
		defer a.activeRequests.Delete(sessionID)
		defer cancel()
		defer logging.RecoverPanic("agent.Run", func() {
			// Send is non-blocking due to events channel buffer.
			// Close after so consumers observing the channel-close
			// signal don't deadlock either.
			events <- a.err(fmt.Errorf("panic while running the agent"))
			close(events)
		})
		attachmentParts := message.AttachmentParts(attachments...)
		if opts.InputParts != nil {
			attachmentParts = opts.InputParts
			content = ""
		}

		genCtx = context.WithValue(genCtx, tools.NonInteractiveContextKey, opts.NonInteractive)
		result := a.processGeneration(genCtx, sessionID, content, maxTurnsOverride, attachmentParts, opts)
		gauge := time.Since(now).Milliseconds()
		if genCtx.Err() != nil {
			result.Cause = context.Cause(genCtx)
		}
		if result.Error != nil {
			if errors.Is(result.Error, ErrRequestCancelled) || errors.Is(result.Error, context.Canceled) {
				logging.Warn("Agent processing cancelled", "sessionID", sessionID, "agent", a.AgentID(), "gauge", gauge)
			} else {
				logging.Error("Agent processing failed", "sessionID", sessionID, "agent", a.AgentID(), "gauge", gauge)
				logging.ErrorPersist(result.Error.Error())
			}
		} else {
			logging.Info("Agent completed", "sessionID", sessionID, "agent", a.AgentID(), "gauge", gauge)
		}

		a.Publish(pubsub.CreatedEvent, result)
		events <- result
		// A compaction the agent requested during the turn runs here: after
		// the reply is out, before the channel closes, still holding the
		// session's run slot (compaction_self.go).
		afterRelease = a.compactAfterTurn(genCtx, agentStop, sessionID, result)
		close(events)
	}()
	return events, nil
}

func (a *agent) processGeneration(ctx context.Context, sessionID, content string, maxTurnsOverride int, attachmentParts []message.ContentPart, opts RunOptions) (result AgentEvent) {
	if err := tools.CheckFlowOwnership(ctx); err != nil {
		return a.err(fmt.Errorf("flow ownership lost before turn: %w", err))
	}
	cfg := config.Get()
	// List existing messages; if none, start title generation asynchronously.
	msgs, err := a.messages.List(ctx, sessionID)
	if err != nil {
		return a.err(fmt.Errorf("failed to list messages: %w", err))
	}
	seenBackground := make(map[string]bool, len(msgs))
	rememberMessages(seenBackground, msgs)
	if len(msgs) == 0 && a.titleWanted(sessionID) && daemonmode.Process.Start() {
		titleContent := content
		// Detached from the turn so it outlives it, but the title trace is
		// still attributed to the turn's requester (a flow step's
		// `requester` arg included, which the detached ctx would drop).
		titleCtx := tools.WithRequester(context.Background(), tools.TurnRequester(ctx))
		go func() {
			defer daemonmode.Process.Done()
			defer logging.RecoverPanic("agent.Run", func() {
				logging.ErrorPersist("panic while generating title")
			})
			titleErr := a.generateTitle(titleCtx, sessionID, titleContent)
			if titleErr != nil {
				logging.ErrorPersist(fmt.Sprintf("failed to generate title: %v", titleErr))
			}
		}()
	}
	session, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return a.err(fmt.Errorf("failed to get session: %w", err))
	}
	if session.SummaryMessageID != "" {
		msgs = a.filterMessagesFromSummary(msgs, session.SummaryMessageID)
	}
	// Auto-recover sessions previously corrupted by an empty user turn
	// (older builds called createUserMessage unconditionally on auto-resume
	// — see the comment block before the createUserMessage call below).
	// The persisted `user(text="")` makes every subsequent agent.Run on
	// that session fail with HTTP 400 `messages: text content blocks must
	// be non-empty`. Dropping these messages from the history we send
	// upstream lets the model continue without manual intervention.
	msgs = filterEmptyUserMessages(msgs)
	if session.ParentSessionID != "" {
		ctx = context.WithValue(ctx, tools.IsTaskAgentContextKey, true)
		// The PARENT, never session.RootSessionID: descendants inherit the
		// flow-wide root, which every parallel step shares. Registration
		// sites stamp this onto task.Task so the parent agent's wait
		// redirect / tasklist / taskstop can see this session's tasks
		// (openspec background-tasks: session-and-children scope).
		ctx = context.WithValue(ctx, tools.ParentSessionIDContextKey, session.ParentSessionID)
	}
	// Ordinary (non-flow) sessions get their own hard subagent cap here —
	// see session_task_limit.go for why this, and not RunWith, is the
	// install point (it already has the session row) and for the
	// precedence rule (an existing/flow limiter always wins; only the
	// session's root run may originate one).
	rootSessionID := session.RootSessionID
	if rootSessionID == "" {
		rootSessionID = sessionID
	}
	ctx = installSessionTaskLimit(ctx, rootSessionID, session.ParentSessionID == "", a.maxParallelTasks)
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	ctx = context.WithValue(ctx, tools.AgentIDContextKey, a.AgentID())
	// Propagate the non-interactive marker onto the tool-execution ctx so
	// tools (bash) can make non-interactive-aware decisions — e.g. redirect
	// a foreground `sleep` to the background-task wait instead of burning
	// wall-clock while tasks are pending. Runtime-only, never persisted.
	ctx = context.WithValue(ctx, tools.NonInteractiveContextKey, opts.NonInteractive)
	ctx = tools.AddTag(ctx, "agent", a.AgentID())

	effectiveMaxTurns := resolveMaxTurns(maxTurnsOverride, a.agentID)

	// When the caller supplied no content and no attachments, this is an
	// auto-resume turn — task.EnqueueTaskCompletion has already written
	// the synthetic Assistant(ToolCall) + Tool(ToolResult) pair, and that
	// Tool message IS the input the model needs to react to. Creating
	// an additional user message with an empty TextContent block here
	// would send `[..., assistant(tool_use), user(tool_result), user("")]`
	// upstream, and the Anthropic/Vertex/Bedrock API rejects empty text
	// blocks with `messages: text content blocks must be non-empty` (HTTP
	// 400). Skip the synthetic-user-turn and drive the model off the
	// existing history.
	hasUserTurn := content != "" || len(attachmentParts) > 0
	if hasUserTurn {
		// Applied before the trace input is snapshotted so the trace records
		// what was actually sent upstream, hint included.
		if hint := proactiveMaxTurnsHint(effectiveMaxTurns); hint != "" {
			content += hint
		}
	}

	ctx = a.startRunTrace(ctx, session, traceInputFor(content, hasUserTurn, len(attachmentParts)), effectiveMaxTurns)
	defer langfuse.EndTrace(ctx)
	// What the trace needs that result does not carry: the last reply text
	// and whether a cancellation cut off a wait for a person's input.
	ctx, rt := withRunTrace(ctx)
	// Model calls made by this RunWith call, across every outer cycle
	// (cycles resets per outer cycle); the forced wrap-up counts.
	turnsUsed := 0
	// Registered after EndTrace so it runs first (LIFO) — attributes must
	// land before the span ends.
	defer func() {
		lastText, waitInterrupted := rt.snapshot()
		finishReason := traceFinishReason(result, ctx.Err(), waitInterrupted)
		if p := recover(); p != nil {
			// A panic leaves result zero, which reads as a natural finish.
			// Record the error RunWith turns it into, then let it propagate
			// to RunWith's recovery.
			finishReason = string(message.FinishReasonError)
			defer panic(p)
		}
		a.setTraceOutput(ctx, func() any { return traceRunOutput(result, finishReason, lastText) })
		stampTraceMetadata(ctx, map[string]any{traceKeyTurnsUsed: turnsUsed, traceKeyFinishReason: finishReason})
	}()

	// Susped to get lazy tools
	toolSet := a.resolveTools()
	a.flowPrefix.activate(sessionID)
	defer a.flowPrefix.captureActivations(toolSet, sessionID)
	compactionThreshold := a.resolveCompactionThreshold(opts)
	a.compactionBackoff.startTurn(sessionID)

	// Pre-turn gate. The in-loop check below skips cycle 1, so without this a
	// turn that is a single model call (a chat reply, a cron heartbeat) is
	// never checked, and a long-lived session grows until the provider rejects
	// it. Runs BEFORE the user message is persisted: compacting after it would
	// put the user turn ahead of the summary, and filterMessagesFromSummary
	// would drop it on every later reload. It also runs before the schema
	// envelope is injected, so a compaction here costs no duplicate envelope.
	// An empty history has nothing to compact, so it is not even counted.
	// No task-budget ctx is applied here: the turn has not started, so its
	// budget is the full one, as on a turn that does not compact.
	//
	// A compaction the agent requested in an earlier turn that did not run
	// after it (the turn failed, the process restarted) runs here first. It
	// does not depend on autoCompact: the agent asked for it.
	if a.selfCompact.Enabled && len(msgs) > 0 {
		if pending, _ := pendingSelfCompactionNotes(msgs); pending {
			if a.waitForSummarize(ctx, sessionID) {
				reloaded, current, errReload := a.historyAfterCompaction(ctx, sessionID)
				if errReload != nil {
					return a.err(errReload)
				}
				msgs, session = reloaded, current
			}
			if pending, _ = pendingSelfCompactionNotes(msgs); pending {
				var resumeTail []message.Message
				if !hasUserTurn {
					resumeTail = syntheticTail(msgs)
				}
				afterSeq := lastSeq(msgs)
				if a.runSelfCompaction(ctx, sessionID, compactionTriggerSelfPreTurn, msgs, func(m message.Message) bool { return m.Seq > afterSeq }) {
					reloaded, compacted, errReload := a.historyAfterCompaction(ctx, sessionID)
					if errReload != nil {
						return a.err(errReload)
					}
					msgs, session = append(reloaded, resumeTail...), compacted
				}
			}
		}
	}
	if cfg.AutoCompact && len(msgs) > 0 {
		// A Summarize still running (the TUI's post-turn compaction) is
		// about to move the summary boundary; wait for it and count the
		// history it leaves.
		if a.waitForSummarize(ctx, sessionID) {
			reloaded, current, errReload := a.historyAfterCompaction(ctx, sessionID)
			if errReload != nil {
				return a.err(errReload)
			}
			msgs, session = reloaded, current
		}
		countInput := msgs
		if hasUserTurn {
			countInput = append(slices.Clip(msgs), pendingUserMessage(content, attachmentParts))
		}
		if preTurnTokens, overThreshold := a.countContextTokens(ctx, sessionID, compactionThreshold, countInput, toolSet); overThreshold && a.compactionAllowed(sessionID, preTurnTokens) {
			logging.Info(
				"Auto-compaction triggered before turn",
				"session_id", sessionID,
				"token_count", preTurnTokens,
				"threshold", compactionThreshold,
				"context_window", a.provider.Model().ContextWindow,
			)
			// An auto-resume turn's input is the synthetic completion pair
			// at the end of the history; keep it past the summary.
			var resumeTail []message.Message
			if !hasUserTurn {
				resumeTail = syntheticTail(msgs)
			}
			if errSync := a.autoCompact(ctx, sessionID, compactionTriggerPreTurn, preTurnTokens); errSync == nil {
				reloaded, compacted, errReload := a.historyAfterCompaction(ctx, sessionID)
				if errReload != nil {
					return a.err(errReload)
				}
				msgs, session = append(reloaded, resumeTail...), compacted
			}
		}
	}

	// The output schema rides in the message tail rather than the tool block, so
	// it stays behind the provider's last cache breakpoint. It goes in BEFORE the
	// step's own prompt: the Anthropic builder derives its extended-thinking
	// probe from the last text block of the last message (preparedMessages ->
	// shouldThink), so an envelope appended after the prompt would mask a
	// "think ..." instruction on every schema-bearing step's first turn — and a
	// schema that happens to contain the word would switch thinking on.
	// Creating it first also keeps the persisted seq order equal to the
	// in-memory order, so a later reload sees the same sequence.
	msgs = a.withStructOutputSchema(ctx, sessionID, msgs)
	msgs = a.withMemoryIndex(ctx, sessionID, msgs)

	var userMsg message.Message
	msgHistory := msgs
	mediaPrior := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		mediaPrior[m.ID] = true
	}
	var mediaInputs []message.Message
	mediaAttempted := map[string]bool{}
	var mediaBudget time.Duration
	mediaBudgetSet := false
	ensureMedia := func(history []message.Message) {
		if !langfuse.ShouldUploadMedia(telemetryAgentID(ctx, string(a.AgentID()))) {
			return
		}
		if !mediaBudgetSet {
			mediaBudget = config.Get().Telemetry.Media.UploadTimeout()
			mediaBudgetSet = true
		}
		var fresh []message.ContentPart
		for _, m := range history {
			if m.Role == message.User && !mediaPrior[m.ID] {
				mediaInputs = append(mediaInputs, m)
				mediaPrior[m.ID] = true
			}
			for _, part := range m.Parts {
				if binary, ok := part.(message.BinaryContent); ok {
					key := message.AttachmentDigest([]message.Attachment{{MimeType: binary.MIMEType, Content: binary.Data}})
					if !mediaAttempted[key] {
						mediaAttempted[key] = true
						fresh = append(fresh, binary)
					}
				}
			}
		}
		// One cumulative upload allowance per Run. Model/tool waiting does not spend
		// it; failed files are attempted again by a later turn, never this one.
		mediaCtx, cancel := context.WithTimeout(ctx, max(mediaBudget, 0))
		started := time.Now()
		a.ensureMediaTelemetry(mediaCtx, []message.Message{{Parts: fresh}}, mediaInputs)
		mediaBudget -= time.Since(started)
		cancel()
	}

	var compactionSeen compactionObservation
	defer func() { result.compactionSeen = compactionSeen }()
	observeCompactionInput := func() {
		// Also needed for interactive completion handoff without selfCompact:
		// an already observed report must not trigger a duplicate resume.
		compactionSeen.observe(msgHistory)
	}
	if hasUserTurn {
		msgHistory = a.withPeerAttribution(ctx, sessionID, msgHistory)
		var err error
		alreadyStored := false
		if opts.DeliveryMessageID != "" {
			userMsg, err = a.messages.Get(ctx, opts.DeliveryMessageID)
			if err == nil {
				if userMsg.SessionID != sessionID {
					return a.err(errors.New("delivery message belongs to another session"))
				}
				alreadyStored = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return a.err(fmt.Errorf("lookup delivery message: %w", err))
			}
		}
		if !alreadyStored {
			userMsg, err = a.createUserMessageWithID(ctx, sessionID, content, attachmentParts, opts.DeliveryMessageID)
			if err != nil {
				return a.err(fmt.Errorf("failed to create user message: %w", err))
			}
			msgHistory = append(msgHistory, userMsg)
		}
		delete(mediaPrior, userMsg.ID) // A recovered delivery is still this turn's trace input.
		if opts.InputStored != nil {
			opts.InputStored()
		}
	}
	var agentMessage message.Message
	var toolResults *message.Message
	var structOutput *message.ToolResult
	structOutputIsErr := true
	cycles := 0
	preserveTail := false
	// preservedTail is what a compaction re-appends after the summary when
	// preserveTail is set: the last cycle's assistant message, its tool
	// results, and any reviewer input drained after them.
	var preservedTail []message.Message
	// structOutputReopened is set when reviewer input or a report arrived after an
	// accepted struct_output and the run took another cycle for it. From
	// then on only a struct_output emitted in the current turn finishes the
	// run early; otherwise the model works until it ends its turn, and the
	// earlier struct_output stays the run's output.
	structOutputReopened := false

	// Deferred tools: backfill session activation from replayed tool-search
	// parts (native-path sessions resumed after a process restart), then
	// announce any deferred MCP tools this session hasn't been told about.
	// The delta message is per-session and injected only when the deferred
	// pool changes or a compaction hid the last one — never on every turn.
	a.backfillDeferredActivations(sessionID, msgHistory)
	if deltaMsg, ok := a.injectDeferredDelta(ctx, sessionID, session.SummaryMessageID, toolSet); ok {
		msgHistory = append(msgHistory, deltaMsg)
	}

	// Pending input from an earlier failed run is delivered before this run
	// calls the model. Keep it past any recovery compaction, like userMsg.
	initialResumeTail := syntheticTail(msgHistory)
	initialInbox := a.drainInbox(ctx, sessionID)
	msgHistory = append(msgHistory, initialInbox...)

	// compactInLoop runs one auto-compaction inside the turn and rebuilds
	// msgHistory from the new summary: the threshold check before a model
	// call, and the recovery after a call the provider rejected as too long.
	// It returns the recounted context size and whether the compaction
	// succeeded; a failed compaction leaves the history as it was. Only a
	// failed reload after a successful compaction is an error.
	compactInLoop := func(trigger string, tokens int64, cycle int) (int64, bool, error) {
		if err := tools.CheckFlowOwnership(ctx); err != nil {
			return tokens, false, fmt.Errorf("flow ownership lost before compaction: %w", err)
		}
		// With no tail or user turn to re-append (a re-entry's first
		// call), the drained completion pairs are the model's input.
		var resumeTail []message.Message
		if !preserveTail && !hasUserTurn {
			resumeTail = syntheticTail(msgHistory)
			if len(initialInbox) > 0 {
				// Inbox user messages hide the synthetic suffix; retain the
				// completion pair that was this empty-content run's input.
				resumeTail = initialResumeTail
			}
		}
		if errSync := a.autoCompact(ctx, sessionID, trigger, tokens); errSync != nil {
			return tokens, false, nil
		}
		// After successful compaction, reload messages and rebuild msgHistory.
		// Assigns the OUTER msgs/session: the non-interactive re-entry
		// reload below filters by session.SummaryMessageID, and a stale
		// one would bring the pre-summary history back.
		reloaded, compacted, errReload := a.historyAfterCompaction(ctx, sessionID)
		if errReload != nil {
			return tokens, false, errReload
		}
		msgs, session = reloaded, compacted
		// The summary boundary sits after the schema envelope, so
		// filterMessagesFromSummary just dropped it. Under tool
		// delivery the schema was in the tool block and survived
		// compaction untouched; re-inject here so it still does,
		// and so the forced struct_output wrap-up below is not asked
		// to produce a document whose shape left the conversation.
		msgs = a.withStructOutputSchema(ctx, sessionID, msgs)
		msgs = a.withMemoryIndex(ctx, sessionID, msgs)
		// The deferred-tools delta sat before the summary too, and the
		// compaction forgot it was announced. A flow step or a task
		// subagent is usually one turn, so waiting for the next turn's
		// injection would leave the deferred MCP tools out of view for
		// the rest of the run.
		if deltaMsg, ok := a.injectDeferredDelta(ctx, sessionID, session.SummaryMessageID, toolSet); ok {
			msgs = append(msgs, deltaMsg)
		}

		ctx = a.withTaskBudgetRemaining(ctx, session)

		// Preserve original problem and result from the last tool iteration to ensure no dead-loop
		if preserveTail {
			// A threshold compaction may be followed by overflow recovery
			// before any iteration succeeds. Both must keep the same tail.
			msgHistory = append(msgs, preservedTail...)
		} else if hasUserTurn {
			msgHistory = append(msgs, userMsg)
			msgHistory = append(msgHistory, initialInbox...)
		} else {
			// Auto-resume turn or non-interactive re-entry — no
			// user message to re-append.
			msgHistory = append(msgs, resumeTail...)
			msgHistory = append(msgHistory, initialInbox...)
		}

		rememberMessages(seenBackground, msgHistory)

		// Re-count against the same effective threshold that triggered
		// this compaction so the log reflects the step's configured
		// gate, not the global default.
		counted, stillOver := a.countContextTokens(ctx, sessionID, compactionThreshold, msgHistory, toolSet)
		if stillOver {
			logging.Warn(
				"Context compacted, but still exceed context threshold",
				"session_id", sessionID,
				"history_length", len(msgHistory),
				"token_count", counted,
				"cycle", cycle,
			)
		} else {
			logging.Info(
				"Context compacted, continuing with reduced history",
				"session_id", sessionID,
				"history_length", len(msgHistory),
				"token_count", counted,
				"cycle", cycle,
			)
		}
		return counted, true, nil
	}
	// overflowRetried allows one recovery from a provider's "prompt too
	// long" per run, so a history that a compaction cannot shrink enough
	// fails instead of looping.
	overflowRetried := false

	tracker := newCallTracker()

	// Share the stall budget with overflow/reset recovery within one model
	// turn. A successful loop iteration starts a fresh budget; other errors
	// must not reset it and multiply the number of stalled sends.
	stallResends := 0
	callModel := func(callCtx context.Context) (message.Message, *message.Message, error) {
		for {
			turnsUsed++
			observeCompactionInput()
			ensureMedia(msgHistory)
			msg, results, err := a.streamAndHandleEvents(callCtx, sessionID, msgHistory, toolSet, tracker)
			if !isModelCallError(err) || !errors.Is(err, provider.ErrStreamStalled) || callCtx.Err() != nil {
				return msg, results, err
			}
			if stallResends >= maxStallResends {
				return msg, results, fmt.Errorf("model stream stalled after %d resends: %w", maxStallResends, err)
			}
			stallResends++
			a.discardPartialMessage(callCtx, &msg)
			// The failed stream has ended and no tool ran. Only now may
			// queued input join the next request; never cancel for inbox input.
			drained := a.drainInbox(callCtx, sessionID)
			if len(drained) > 0 {
				tracker.Reset()
				msgHistory = append(msgHistory, drained...)
				if preserveTail {
					preservedTail = append(preservedTail, drained...)
				} else {
					initialInbox = append(initialInbox, drained...)
				}
			}
		}
	}

	// finalResult holds the natural-completion event that the inner loop
	// produced. Errors return directly from processGeneration; only the
	// success paths flow through finalResult so the outer non-interactive
	// wait can decide whether to re-cycle.
	var finalResult AgentEvent
	// outerCycles caps the number of "wait for background tasks then re-
	// enter the inner agentic loop" iterations. Bounded by effectiveMaxTurns
	// so a runaway "spawn background, terminal turn, wait, spawn more"
	// pattern cannot exceed the per-Run budget.
	outerCycles := 0
OuterLoop:
	for {
		explicitYield := false
		yieldReady := false
		outerCycles++
		if outerCycles > effectiveMaxTurns {
			// Outer-cycle budget exhausted. Bare drain re-waits do not
			// consume this budget (they live inside a single iteration);
			// only cycles that re-invoke the model count. If tasks are
			// still pending, surface why the run stopped observing them
			// instead of returning silently.
			if opts.NonInteractive {
				if reg := task.GlobalRegistry(); reg != nil {
					if stillPending := reg.PendingForSession(sessionID, nil); len(stillPending) > 0 {
						a.injectWaitTimeoutNote(ctx, sessionID, stillPending,
							fmt.Errorf("outer-cycle budget exhausted after %d turns", effectiveMaxTurns))
					}
				}
			}
			finalResult.TurnsExhausted = true
			break OuterLoop
		}
		for {
			stallResends = 0
			cycles += 1
			// Check for cancellation before each iteration
			select {
			case <-ctx.Done():
				return a.err(ctx.Err())
			default:
				// Continue processing
			}

			etaTokens, shouldTriggerAutoCompaction := a.countContextTokens(ctx, sessionID, compactionThreshold, msgHistory, toolSet)
			// Check if auto-compaction should be triggered before each model call
			// This is crucial for long tool use loops that can exceed context limits
			// NOTE: since tool may provide output exceeding context limit when combined with existing history,
			// we have to do summary, which would "lossy compress" it, providing less context to the following LLM call,
			// but alternative is to fail with context limit, so we do it anyway.
			// The first call of the first outer cycle is skipped: the pre-turn
			// gate just checked it. A non-interactive re-entry's first call is
			// not: the drained completions may have pushed the history over.
			if cfg.AutoCompact && (cycles != 1 || outerCycles > 1) && shouldTriggerAutoCompaction && a.compactionAllowed(sessionID, etaTokens) {
				logging.Info(
					"Auto-compaction triggered during tool use loop",
					"session_id", sessionID,
					"history_length", len(msgHistory),
					"token_count", etaTokens,
					"cycle", cycles,
				)

				// Perform synchronous compaction to shrink context. On a
				// failure, continue anyway - better to risk context overflow
				// than stop completely.
				recounted, compacted, errCompact := compactInLoop(compactionTriggerInLoop, etaTokens, cycles)
				if errCompact != nil {
					return a.err(errCompact)
				}
				if compacted {
					etaTokens = recounted
				}
			}

			// Ensure we don't run into API limitation (max_token to be generated + current tokens count)
			a.provider.AdjustMaxTokens(etaTokens)

			// Check max turns — give the model one final turn to wrap up.
			if cycles > effectiveMaxTurns {
				logging.Warn("Max turns reached, requesting final response", "turns", cycles-1, "max", effectiveMaxTurns, "session_id", sessionID)
				// Every exit from this branch is a turn-budget exhaustion, so
				// each AgentEvent below carries TurnsExhausted: true. The flow
				// runner keys its "is a re-prompt worth a request" decision off
				// it — see AgentEvent.TurnsExhausted.
				// A schema-bearing run (struct_output tool present) MUST end
				// with struct_output, not prose: force tool_choice=struct_output
				// on the wrap-up turn and CAPTURE it, instead of asking for a
				// text summary and discarding the struct_output the model makes.
				// A plain run keeps the free-text wrap-up.
				forceStruct := hasStructOutputTool(toolSet)
				wrapUpPromptFile := "prompts/max_turns.md"
				if forceStruct {
					wrapUpPromptFile = "prompts/max_turns_struct_output.md"
				}
				maxTurnsPrompt, promptErr := AgentPrompts.ReadFile(wrapUpPromptFile)
				if promptErr != nil {
					logging.Warn("Failed to load max_turns prompt", "error", promptErr, "file", wrapUpPromptFile)
					return AgentEvent{
						Type:           AgentEventTypeResponse,
						Message:        agentMessage,
						StructOutput:   structOutput,
						Done:           true,
						TurnsExhausted: true,
					}
				}
				wrapUpMsg, wrapUpErr := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
					Role:  message.User,
					Parts: []message.ContentPart{message.TextContent{Text: string(maxTurnsPrompt)}},
				})
				if wrapUpErr != nil {
					logging.Warn("Failed to create wrap-up message", "error", wrapUpErr)
					return AgentEvent{
						Type:           AgentEventTypeResponse,
						Message:        agentMessage,
						StructOutput:   structOutput,
						Done:           true,
						TurnsExhausted: true,
					}
				}
				msgHistory = append(msgHistory, wrapUpMsg)
				// Pass full toolSet to preserve the cache prefix. For a schema
				// run, force struct_output on this turn (rides genCtx into the
				// provider, which also disables thinking); for a plain run keep
				// the default tool choice and discard any tool calls below.
				finalCtx := ctx
				if forceStruct {
					finalCtx = provider.WithForcedTool(ctx, tools.StructOutputToolName)
				}
				finalMsg, finalToolResults, finalErr := callModel(finalCtx)
				if finalErr != nil {
					if finalMsg.ID != "" {
						a.createErrorToolResults(finalMsg)
						finishReason := message.FinishReasonError
						if errors.Is(finalErr, context.Canceled) {
							finishReason = message.FinishReasonCanceled
						}
						a.finishMessage(ctx, &finalMsg, finishReason)
					}
					if !errors.Is(finalErr, context.Canceled) {
						a.warnIfLikelyContextOverflow(sessionID, etaTokens, finalErr)
					}
					logging.Warn("Failed to get final response after max turns", "error", finalErr)
					return AgentEvent{
						Type:           AgentEventTypeResponse,
						Message:        agentMessage,
						StructOutput:   structOutput,
						Done:           true,
						TurnsExhausted: true,
					}
				}
				if forceStruct {
					// Capture the forced struct_output as the run's output.
					// finalToolResults is nil when the forced turn made no tool
					// call (a provider that ignores forced tool_choice, or an
					// end_turn text reply) — capturing a nil message would
					// panic, so guard on it. On that graceful-degradation path
					// we keep whatever struct_output was captured earlier and
					// let the flow layer's own guard retry.
					if finalToolResults != nil {
						structOutput, structOutputIsErr = captureStructOutput(finalToolResults, structOutput, structOutputIsErr)
					}
					var finalStruct *message.ToolResult
					if structOutput != nil && !structOutputIsErr {
						finalStruct = structOutput
					}
					finalResult = AgentEvent{
						Type:           AgentEventTypeResponse,
						Message:        finalMsg,
						StructOutput:   finalStruct,
						Done:           true,
						TurnsExhausted: true,
					}
					break OuterLoop
				}
				// Plain run: if the model ignored the instruction and made tool
				// calls, discard them — we only want the text content.
				if finalMsg.FinishReason() == message.FinishReasonToolUse {
					logging.Warn("Model made tool calls after max turns wrap-up, discarding them", "session_id", sessionID)
					a.createErrorToolResults(finalMsg)
					a.finishMessage(ctx, &finalMsg, message.FinishReasonEndTurn)
				}
				finalResult = AgentEvent{
					Type:           AgentEventTypeResponse,
					Message:        finalMsg,
					StructOutput:   structOutput,
					Done:           true,
					TurnsExhausted: true,
				}
				break OuterLoop
			}

			// The call's result stays out of agentMessage/toolResults until it
			// succeeds: a recovery compaction below re-appends the previous
			// cycle's pair (preserveTail) from them.
			turnMsg, turnResults, turnErr := callModel(ctx)
			// errorResultsWritten: turnMsg's tool calls already got their
			// error results, so the error path below must not write them twice.
			errorResultsWritten := false
			// overflowAttempted: this turn already went through the overflow
			// recovery below, so the stream-reset resend after it stays out.
			overflowAttempted := false
			// ctx.Err() covers what errors.Is(turnErr, context.Canceled) does
			// not: a run past its deadline (a flow step's timeout) fails its
			// call with DeadlineExceeded, which near the window would classify
			// as an overflow and run a compaction on a dead context.
			if turnErr != nil && !errors.Is(turnErr, provider.ErrStreamStalled) && cfg.AutoCompact && !overflowRetried && ctx.Err() == nil && isModelCallError(turnErr) && !errors.Is(turnErr, context.Canceled) {
				if cause := a.contextOverflowCause(etaTokens, turnErr); cause != "" && a.compactionAllowed(sessionID, etaTokens) {
					// Recover from a call the provider rejected as too long: compact
					// once and send the same turn again, once per run. A
					// modelCallError comes from the response stream, before any
					// tool ran, so nothing runs twice.
					overflowRetried = true
					overflowAttempted = true
					logging.Warn("Model call failed on context size; compacting and retrying the turn once",
						"session_id", sessionID,
						"agent", a.agentID,
						"cause", cause,
						"token_count", etaTokens,
						"context_window", a.provider.Model().ContextWindow,
						"cycle", cycles,
						"error", turnErr,
					)
					a.createErrorToolResults(turnMsg)
					a.finishMessage(ctx, &turnMsg, message.FinishReasonError)
					errorResultsWritten = true
					recounted, compacted, errCompact := compactInLoop(compactionTriggerOverflow, etaTokens, cycles)
					if errCompact != nil {
						return a.err(errCompact)
					}
					if compacted {
						etaTokens = recounted
						a.provider.AdjustMaxTokens(etaTokens)
						observeCompactionInput()
						retryMsg, retryResults, retryErr := callModel(ctx)
						turnMsg, errorResultsWritten = retryMsg, false
						switch {
						case retryErr == nil:
							turnResults, turnErr = retryResults, nil
						case errors.Is(retryErr, context.Canceled), errors.Is(retryErr, provider.ErrStreamStalled):
							turnErr = retryErr
						default:
							// The original error is the one that explains the
							// run's failure; the retry's is logged.
							logging.Warn("Model call failed again after the overflow compaction; returning the original error",
								"session_id", sessionID,
								"retry_error", retryErr,
							)
						}
					}
				}
			}
			// A peer HTTP/2 RST_STREAM the provider did not replay: one after
			// the first streamed event (a replay would duplicate the deltas
			// already appended), or one whose pre-output replays ran out. A
			// model call error comes from the response stream before any tool
			// ran, so the turn is safe to send again: drop the partial message
			// and resend the same history once.
			if turnErr != nil && !overflowAttempted && ctx.Err() == nil && isModelCallError(turnErr) && provider.IsPeerStreamReset(turnErr) {
				logging.Warn("Model stream reset by peer; discarding the partial message and resending the turn once",
					"session_id", sessionID,
					"agent", a.agentID,
					"cycle", cycles,
					"error", turnErr,
				)
				select {
				case <-ctx.Done():
					// Cancelled while waiting: the run ends as cancelled.
					turnErr = ctx.Err()
				case <-time.After(streamResetResendDelay):
				}
				if ctx.Err() == nil {
					a.discardPartialMessage(ctx, &turnMsg)
					observeCompactionInput()
					retryMsg, retryResults, retryErr := callModel(ctx)
					turnMsg, errorResultsWritten = retryMsg, false
					turnResults, turnErr = retryResults, retryErr
				}
			}
			if turnErr != nil {
				if !errorResultsWritten {
					a.createErrorToolResults(turnMsg)
				}
				if errors.Is(turnErr, context.Canceled) {
					a.finishMessage(ctx, &turnMsg, message.FinishReasonCanceled)
					return a.err(ErrRequestCancelled)
				}
				a.warnIfLikelyContextOverflow(sessionID, etaTokens, turnErr)
				a.finishMessage(ctx, &turnMsg, message.FinishReasonError)
				return a.err(fmt.Errorf("failed to process events: %w", turnErr))
			}
			agentMessage, toolResults = turnMsg, turnResults
			if cfg.Debug {
				seqID := (len(msgHistory) + 1) / 2
				toolResultFilepath := logging.WriteToolResultsJson(sessionID, seqID, toolResults)
				logging.Info("Provider stream completed", "reason", agentMessage.FinishReason(), "filepath", toolResultFilepath, "cycle", cycles)
			} else {
				logging.Info("Provider stream completed", "reason", agentMessage.FinishReason(), "cycle", cycles)
			}
			// Explicit stops must survive pending reports and reviewer input.
			// Only a continuing turn may reach inbox delivery or the background wait.
			if isStopFinishReason(agentMessage.FinishReason()) {
				finalResult = AgentEvent{
					Type:         AgentEventTypeResponse,
					Message:      agentMessage,
					StructOutput: structOutput,
					Done:         true,
				}
				break OuterLoop
			}
			// Only an accepted iteration consumes run-entry and resend input.
			// Until then every recovery must keep it; subsequent iterations
			// preserve their current tool/results and newly delivered input.
			initialInbox = nil
			initialResumeTail = nil
			if agentMessage.FinishReason() == message.FinishReasonToolUse {
				if toolResults == nil {
					// Tool results are nil (tool execution failed or returned empty)
					// Create an empty tool results message to allow the LLM to provide a final response
					logging.Warn("Tool results are nil, creating empty tool results message to allow final response", "session_id", sessionID)
					emptyToolMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
						Role:  message.Tool,
						Parts: []message.ContentPart{message.TextContent{Text: "Tool execution completed with no results."}},
					})
					if err != nil {
						logging.Warn("Failed to create empty tool results message", "error", err)
						// If we can't create the message, just return what we have
						return AgentEvent{
							Type:    AgentEventTypeResponse,
							Message: agentMessage,
							Done:    true,
						}
					}
					toolResults = &emptyToolMsg
				} else {
					structOutput, structOutputIsErr = captureStructOutput(toolResults, structOutput, structOutputIsErr)
				}

				msgHistory = append(msgHistory, agentMessage, *toolResults)
				msgHistory = append(msgHistory, toolResults.FollowUpMessages...)
				preservedTail = []message.Message{agentMessage, *toolResults}

				// The model called question without message again after the
				// guard dropped such a call: end the turn here instead of
				// relying on it to follow the drop result (question_guard.go).
				// Like the other explicit stops, pending reports and reviewer
				// input wait for the next run.
				if questionGuardEndedTurn(toolResults) {
					logging.Warn("Ending turn: question called without message after a drop", "session_id", sessionID, "agent", a.agentID)
					a.finishMessage(ctx, &agentMessage, message.FinishReasonEndTurn)
					finalResult = AgentEvent{
						Type:         AgentEventTypeResponse,
						Message:      agentMessage,
						StructOutput: structOutput,
						Done:         true,
					}
					break OuterLoop
				}

				var reports []message.Message
				msgHistory, reports = a.appendBackgroundReports(ctx, sessionID, msgHistory, seenBackground)
				preservedTail = append(preservedTail, reports...)
				if len(reports) > 0 {
					tracker.Reset()
				}

				// Reviewer input that reached an interactive step's inbox
				// while this turn ran follows the tool results as user
				// messages, so the next model call reads it. Nothing is
				// streaming or executing here, and the tool_use → tool_result
				// pairing stays intact.
				drained := a.drainInbox(ctx, sessionID)
				if len(drained) > 0 {
					tracker.Reset()
				}
				msgHistory = append(msgHistory, drained...)
				preservedTail = append(preservedTail, drained...)

				if yielded(toolResults) {
					explicitYield = true
					yieldReady = len(reports) > 0 || len(drained) > 0
					if yieldReady && opts.NonInteractive {
						recordReadyBackgroundWait(ctx, sessionID, len(reports)/2)
					}
					reg := task.GlobalRegistry()
					if !opts.NonInteractive && (yieldReady || reg == nil || len(reg.PendingForSession(sessionID, nil)) == 0) {
						preserveTail = true
						continue
					}
					finalResult = AgentEvent{Type: AgentEventTypeResponse, Message: agentMessage, StructOutput: structOutput, Done: true}
					break
				}

				// struct_output is contractually the model's terminal tool call:
				// the accepted result IS the run's output and nothing downstream
				// consumes a post-struct_output assistant turn. Skip the wrap-up
				// round-trip — on long reasoning sessions it is the largest,
				// most throttle-prone request of the whole run, and a provider
				// retry storm there has stranded fully-completed steps until the
				// job deadline killed them.
				//
				// With background tasks pending we cannot finish here (their
				// completions would be enqueued onto a finished session), so we
				// fall through to the pre-existing path: give the model its
				// wrap-up turn; when that turn ends the outer loop BLOCKS in
				// drainSessionTasks (WaitForActiveTasks — no busy-spin) and then
				// re-enters this loop so the model reacts to the completions. A
				// struct_output re-emitted on that later pass finishes the run
				// through this same branch. Bounded by effectiveMaxTurns like
				// any other cycle.
				_, structThisTurn := toolResults.StructOutput()
				if structOutput != nil && !structOutputIsErr && (len(drained) > 0 || len(reports) > 0) {
					// Reviewer input or a report arrived after (or while) the output was
					// produced: give the model another cycle to read it.
					// max_turns bounds how often this can happen.
					logging.Info("struct_output accepted but new input arrived — reopening the run", "session_id", sessionID, "cycle", cycles, "messages", len(drained)+len(reports))
					structOutputReopened = true
				} else if structOutput != nil && !structOutputIsErr && (!structOutputReopened || structThisTurn) {
					pendingTasks := 0
					if opts.NonInteractive {
						if reg := task.GlobalRegistry(); reg != nil {
							pendingTasks = len(reg.PendingForSession(sessionID, nil))
						}
					}
					if pendingTasks == 0 && opts.NonInteractive {
						// The last task may have completed between the report
						// scan above and this pending check. Its pair is durable
						// before MarkFinished: read again before accepting output.
						late, err := a.backgroundMessages(ctx, sessionID, seenBackground)
						if err != nil {
							return a.err(fmt.Errorf("read final background reports: %w", err))
						}
						if len(late) > 0 {
							rememberMessages(seenBackground, late)
							msgHistory = append(msgHistory, late...)
							preservedTail = append(preservedTail, late...)
							structOutputReopened = true
							preserveTail = true
							tracker.Reset()
							continue
						}
					}
					if pendingTasks == 0 {
						logging.Info("struct_output accepted — finishing run without wrap-up turn", "session_id", sessionID, "cycle", cycles)
						finalResult = AgentEvent{
							Type:         AgentEventTypeResponse,
							Message:      agentMessage,
							StructOutput: structOutput,
							Done:         true,
						}
						break OuterLoop
					}
					logging.Info("struct_output accepted but background tasks pending — continuing to the wait cycle", "session_id", sessionID, "pending_count", pendingTasks)
				}

				preserveTail = true
				continue
			}
			// A run does not end while reviewer input waits in its inbox:
			// store it after this turn and call the model again. The extra
			// cycle counts against max_turns like any other.
			if drained := a.drainInbox(ctx, sessionID); len(drained) > 0 {
				tracker.Reset()
				logging.Info("Reviewer input waiting at turn end — running another cycle", "session_id", sessionID, "cycle", cycles, "messages", len(drained))
				msgHistory = append(msgHistory, agentMessage)
				msgHistory = append(msgHistory, drained...)
				preservedTail = append([]message.Message{agentMessage}, drained...)
				preserveTail = true
				if structOutput != nil && !structOutputIsErr {
					structOutputReopened = true
				}
				continue
			}
			finalResult = AgentEvent{
				Type:         AgentEventTypeResponse,
				Message:      agentMessage,
				StructOutput: structOutput,
				Done:         true,
			}
			break
		}
		// Interactive sessions release the slot on yield, allowing chat/TUI
		// user queues to run; reports use the existing idle auto-resume path.
		// Flow runs keep the slot and wait in place under the step's agent.
		if !opts.NonInteractive {
			break OuterLoop
		}
		if !explicitYield {
			msgHistory = append(msgHistory, agentMessage)
		}
		reg := task.GlobalRegistry()
		hadPending := reg != nil && len(reg.PendingForSession(sessionID, nil)) > 0
		var fresh []message.Message
		var waitErr error
		if !yieldReady {
			trigger := "end_turn"
			if explicitYield {
				trigger = "yield"
			}
			fresh, waitErr = a.waitForBackgroundReport(ctx, reg, sessionID, seenBackground, trigger)
		}
		if waitErr != nil {
			if reg != nil {
				a.injectWaitTimeoutNote(ctx, sessionID, reg.PendingForSession(sessionID, nil), waitErr)
			}
			if explicitYield {
				return a.err(waitErr)
			}
			break OuterLoop
		}
		drained := a.drainInbox(ctx, sessionID)
		if !explicitYield && !hadPending && len(fresh) == 0 && len(drained) == 0 {
			break OuterLoop
		}
		rememberMessages(seenBackground, fresh)
		msgHistory = append(msgHistory, fresh...)
		msgHistory = append(msgHistory, drained...)
		// The next call may compact immediately. Preserve every newly
		// delivered report and reviewer message verbatim after its summary.
		if len(fresh)+len(drained) > 0 {
			if !yieldReady {
				preservedTail = nil
			}
			preservedTail = append(append(preservedTail, fresh...), drained...)
			preserveTail = true
		} else {
			// A report delivered alongside yield is already in preservedTail.
			preserveTail = yieldReady
		}
		if structOutput != nil && !structOutputIsErr && (preserveTail || yieldReady) {
			structOutputReopened = true
		}
		msgs = msgHistory
		rememberMessages(seenBackground, msgHistory)
		tracker.Reset()
		cycles = 0
		hasUserTurn = false
		initialInbox = nil
		initialResumeTail = nil
	}
	return finalResult
}

func isStopFinishReason(reason message.FinishReason) bool {
	switch reason {
	case message.FinishReasonPermissionDenied, message.FinishReasonCanceled, message.FinishReasonError:
		return true
	default:
		return false
	}
}

// drainSessionTasks blocks until the session has NO pending background
// tasks, or ctx is cancelled. WaitForActiveTasks keeps its snapshot-at-
// start semantics (tasks registered after a wait begins are not observed
// by that wait), so after each clean return the pending set is re-read
// and the wait repeats — covering tasks that appeared during the previous
// wait window. Returns nil once drained, ctx.Err() on cancellation. The
// loop cannot spin hot: a non-empty re-read means at least one running
// task, and the next wait blocks on it.
func drainSessionTasks(ctx context.Context, reg task.Registry, sessionID string, stalls stallPolicy) error {
	for {
		if err := waitForTasksWithProgress(ctx, reg, sessionID, stalls); err != nil {
			return err
		}
		remaining := reg.PendingForSession(sessionID, nil)
		if len(remaining) == 0 {
			return nil
		}
		logging.Info(
			"Non-interactive drain: tasks registered after the wait snapshot; re-waiting",
			"session_id", sessionID,
			"pending_count", len(remaining),
		)
	}
}

// drainProgressInterval is how often the non-interactive drain reports the
// tasks it is still waiting on. A var, not a const, so tests can shorten it.
var drainProgressInterval = 60 * time.Second

// waitForTasksWithProgress is WaitForActiveTasks plus a periodic report of
// what is still pending.
//
// Purely observability. The ticker NEVER shortens or ends the wait: per the
// background-tasks spec the surrounding ctx is the sole deadline source, and a
// future reader must not mistake this timer for a deadline. It exists because
// the drain otherwise logs once on entry and then nothing, so a step legitimately
// held open by a long task is indistinguishable in the log from a hung or dead
// process — a production wedge once produced 1h50m of unbroken silence.
func waitForTasksWithProgress(ctx context.Context, reg task.Registry, sessionID string, stalls stallPolicy) error {
	opts := task.WaitOptions{IncludeMonitor: true}
	// Nothing pending: the wait returns immediately, so no report is warranted.
	if len(reg.PendingForSession(sessionID, nil)) == 0 {
		return reg.WaitForActiveTasks(ctx, sessionID, opts)
	}

	// Buffered so the waiter goroutine can always finish even if we stop
	// reading; we only leave this function once done has fired, and ctx
	// cancellation makes WaitForActiveTasks return, so it cannot outlive us.
	done := make(chan error, 1)
	go func() { done <- reg.WaitForActiveTasks(ctx, sessionID, opts) }()

	ticker := time.NewTicker(drainProgressInterval)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			pending := reg.PendingForSession(sessionID, nil)
			if len(pending) == 0 {
				continue
			}
			stalls.killStalled(ctx, reg, pending)
			logging.Info(
				"Non-interactive drain: still waiting on background tasks",
				"session_id", sessionID,
				"pending_count", len(pending),
				"pending", formatPendingTasks(pending),
			)
		}
	}
}

// stallPolicy carries what the drain needs to judge a subagent stalled. Passed
// in rather than reached for so the drain stays independent of the agent; the
// zero value disables detection, which is what every non-agent caller wants.
type stallPolicy struct {
	threshold time.Duration
	// lastProgress reports when the task last showed progress. The bool is
	// "known": false means the probe could not answer, and an unknown answer
	// MUST NOT be turned into a timestamp — a stale-looking one (StartedAt, or
	// the zero time) reads as a stall for any task older than the threshold and
	// would kill healthy long-running work on one failed read.
	lastProgress func(context.Context, *task.Task) (time.Time, bool)
}

func (p stallPolicy) enabled() bool { return p.threshold > 0 && p.lastProgress != nil }

// killStalled terminates pending subagent tasks whose LLM loop has
// demonstrably stopped turning, so the drain can return for its ordinary reason
// (every task terminal) instead of parking until the flow deadline.
//
// This is NOT a timeout on the wait: the wait still has no deadline of its own,
// and no task that is making progress is ever terminated however long it runs.
// It acts on task lifecycle, exactly as taskstop does.
//
// Scope is KindTask alone, by explicit kind check. bash and monitor tasks carry
// a real *os.Process, so the OS already answers whether they are alive — and a
// monitor polling an external source is SUPPOSED to sit silent until its
// pattern matches, bounded by max_events / taskstop / process exit. Inferring
// death from silence there would break the tool.
func (p stallPolicy) killStalled(ctx context.Context, reg task.Registry, pending []*task.Task) {
	if !p.enabled() {
		return
	}
	for _, t := range pending {
		if t.Kind != task.KindTask {
			continue
		}
		if t.AgentSessionID == "" {
			// The only site that registers a KindTask records this, so an empty
			// value means that wiring regressed — which silently disables
			// detection for the task. Skip it (a missing signal is never
			// evidence of a stall) but say so, or the regression is invisible.
			logging.Warn("Subagent task has no recorded session; skipping stall detection for it",
				"task_id", t.ID, "parent_session_id", t.SessionID)
			continue
		}
		last, known := p.lastProgress(ctx, t)
		if !known {
			continue
		}
		age := time.Since(last)
		if age < p.threshold {
			continue
		}
		if err := reg.Kill(t.ID); err != nil {
			// Already terminal or gone: it finished between the pending
			// snapshot and here, which is the benign race.
			continue
		}
		logging.Warn(
			"Killed stalled background task: no progress on its session past the threshold",
			"task_id", t.ID,
			"agent_session_id", t.AgentSessionID,
			"parent_session_id", t.SessionID,
			"last_progress_age", age.Round(time.Second),
			"threshold", p.threshold,
		)
	}
}

// stallPolicy builds the drain's stall policy from config. A non-positive
// configured threshold disables detection.
func (a *agent) stallPolicy() stallPolicy {
	threshold := config.Get().TaskStallThreshold()
	warnUnsafeStallThreshold(threshold)
	return stallPolicy{
		threshold:    threshold,
		lastProgress: a.lastSubagentProgress,
	}
}

var stallThresholdWarnOnce sync.Once

// warnUnsafeStallThreshold reports MCP servers whose per-call budget meets or
// exceeds the stall threshold. A subagent is silent for the whole of a blocking
// call, so such a server means healthy work gets killed mid-call — the one
// constraint an operator has to hold, and otherwise enforced only by docs.
func warnUnsafeStallThreshold(threshold time.Duration) {
	if threshold <= 0 {
		return
	}
	stallThresholdWarnOnce.Do(func() {
		for name, m := range config.ResolveMCPServers() {
			if budget := resolveCallToolTimeout(m); budget >= threshold {
				logging.Warn(
					"MCP call budget meets or exceeds the subagent stall threshold; healthy subagents may be killed mid-call — raise backgroundTasks.stallThreshold above it",
					"server", name, "call_budget", budget, "stall_threshold", threshold,
				)
			}
		}
	})
}

// lastSubagentProgress reports when the subagent's session last showed signs of
// life. Any persisted message counts — a generation, a tool call, or a tool
// result — and UpdatedAt is preferred over CreatedAt because processEvent
// updates the assistant row on every delta, so a long streaming generation
// registers as progress rather than as silence.
//
// Returns known=false rather than a timestamp whenever it cannot answer. That
// distinction is the safety property: a read error is not evidence of a stall,
// and substituting StartedAt here would kill any healthy task already older
// than the threshold the first time the session store hiccups — or the moment
// the step ctx is cancelled and database/sql starts refusing queries.
func (a *agent) lastSubagentProgress(ctx context.Context, t *task.Task) (time.Time, bool) {
	msgs, err := a.messages.ListLatest(ctx, t.AgentSessionID, 1)
	return progressFromMessages(msgs, err, t.StartedAt)
}

// progressFromMessages is the decision in lastSubagentProgress, split out so it
// is testable without a session store — the inversion it guards against (an
// unknown read reported as an old timestamp) is silent and kills healthy work,
// so it needs direct coverage rather than coverage through a fake probe.
func progressFromMessages(msgs []message.Message, err error, startedAt time.Time) (time.Time, bool) {
	if err != nil || len(msgs) == 0 {
		return time.Time{}, false
	}
	last := msgs[len(msgs)-1]
	ts := last.UpdatedAt
	if last.CreatedAt > ts {
		ts = last.CreatedAt
	}
	if ts <= 0 {
		return time.Time{}, false
	}
	// Clamp to StartedAt: clock skew or a backdated row must not age the task
	// past the threshold on its own.
	if progress := time.Unix(ts, 0); progress.After(startedAt) {
		return progress, true
	}
	return startedAt, true
}

// formatPendingTasks renders pending tasks as "<id>(<kind>,age=<d>)" joined by
// commas, for a single structured log field.
func formatPendingTasks(pending []*task.Task) string {
	parts := make([]string, 0, len(pending))
	for _, t := range pending {
		parts = append(parts, fmt.Sprintf("%s(%s,age=%s)",
			t.ID, t.Kind, time.Since(t.StartedAt).Round(time.Second)))
	}
	return strings.Join(parts, ", ")
}

// injectWaitTimeoutNote writes a synthetic Assistant text message into
// the session enumerating still-pending background tasks at the moment
// the non-interactive wait was cancelled. Marked Synthetic:true so the
// bridge filter skips it for outbound chat indicators; transcript / SSE
// / model-on-re-invocation consumers still observe it as ambient context.
func (a *agent) injectWaitTimeoutNote(ctx context.Context, sessionID string, pending []*task.Task, waitErr error) {
	var b strings.Builder
	fmt.Fprintf(&b, "[wait-timeout] %d background task(s) did not complete before the non-interactive wait ended (%v).\n", len(pending), waitErr)
	for _, t := range pending {
		fmt.Fprintf(&b,
			" - task_id=%s kind=%s started=%s output_file=%s",
			t.ID, string(t.Kind), t.StartedAt.UTC().Format(time.RFC3339), t.OutputPath,
		)
		if t.Description != "" {
			fmt.Fprintf(&b, " desc=%q", t.Description)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nThe step's terminal turn above was produced WITHOUT observing these tasks' completions. ")
	b.WriteString("On any subsequent agent.Run on this session, inspect the per-task output_file before re-spawning equivalent work, ")
	b.WriteString("or call `tasklist` to confirm whether the tasks are still running.")
	// Write with a background context so a cancelled parent ctx doesn't
	// silently drop the note (the whole point is observability after the
	// caller's deadline already elapsed).
	writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ctx // reserved for future enrichment (langfuse trace ID, etc.)
	if _, err := a.messages.Create(writeCtx, sessionID, message.CreateMessageParams{
		Role:      message.Assistant,
		Parts:     []message.ContentPart{message.TextContent{Text: b.String()}},
		Synthetic: true,
	}); err != nil {
		logging.Warn("Failed to inject wait-timeout note", "session_id", sessionID, "err", err)
	}
}

// drainInbox stores every reviewer input waiting in the session's inbox
// as its own user message, oldest first, and reports the stored items to
// the inbox's delivery hook (the bridge acknowledges their ids). Only
// interactive flow steps ever have input queued, so for every other
// session this is one map lookup. An item the store refuses is logged and
// left unacknowledged, so its sender can re-send it.
func (a *agent) drainInbox(ctx context.Context, sessionID string) []message.Message {
	var durable []message.Message
	if drain, ok := tools.FlowInboxHandler(ctx).(func(context.Context, string) ([]message.Message, error)); ok {
		var err error
		durable, err = drain(ctx, sessionID)
		if err != nil {
			logging.Warn("Could not deliver durable flow input", "session_id", sessionID, "reason", "flow_input_rejected")
			return nil
		}
	}
	box := inbox.Default()
	items, finish := box.DrainForDelivery(sessionID)
	defer finish()
	defer func() {
		for _, it := range items {
			if it.Release != nil {
				it.Release()
			}
		}
	}()
	if len(items) == 0 {
		return durable
	}
	stored := append(make([]message.Message, 0, len(durable)+len(items)), durable...)
	delivered := make([]inbox.Item, 0, len(items))
	for i, it := range items {
		var parts []message.ContentPart
		if it.Text != "" {
			parts = append(parts, message.TextContent{Text: it.Text})
		}
		for _, att := range it.Attachments {
			parts = append(parts, message.AttachmentParts(message.Attachment{FileName: att.Name, MimeType: att.MIMEType, Content: att.Data})...)
		}
		msg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{Role: message.User, Parts: parts})
		if err != nil {
			if it.Failed != nil {
				it.Failed()
			}
			logging.Warn("Failed to store reviewer input from the inbox", "session_id", sessionID, "reason", "flow_input_rejected")
			continue
		}
		if it.Release != nil {
			it.Release()
			items[i].Release = nil
		}
		stored = append(stored, msg)
		delivered = append(delivered, it)
	}
	box.Delivered(sessionID, delivered)
	return stored
}

func (a *agent) createUserMessage(ctx context.Context, sessionID, content string, attachmentParts []message.ContentPart) (message.Message, error) {
	return a.createUserMessageWithID(ctx, sessionID, content, attachmentParts, "")
}

func (a *agent) createUserMessageWithID(ctx context.Context, sessionID, content string, attachmentParts []message.ContentPart, id string) (message.Message, error) {
	var parts []message.ContentPart
	if content != "" {
		parts = append(parts, message.TextContent{Text: content})
	}
	parts = append(parts, attachmentParts...)
	return a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		ID:    id,
		Role:  message.User,
		Parts: parts,
	})
}

func (a *agent) streamAndHandleEvents(ctx context.Context, sessionID string, msgHistory []message.Message, toolSet []tools.BaseTool, tracker *callTracker) (message.Message, *message.Message, error) {
	if err := tools.CheckFlowOwnership(ctx); err != nil {
		return message.Message{}, nil, fmt.Errorf("flow ownership lost before generation: %w", err)
	}
	eventChan := a.provider.StreamResponse(ctx, msgHistory, toolSet)

	assistantMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:  message.Assistant,
		Parts: []message.ContentPart{},
		Model: a.provider.Model().ID,
	})
	if err != nil {
		return assistantMsg, nil, fmt.Errorf("failed to create assistant message: %w", err)
	}

	ctx = context.WithValue(ctx, tools.MessageIDContextKey, assistantMsg.ID)

	// Process provider response first
	for event := range eventChan {
		if processErr := a.processEvent(ctx, sessionID, &assistantMsg, event); processErr != nil {
			// Marked as the provider's: only these happen before any tool
			// ran, so only these may be retried (processGeneration's
			// overflow recovery).
			return assistantMsg, nil, &modelCallError{err: processErr}
		}
		if ctx.Err() != nil {
			return assistantMsg, nil, ctx.Err()
		}
	}
	// The person has read this text by now; an interrupted run keeps it as
	// its trace output (traceRunOutput).
	runTraceFrom(ctx).noteAssistantText(assistantText(&assistantMsg))

	// Process tool calls
	toolResults := make([]message.ToolResult, len(assistantMsg.ToolCalls()))
	toolCalls := assistantMsg.ToolCalls()
	// unexecuted marks the calls answered without running them (tool not
	// found, loop detected, blocked by a PreToolUse hook): no progress, for
	// the rule-denial breaker. Each index has one writer, as with toolResults.
	unexecuted := make([]bool, len(toolCalls))
	deliveredInput := make([]bool, len(toolCalls))
	followUps := make([]*question.FollowUp, len(toolCalls))
	storedFollowUps := map[*question.FollowUp]bool{}
	defer func() {
		for _, f := range followUps {
			if f != nil && !storedFollowUps[f] && f.Failed != nil {
				f.Failed()
			}
			if f != nil && f.Release != nil {
				f.Release()
			}
		}
	}()
	executed := make([]bool, len(toolCalls))
	compositions := make([]*tools.CompositionOutcome, len(toolCalls))
	isComposition := make([]bool, len(toolCalls))
	controlErrors := make([]error, len(toolCalls))
	var recordMu sync.Mutex

	// record writes a tool result into the shared toolResults slice and
	// emits a per-part SSE event for the same tool. Each call must own a
	// unique index — the parallel-group goroutines below preserve this
	// invariant by passing entry.index, which is assigned during phase 1.
	// Concurrent invocation from those goroutines is safe: the broker's
	// Publish takes RLock. Serialize tracker observations across parallel results.
	record := func(index int, tr message.ToolResult) {
		recordMu.Lock()
		defer recordMu.Unlock()
		tc := toolCalls[index]
		// Only an actual delivered answer is new input. Automatic defaults and
		// unanswered notifications still need repetition protection.
		answered := tc.Name == tools.QuestionToolName && deliveredInput[index] && !tr.IsError
		if answered {
			tracker.Reset()
		}
		if !answered && executed[index] && !isComposition[index] && provider.ForcedTool(ctx) != tc.Name && tracker.Track(tc.Name, tc.Input, tr) {
			tr = message.ToolResult{
				ToolCallID: tc.ID, Name: tc.Name,
				Content: loopDetectedMessage(tc.Name, tracker.Streak(tc.Name)), IsError: true,
			}
		}
		toolResults[index] = tr
		a.messages.PublishPart(sessionID, assistantMsg.ID, tr)
	}

	ctx = tools.WithCompositionRuntime(ctx, tools.CompositionRuntime{
		Catalog:         a.compositionCatalog,
		DisableParallel: !a.allowParallelism,
		Check: func(childCtx context.Context, name string) error {
			_, err := a.compositionChildTool(childCtx, name)
			return err
		},
		Dispatch: func(childCtx context.Context, call tools.ToolCall) tools.CompositionChildOutcome {
			return a.dispatchCompositionChild(childCtx, sessionID, call, tracker, &recordMu)
		},
	})
	blocked := func(name, input string) (bool, int) {
		recordMu.Lock()
		defer recordMu.Unlock()
		return tracker.Blocked(name, input), tracker.Streak(name)
	}

	// Phase 1: Pre-processing (synchronous) — resolve tools, loop detection, classify parallelism
	type toolEntry struct {
		index    int
		tool     tools.BaseTool
		toolCall message.ToolCall
		parallel bool
	}
	var parallelGroup []toolEntry
	var sequentialGroup []toolEntry

	allToolCalls := make([]tools.ToolCall, len(toolCalls))
	for i, tc := range toolCalls {
		allToolCalls[i] = tools.ToolCall{ID: tc.ID, Name: tc.Name, Input: tc.Input, TaskSessionID: tc.TaskSessionID}
	}

	for i, toolCall := range toolCalls {
		// A flow step's denyTools already kept these out of the tool set
		// (deniedToolsRegistry); this refuses one that reaches dispatch
		// anyway, such as a name the model invented or a set built before
		// the list applied.
		if tools.IsToolDenied(ctx, toolCall.Name) {
			logging.Warn("Refusing a tool call the flow step denies", "tool", toolCall.Name, "session_id", sessionID)
			record(i, message.ToolResult{
				ToolCallID: toolCall.ID,
				Name:       toolCall.Name,
				Content:    fmt.Sprintf("Tool %s is not available in this flow step (denyTools).", toolCall.Name),
				IsError:    true,
			})
			unexecuted[i] = true
			continue
		}
		var tool tools.BaseTool
		for _, availableTool := range toolSet {
			if availableTool.Info().Name == toolCall.Name {
				tool = availableTool
				break
			}
		}
		if tool == nil {
			record(i, message.ToolResult{
				ToolCallID: toolCall.ID,
				Name:       toolCall.Name,
				Content:    fmt.Sprintf("Tool not found: %s", toolCall.Name),
				IsError:    true,
			})
			unexecuted[i] = true
			continue
		}

		// The forced tool (struct_output on a forcing wrap-up turn) is the run's
		// guaranteed terminal action: never let loop detection block it, even if
		// the model re-emitted byte-identical input across the preceding turns
		// (exactly the struggling-model case the forcing exists to rescue). The
		// wrap-up turn breaks the loop right after, so skipping streak
		// bookkeeping for the forced tool is harmless. Also covers the whole-run
		// ForceStructOutput path (RunWith).
		// Parallel calls are admitted together before dispatch. Sequential calls
		// must be checked immediately before execution: earlier results in this
		// batch can establish a loop or deliver input that clears one.
		isComposition[i] = tools.IsMCPCompositionTool(tool)
		parallel := toolCall.Name != tools.QuestionToolName && a.allowParallelism && tool.AllowParallelism(allToolCalls[i], allToolCalls)
		if isBlocked, streak := blocked(toolCall.Name, toolCall.Input); parallel && !isComposition[i] && provider.ForcedTool(ctx) != toolCall.Name && isBlocked {
			logging.Warn("Tool call loop detected",
				"tool", toolCall.Name,
				"streak", streak,
				"session_id", sessionID,
			)
			record(i, message.ToolResult{
				ToolCallID: toolCall.ID,
				Name:       toolCall.Name,
				Content:    loopDetectedMessage(toolCall.Name, streak),
				IsError:    true,
			})
			unexecuted[i] = true
			continue
		}

		entry := toolEntry{index: i, tool: tool, toolCall: toolCall}
		if parallel {
			entry.parallel = true
			parallelGroup = append(parallelGroup, entry)
		} else {
			sequentialGroup = append(sequentialGroup, entry)
		}
	}

	logging.Debug("Tool execution groups",
		"parallel", len(parallelGroup),
		"sequential", len(sequentialGroup),
		"session_id", sessionID,
	)

	// ruleDenied marks the calls a configured permission rule denied. Those
	// are reported to the model and the run goes on, unlike a human's
	// rejection; the breaker on tracker bounds them (permission_denial.go).
	// Each index has one writer, as with toolResults.
	ruleDenied := make([]bool, len(toolCalls))

	// Phase 2: Execute parallel group concurrently
	permissionDenied := false
	if len(parallelGroup) > 0 {
		permCtx, permCancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		for _, entry := range parallelGroup {
			wg.Add(1)
			go func(e toolEntry) {
				defer wg.Done()
				result := make(chan tools.CompositionChildOutcome, 1)
				go func() { result <- a.dispatchTool(permCtx, ctx, sessionID, e.tool, allToolCalls[e.index], false) }()
				var out tools.CompositionChildOutcome
				select {
				case out = <-result:
				case <-permCtx.Done():
					return
				}
				executed[e.index] = out.Executed
				unexecuted[e.index] = !out.Executed
				deliveredInput[e.index] = out.Response.UserInputDelivered
				followUps[e.index] = out.Response.FollowUp
				ruleDenied[e.index] = out.RuleDenied
				compositions[e.index] = out.Response.Composition
				controlErrors[e.index] = out.ControlErr
				record(e.index, dispatchResult(e.toolCall, out))
				if errors.Is(out.ControlErr, permission.ErrorPermissionDenied) {
					permCancel()
				}

			}(entry)
		}
		waitDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
			// all parallel tools completed
		case <-ctx.Done():
			<-waitDone // wait for goroutines to drain after cancellation
		}
		permCancel()

		// Check if any parallel tool returned permission denied
		for _, entry := range parallelGroup {
			r := &toolResults[entry.index]
			if (r.IsError && r.Content == "Permission denied") || errors.Is(controlErrors[entry.index], permission.ErrorPermissionDenied) {
				permissionDenied = true
				break
			}
		}
	}

	// Check for user cancellation after parallel group
	if ctx.Err() != nil {
		a.finishMessage(context.Background(), &assistantMsg, message.FinishReasonCanceled)
		for i, tc := range toolCalls {
			if toolResults[i].ToolCallID == "" {
				record(i, message.ToolResult{
					ToolCallID: tc.ID,
					Name:       tc.Name,
					Content:    ToolExecutionCanceledMessage,
					IsError:    true,
				})
			}
		}
		goto out
	}

	// If permission denied in parallel group, skip sequential and fill remaining
	if permissionDenied {
		for _, entry := range sequentialGroup {
			record(entry.index, message.ToolResult{
				ToolCallID: entry.toolCall.ID,
				Name:       entry.toolCall.Name,
				Content:    ToolExecutionCanceledMessage,
				IsError:    true,
			})
		}
		// Fill any unset parallel results (cancelled mid-flight)
		for _, entry := range parallelGroup {
			if toolResults[entry.index].ToolCallID == "" {
				record(entry.index, message.ToolResult{
					ToolCallID: entry.toolCall.ID,
					Name:       entry.toolCall.Name,
					Content:    ToolExecutionCanceledMessage,
					IsError:    true,
				})
			}
		}
		a.finishMessage(ctx, &assistantMsg, message.FinishReasonPermissionDenied)
		goto out
	}

	// Phase 3: Execute sequential group
	for _, entry := range sequentialGroup {
		select {
		case <-ctx.Done():
			a.finishMessage(context.Background(), &assistantMsg, message.FinishReasonCanceled)
			record(entry.index, message.ToolResult{
				ToolCallID: entry.toolCall.ID,
				Name:       entry.toolCall.Name,
				Content:    ToolExecutionCanceledMessage,
				IsError:    true,
			})
			// Fill remaining sequential entries
			for _, remaining := range sequentialGroup {
				if toolResults[remaining.index].ToolCallID == "" {
					record(remaining.index, message.ToolResult{
						ToolCallID: remaining.toolCall.ID,
						Name:       remaining.toolCall.Name,
						Content:    ToolExecutionCanceledMessage,
						IsError:    true,
					})
				}
			}
			goto out
		default:
		}

		// A prior question in this batch may fail validation or be blocked.
		// Decide only once its result tells us whether its message was shown.
		i, toolCall := entry.index, entry.toolCall
		if toolCall.Name == tools.QuestionToolName {
			verdict, held := a.questionGuardVerdict(sessionID, msgHistory, assistantMsg, i, toolResults[:i])
			if verdict != questionPass {
				switch verdict {
				case questionEndTurn:
					logging.Warn("Dropping a question the user would see without an answer and ending the turn",
						"session_id", sessionID, "agent", a.agentID, "hold_backs", held)
				case questionDrop:
					logging.Warn("Dropping a question the user would see without an answer",
						"session_id", sessionID, "agent", a.agentID, "hold_backs", held)
				default:
					logging.Info("Holding back a question the user would see without an answer",
						"session_id", sessionID, "agent", a.agentID, "hold_backs", held)
				}
				record(i, message.ToolResult{
					ToolCallID: toolCall.ID,
					Name:       toolCall.Name,
					Content:    questionGuardResult(verdict),
				})
				unexecuted[i] = true
				continue
			}
		}

		if isBlocked, streak := blocked(entry.toolCall.Name, entry.toolCall.Input); !isComposition[entry.index] && provider.ForcedTool(ctx) != entry.toolCall.Name && isBlocked {
			logging.Warn("Tool call loop detected", "tool", entry.toolCall.Name, "streak", streak, "session_id", sessionID)
			record(entry.index, message.ToolResult{
				ToolCallID: entry.toolCall.ID, Name: entry.toolCall.Name,
				Content: loopDetectedMessage(entry.toolCall.Name, streak), IsError: true,
			})
			unexecuted[entry.index] = true
			continue
		}

		out := a.dispatchTool(ctx, ctx, sessionID, entry.tool, allToolCalls[entry.index], false)
		executed[entry.index] = out.Executed
		unexecuted[entry.index] = !out.Executed
		deliveredInput[entry.index] = out.Response.UserInputDelivered
		followUps[entry.index] = out.Response.FollowUp
		ruleDenied[entry.index] = out.RuleDenied
		compositions[entry.index] = out.Response.Composition
		controlErrors[entry.index] = out.ControlErr
		record(entry.index, dispatchResult(entry.toolCall, out))
		if out.ControlErr != nil {
			reason := message.FinishReasonCanceled
			if errors.Is(out.ControlErr, permission.ErrorPermissionDenied) {
				reason = message.FinishReasonPermissionDenied
			}
			for _, remaining := range sequentialGroup {
				if toolResults[remaining.index].ToolCallID == "" {
					record(remaining.index, message.ToolResult{ToolCallID: remaining.toolCall.ID, Name: remaining.toolCall.Name,
						Content: ToolExecutionCanceledMessage, IsError: true})
				}
			}
			a.finishMessage(context.Background(), &assistantMsg, reason)
			break
		}

	}

	// Phase 4: rule denials left the turn going on; end the run here, as a
	// human's rejection does, once the model keeps hitting them. A turn a
	// rejection already finished is not counted. A turn that delivered an
	// accepted struct_output is not ended either: the run finishes on it
	// anyway, and processGeneration only captures struct_output from a turn
	// still finished with tool_use, so ending it here would drop the output.
	if assistantMsg.FinishReason() == message.FinishReasonToolUse {
		denied := countTrue(ruleDenied)
		progressed := len(toolCalls) - denied - countTrue(unexecuted)
		for i := range toolCalls {
			if !isComposition[i] {
				continue
			}
			if !unexecuted[i] && !ruleDenied[i] {
				progressed--
			}
			if composition := compositions[i]; composition != nil {
				denied += composition.RuleDenials
				progressed += composition.Progressed
			}
		}
		if tripped, reason := tracker.denials.observeTurn(denied, progressed); tripped && !acceptsStructOutput(toolResults) {
			logging.Warn("Ending run: too many tool calls denied by permission rules",
				"session_id", sessionID,
				"reason", reason,
			)
			a.finishMessage(ctx, &assistantMsg, message.FinishReasonPermissionDenied)
		}
	}
out:
	if len(toolResults) == 0 {
		return assistantMsg, nil, nil
	}
	parts := make([]message.ContentPart, 0)
	for _, tr := range toolResults {
		parts = append(parts, tr)
	}
	msg, err := a.messages.Create(context.Background(), assistantMsg.SessionID, message.CreateMessageParams{
		Role:  message.Tool,
		Parts: parts,
	})
	if err != nil {
		return assistantMsg, nil, fmt.Errorf("failed to create cancelled tool message: %w", err)
	}

	for _, f := range followUps {
		if f == nil {
			continue
		}
		var parts []message.ContentPart
		if f.Text != "" {
			parts = append(parts, message.TextContent{Text: f.Text})
		}
		for _, a := range f.Attachments {
			parts = append(parts, message.AttachmentParts(message.Attachment{FileName: a.Name, MimeType: a.MIMEType, Content: a.Data})...)
		}
		follow, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{Role: message.User, Parts: parts})
		if err != nil {
			return assistantMsg, &msg, fmt.Errorf("store question file follow-up: %w", err)
		}
		storedFollowUps[f] = true
		msg.FollowUpMessages = append(msg.FollowUpMessages, follow)
		if f.Stored != nil {
			f.Stored()
		}
	}
	return assistantMsg, &msg, nil
}

func (a *agent) finishMessage(ctx context.Context, msg *message.Message, finishReson message.FinishReason) {
	msg.AddFinish(finishReson)
	// When the caller's ctx is already cancelled (graceful shutdown, step
	// timeout, ErrRequestCancelled cleanup), a.messages.Update would fail
	// the SQL call immediately and the assistant message would persist with
	// parts=[] / finished_at=null — indistinguishable from "stream still
	// in flight" on subsequent inspection or resume. Fall back to a fresh
	// background context with a short deadline so the finish marker lands
	// regardless of how the agent loop is unwinding.
	writeCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		writeCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	_ = a.messages.Update(writeCtx, *msg)
}

// streamResetResendDelay is the pause before processGeneration resends a
// turn whose model stream a peer reset.
var streamResetResendDelay = time.Second

// Independent of provider HTTP/transient retries and the flow step retry.
const maxStallResends = 2

// discardPartialMessage removes the assistant message a reset stream left
// half-written, before its turn is resent: no tool of it ran, and keeping it
// would put two assistant messages for one turn in the history. If the delete
// fails, the message is closed the way a failed turn's is.
func (a *agent) discardPartialMessage(ctx context.Context, msg *message.Message) {
	if err := a.messages.Delete(ctx, msg.ID); err != nil {
		logging.Warn("Failed to delete the partial assistant message; closing it as an error",
			"message_id", msg.ID,
			"error", err,
		)
		a.createErrorToolResults(*msg)
		a.finishMessage(ctx, msg, message.FinishReasonError)
	}
}

// createErrorToolResults creates a tool results message with error results for all tool calls
// in the given assistant message. This ensures that every tool_use block in the DB
// has a corresponding tool_result, preventing API errors when the session is resumed.
func (a *agent) createErrorToolResults(assistantMsg message.Message) *message.Message {
	toolCalls := assistantMsg.ToolCalls()
	if len(toolCalls) == 0 {
		return nil
	}
	parts := make([]message.ContentPart, len(toolCalls))
	for i, tc := range toolCalls {
		parts[i] = message.ToolResult{
			ToolCallID: tc.ID,
			Name:       tc.Name,
			Content:    "Tool execution was interrupted",
			IsError:    true,
		}
	}
	msg, err := a.messages.Create(context.Background(), assistantMsg.SessionID, message.CreateMessageParams{
		Role:  message.Tool,
		Parts: parts,
	})
	if err != nil {
		logging.Warn("Failed to create error tool results message", "error", err)
		return nil
	}
	return &msg
}

// mergeToolCalls updates tool call Input from the accumulated response without replacing IDs.
// During streaming, tool calls are registered with IDs from ContentBlockStartEvent.
// The accumulated SDK response may carry different IDs (e.g. through LiteLLM/Vertex proxies).
// Tool results already reference the streaming IDs, so we must preserve them.
func (a *agent) mergeToolCalls(assistantMsg *message.Message, accumulated []message.ToolCall) {
	existing := assistantMsg.ToolCalls()
	if len(existing) == 0 {
		assistantMsg.SetToolCalls(accumulated)
	} else {
		// Match by position and preserve the streaming correlation IDs.
		for i, tc := range existing {
			if i < len(accumulated) {
				tc.Input = accumulated[i].Input
				tc.Finished = true
				assistantMsg.UpdateToolCall(tc)
			}
		}
	}
	// Reserve the local session key before publishing the completed calls.
	// Provider IDs can restart at task_0 on every independent generation.
	for i, part := range assistantMsg.Parts {
		if tc, ok := part.(message.ToolCall); ok && tc.Name == TaskToolName {
			tc.TaskSessionID = uuid.NewString()
			assistantMsg.Parts[i] = tc
		}
	}
}

func (a *agent) processEvent(ctx context.Context, sessionID string, assistantMsg *message.Message, event provider.ProviderEvent) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		// Continue processing.
	}

	switch event.Type {
	case provider.EventThinkingDelta:
		// Thinking deltas ride the Thinking field (Content is empty on
		// these events) — this feeds the live preview part; the
		// authoritative signed blocks replace it at EventComplete.
		assistantMsg.AppendReasoningContent(event.Thinking)
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventContentDelta:
		assistantMsg.AppendContent(event.Content)
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventToolUseStart:
		assistantMsg.AddToolCall(*event.ToolCall)
		// Emit per-part event so SSE consumers see the tool transition to
		// "pending" mid-stream. Snapshot from the message (post-AddToolCall)
		// so we publish the same shape that lands in the message store.
		if tc, ok := assistantMsg.FindToolCall(event.ToolCall.ID); ok {
			a.messages.PublishPart(sessionID, assistantMsg.ID, tc)
		}
		return a.messages.Update(ctx, *assistantMsg)
	// TODO: see how to handle this
	// case provider.EventToolUseDelta:
	// 	tm := time.Unix(assistantMsg.UpdatedAt, 0)
	// 	assistantMsg.AppendToolCallInput(event.ToolCall.ID, event.ToolCall.Input)
	// 	if time.Since(tm) > 1000*time.Millisecond {
	// 		err := a.messages.Update(ctx, *assistantMsg)
	// 		assistantMsg.UpdatedAt = time.Now().Unix()
	// 		return err
	// 	}
	case provider.EventToolUseStop:
		assistantMsg.FinishToolCall(event.ToolCall.ID)
		// "running" — provider finished assembling the call, tool execution
		// is about to begin. Snapshot reflects Finished=true.
		if tc, ok := assistantMsg.FindToolCall(event.ToolCall.ID); ok {
			a.messages.PublishPart(sessionID, assistantMsg.ID, tc)
		}
		return a.messages.Update(ctx, *assistantMsg)
	case provider.EventError:
		if errors.Is(event.Error, context.Canceled) {
			logging.InfoPersist(fmt.Sprintf("Event processing canceled for session: %s", sessionID))
			return context.Canceled
		}
		logging.ErrorPersist(event.Error.Error())
		return event.Error
	case provider.EventComplete:
		// HACK: validate if we really need it
		// Merge tool call data from the accumulated response without replacing IDs.
		// During streaming, tool calls are added via EventToolUseStart with their IDs,
		// and tool results reference those IDs. The accumulated response may carry
		// different IDs (e.g. through proxies), so we must preserve the streaming IDs
		// and only update the Input field which is accumulated by the SDK.
		a.mergeToolCalls(assistantMsg, event.Response.ToolCalls)
		// Replace streamed reasoning preview parts with the finalized
		// per-block list (text + signature verbatim) so the blocks can be
		// replayed on subsequent requests. When the provider reports no
		// reasoning, any preview parts stay as display-only (unsigned)
		// parts — same as canceled turns.
		if len(event.Response.Reasoning) > 0 {
			assistantMsg.SetReasoningParts(event.Response.Reasoning)
		}
		// Server-side tool-search results (deferred-tools native path):
		// persist the invocation parts for replay AND activate the
		// discovered tools' wrappers for this session IMMEDIATELY — before
		// the next request is built — so a mid-session switch to a
		// fallback-path model still serializes the just-discovered tools.
		if len(event.Response.ToolSearches) > 0 {
			assistantMsg.SetToolSearchParts(event.Response.ToolSearches)
			a.activateDiscoveredTools(sessionID, event.Response.ToolSearches)
		}
		assistantMsg.AddFinish(event.Response.FinishReason)
		// Record this call's usage as the session's last report first, and
		// only then mark the message as the one the report covers (for
		// reportAnchor): a save that fails, or a cancel landing before it,
		// leaves the message unmarked, so it is counted as delta rather than
		// anchoring the older report. A response without usage reports none.
		if err := a.TrackUsage(ctx, sessionID, a.provider.Model(), event.Response.Usage); err != nil {
			return err
		}
		if event.Response.Usage != (provider.TokenUsage{}) {
			assistantMsg.MarkReported()
		}
		if err := a.messages.Update(ctx, *assistantMsg); err != nil {
			return fmt.Errorf("failed to update message: %w", err)
		}
		// Re-publish each ToolCall with its finalized Input. The
		// streaming path's EventToolUseStart / EventToolUseStop only
		// publishes the call shape (ID + Name), and non-streaming
		// providers (OpenAI / Gemini) never emit the per-call events
		// at all — they assemble everything in the EventComplete
		// payload. Without this republish, PartEvent subscribers
		// (chat bridge tool-update indicators, SSE consumers) see
		// the tool name without any context, and parallel calls
		// of the same tool can't be told apart from their results.
		// Publishing post-merge gives subscribers the canonical
		// shape that lands in the message store.
		for _, tc := range assistantMsg.ToolCalls() {
			a.messages.PublishPart(sessionID, assistantMsg.ID, tc)
		}
		return nil
	}

	return nil
}

// backfillDeferredActivations restores per-session activation state from
// persisted tool-search parts when a session resumes after a process
// restart (native path). In-memory wrapper state is authoritative while the
// process lives; this scan only fills the gap for reloaded histories.
func (a *agent) backfillDeferredActivations(sessionID string, history []message.Message) {
	var searches []message.ToolSearchContent
	for _, msg := range history {
		if msg.Role != message.Assistant {
			continue
		}
		searches = append(searches, msg.ToolSearchParts()...)
	}
	if len(searches) > 0 {
		a.activateDiscoveredTools(sessionID, searches)
	}
}

// injectDeferredDelta announces deferred EXTERNAL (MCP) tools the session
// has not been told about yet. Builtin deferred names live in the static
// system-prompt block; MCP tools resolve asynchronously and can't be known
// at prompt-build time, so they arrive as a persisted user-role delta
// message — injected only when this session's announced-set changes.
// History is scanned as a secondary source so resumed sessions don't
// receive duplicate deltas after a restart. Only the history from
// summaryMessageID on counts: a delta before the summary is out of the
// model's view, and a compaction clears the announced-set for the same
// reason (forgetDeferredAnnouncements).
func (a *agent) injectDeferredDelta(ctx context.Context, sessionID, summaryMessageID string, toolSet []tools.BaseTool) (message.Message, bool) {
	// The per-session announced-set is a plain map; guard every read/write
	// with the agent mutex. Two Run calls for one session can overlap (the
	// IsSessionBusy check and activeRequests.Store are not atomic), and
	// concurrent writes to a Go map are a fatal, unrecoverable process crash.
	a.deferredAnnouncedMu.Lock()
	defer a.deferredAnnouncedMu.Unlock()

	setAny, _ := a.deferredAnnounced.LoadOrStore(sessionID, map[string]bool{})
	announced := setAny.(map[string]bool)

	var pending []string
	for _, t := range toolSet {
		w, ok := t.(*tools.DeferredWrapper)
		if !ok {
			continue
		}
		name := w.Info().Name
		// Builtins are already listed in the static system-prompt block
		// (deferredToolsPrompt); the delta is only for dynamic tools (MCP)
		// that resolve after the prompt was built. Gating on the builtin
		// name set — not IsBaseline() — is required because monitor /
		// tasklist / taskstop are non-baseline builtins that the static
		// block already covers, so IsBaseline() would double-announce them.
		if prompt.IsBuiltinDeferralName(name) {
			continue
		}
		if !announced[name] {
			pending = append(pending, name)
		}
	}
	if len(pending) == 0 {
		return message.Message{}, false
	}

	// Secondary dedup against history: a restarted process has an empty
	// in-memory set, but the previous delta message is persisted. Parse the
	// EXACT names from prior delta messages (each on its own "- <name>"
	// line) — a substring test would wrongly treat `get_issue` as already
	// announced because it is contained in `get_issue_link`.
	alreadyAnnounced := map[string]bool{}
	if msgs, err := a.messages.List(ctx, sessionID); err == nil {
		for _, msg := range a.filterMessagesFromSummary(msgs, summaryMessageID) {
			if msg.Role != message.User {
				continue
			}
			text := msg.Content().String()
			if !strings.Contains(text, deferredDeltaMarker) {
				continue
			}
			for _, line := range strings.Split(text, "\n") {
				if name, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok {
					alreadyAnnounced[name] = true
				}
			}
		}
	}
	kept := pending[:0]
	for _, name := range pending {
		if alreadyAnnounced[name] {
			announced[name] = true
		} else {
			kept = append(kept, name)
		}
	}
	pending = kept
	if len(pending) == 0 {
		return message.Message{}, false
	}

	sort.Strings(pending)
	deltaMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:      message.User,
		Parts:     []message.ContentPart{message.TextContent{Text: buildDeferredDelta(pending)}},
		Synthetic: true,
	})
	if err != nil {
		logging.Warn("Failed to create deferred-tools delta message", "error", err)
		return message.Message{}, false
	}
	for _, name := range pending {
		announced[name] = true
	}
	return deltaMsg, true
}

// buildDeferredDelta renders the announcement for a sorted set of newly
// available deferred tool names. Split out from injectDeferredDelta so the
// wording — the part models actually act on — is testable without a message
// store: naming a concrete tool-search tool anywhere in here is the bug this
// message caused (see deferredDeltaMarker).
func buildDeferredDelta(pending []string) string {
	var sb strings.Builder
	sb.WriteString("<system-reminder>\n")
	sb.WriteString(deferredDeltaMarker)
	sb.WriteString(". Their schemas are NOT loaded — search for them with the available tool-search tool before calling them:\n")
	for _, name := range pending {
		sb.WriteString("- " + name + "\n")
	}
	sb.WriteString("</system-reminder>")
	return sb.String()
}

// deferredDeltaMarker opens every delta message and is the substring the
// history scan above dedups on. Deliberately name-agnostic about *which*
// tool-search tool to use: which one exists is per-request and per-model
// (native server-side `tool_search_tool_regex` on SupportsToolSearch models,
// the client-side `toolsearch` elsewhere), while this message is persisted
// once and survives mid-session model switches. Naming `toolsearch` here made
// native-path models emit `toolsearch` calls carrying the server tool's
// `pattern` argument — a wasted turn against a tool whose schema they never
// received. The trailing punctuation is intentionally left off so the string
// still matches deltas persisted by older builds ("... available via
// toolsearch.").
const deferredDeltaMarker = "The following deferred tools are now available"

// activateDiscoveredTools marks deferred wrappers activated for the session
// when server-side tool search references them (native path, discovery
// time). Also used to backfill activation from replayed parts when a
// session resumes after a process restart.
func (a *agent) activateDiscoveredTools(sessionID string, searches []message.ToolSearchContent) {
	referenced := map[string]bool{}
	for _, ts := range searches {
		for _, name := range ts.References {
			referenced[strings.ToLower(name)] = true
		}
	}
	if len(referenced) == 0 {
		return
	}
	for _, t := range a.resolveTools() {
		w, ok := t.(*tools.DeferredWrapper)
		if !ok {
			continue
		}
		if referenced[strings.ToLower(w.Info().Name)] {
			w.Activate(sessionID)
		}
	}
}

func (a *agent) TrackUsage(ctx context.Context, sessionID string, model models.Model, usage provider.TokenUsage) error {
	inputCost, outputCost := provider.CalculateCost(model, usage)
	cost := inputCost + outputCost

	last := lastCallUsage(sessionID, model, usage)
	sess, err := a.sessions.RecordUsage(ctx, sessionID, session.UsageUpdate{
		PromptTokens:        last.InputTokens + last.CacheCreationTokens + last.CacheReadTokens,
		CompletionTokens:    last.OutputTokens,
		AddPromptTokens:     usage.InputTokens + usage.CacheCreationTokens + usage.CacheReadTokens,
		AddCompletionTokens: usage.OutputTokens,
		AddCost:             cost,
	})
	if err != nil {
		return fmt.Errorf("failed to record session usage: %w", err)
	}

	logging.Info("Track usage",
		"session_id", sessionID,
		"token_out_total", sess.CompletionTokens,
		"token_in_total", sess.PromptTokens,
		"token_in", usage.InputTokens,
		"token_out", usage.OutputTokens,
		"cache_created", usage.CacheCreationTokens,
		"cache_read", usage.CacheReadTokens,
		"summed_passes", usage.LastPass != nil,
		"cost", cost,
		"session_cost", sess.Cost,
	)
	return nil
}

// lastCallUsage is the part of a call's usage that measures its context: the
// prompt the model last saw plus its output, which TrackUsage stores as the
// session's last-call usage and every compaction decision reads. A response
// that sampled more than once (a server-side tool search) reports the sum of
// its passes, about twice the prompt for one search; the provider names the
// last pass, and that is the context. A prompt above the context window cannot
// be one pass's, whatever summed it, so it is lowered to the window, cache read
// first, and logged: at the window it compacts, the safe reading of a size
// known to be wrong. The cost and the session totals keep the billed counts.
func lastCallUsage(sessionID string, model models.Model, usage provider.TokenUsage) provider.TokenUsage {
	last := usage
	if usage.LastPass != nil {
		last = *usage.LastPass
	}
	last.LastPass = nil
	window := model.ContextWindow
	over := last.InputTokens + last.CacheCreationTokens + last.CacheReadTokens - window
	if window <= 0 || over <= 0 {
		return last
	}
	logging.Warn("reported prompt exceeds the context window; recorded at the window",
		"session_id", sessionID,
		"model", model.ID,
		"input", last.InputTokens,
		"cache_created", last.CacheCreationTokens,
		"cache_read", last.CacheReadTokens,
		"context_window", window,
	)
	for _, n := range []*int64{&last.CacheReadTokens, &last.CacheCreationTokens, &last.InputTokens} {
		cut := min(over, *n)
		*n -= cut
		over -= cut
	}
	return last
}

func (a *agent) Update(agentName config.AgentName, modelID models.ModelID) (models.Model, error) {
	if a.IsBusy() {
		return models.Model{}, ErrAgentBusy
	}

	if err := config.UpdateAgentModel(agentName, modelID); err != nil {
		return models.Model{}, fmt.Errorf("failed to update config: %w", err)
	}

	// withBasePrompt is required, not optional: see agent.basePrompt.
	provider, err := createAgentProvider(agentName, withBasePrompt(a.basePrompt))
	if err != nil {
		return models.Model{}, fmt.Errorf("failed to create provider for model %s: %w", modelID, err)
	}

	a.provider = provider

	return a.provider.Model(), nil
}

// shouldTriggerAutoCompaction checks if the session should trigger auto-compaction
// based on token usage approaching the context window limit
// filterMessagesFromSummary filters messages to start from the summary message if one exists.
// filterEmptyUserMessages drops User messages that carry only empty
// TextContent and no other parts (no attachments, no tool results). Those
// are the corruption pattern left behind by older builds where
// `createUserMessage(ctx, sid, "", nil)` ran on auto-resume — the persisted
// `user(text="")` makes the Anthropic/Vertex/Bedrock API reject every
// subsequent agent.Run on the session with `messages: text content blocks
// must be non-empty` (HTTP 400). Filtering at read time auto-recovers
// these sessions without needing a DB migration or manual cleanup.
// captureStructOutput merges the struct_output tool result (if any) from a
// tool-results message into the running (structOutput, isErr) pair. A
// non-error result always wins — including over an earlier success, so a
// model that re-emits struct_output after reacting to background-task
// completions (the deferred-finish path) gets its update through. An error
// (schema-rejected) result is kept only as a fallback while no result
// exists at all, so the final AgentEvent can still surface it; it never
// downgrades a captured success.
func captureStructOutput(toolResults *message.Message, structOutput *message.ToolResult, isErr bool) (*message.ToolResult, bool) {
	if s, ok := toolResults.StructOutput(); ok || structOutput == nil {
		return s, !ok
	}
	return structOutput, isErr
}

// hasStructOutputTool reports whether the resolved tool set includes the
// injected struct_output tool — i.e. the run is a schema-bearing step (see
// internal/llm/agent/tools.go, which injects struct_output only when
// Output.Schema != nil). The max-turns wrap-up uses this to decide whether to
// force struct_output (schema-bearing) or ask for a free-text summary (plain).
func hasStructOutputTool(toolSet []tools.BaseTool) bool {
	for _, t := range toolSet {
		if t.Info().Name == tools.StructOutputToolName {
			if state, ok := t.(interface{ ActiveOutputSchema() bool }); ok {
				return state.ActiveOutputSchema()
			}
			return true
		}
	}
	return false
}

func filterEmptyUserMessages(msgs []message.Message) []message.Message {
	out := msgs[:0]
	for _, m := range msgs {
		if isEmptyUserTextMessage(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func isEmptyUserTextMessage(m message.Message) bool {
	if m.Role != message.User || len(m.Parts) == 0 {
		return false
	}
	sawEmptyText := false
	for _, p := range m.Parts {
		switch part := p.(type) {
		case message.TextContent:
			// Whitespace-only counts as empty; any real text makes the
			// message legitimate.
			if strings.TrimSpace(part.Text) != "" {
				return false
			}
			sawEmptyText = true
		case message.Finish:
			// message.Service.Create unconditionally appends a Finish
			// marker to every non-assistant message. It's metadata, not
			// content — ignore when assessing emptiness.
			continue
		default:
			// Any other content type (BinaryContent attachment,
			// ImageURLContent, ToolResult, etc.) carries real payload —
			// the message is not "empty" for filter purposes.
			return false
		}
	}
	return sawEmptyText
}

// This reduces context size by excluding messages before the summary.
// It ensures that tool_use/tool_result pairs are not split by the filter boundary.
func (a *agent) filterMessagesFromSummary(msgs []message.Message, summaryMessageID string) []message.Message {
	if summaryMessageID == "" {
		return msgs
	}

	summaryMsgIndex := -1
	for i, msg := range msgs {
		if msg.ID == summaryMessageID {
			summaryMsgIndex = i
			break
		}
	}

	if summaryMsgIndex == -1 {
		return msgs
	}

	filteredMsgs := msgs[summaryMsgIndex:]
	// Convert the summary message role to User so it can be used in conversation
	filteredMsgs[0].Role = message.User

	// Ensure the filtered messages don't start with orphaned tool results
	// (Tool messages whose corresponding Assistant message was before the summary).
	// Skip any Tool messages that immediately follow the summary message.
	result := filteredMsgs[:1] // Always keep the summary message
	skippingOrphanedTools := true
	for _, msg := range filteredMsgs[1:] {
		if skippingOrphanedTools {
			if msg.Role == message.Tool {
				logging.Warn("Skipping orphaned tool result message after summary filter", "message_id", msg.ID)
				continue
			}
			skippingOrphanedTools = false
		}
		result = append(result, msg)
	}
	return result
}

// performSynchronousCompaction performs summarization synchronously and waits for completion
// This is used for auto-compaction in non-interactive mode to shrink context before continuing.
// trigger (compactionTrigger*) is recorded on the summarizer generation. The
// returned stats describe the input that was (or would have been) sent, so a
// failure can be logged with its size.
func (a *agent) performSynchronousCompaction(ctx context.Context, sessionID, trigger string) (compactionInputStats, error) {
	var stats compactionInputStats
	if a.summarizeProvider == nil {
		return stats, fmt.Errorf("summarize provider not available")
	}

	summarizePrompt, err := AgentPrompts.ReadFile("prompts/compaction.md")
	if err != nil {
		return stats, fmt.Errorf("failed to load summary prompt: %w", err)
	}
	promptMsg := message.Message{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: string(summarizePrompt)}},
	}

	// NOTE: We don't check IsSessionBusy here because this is called from within
	msgsWithPrompt, stats, err := a.summarizerInputWithStats(ctx, sessionID, promptMsg)
	if err != nil {
		return stats, err
	}
	messageCount := len(msgsWithPrompt) - 1
	// The prompt as summarizerInputWithStats completed it (keep notes).
	promptMsg = msgsWithPrompt[messageCount]
	logging.Info("Starting synchronous compaction",
		"session_id", sessionID,
		"trigger", trigger,
		"message_count", messageCount,
		"trimmed_messages", stats.trimmedMessages,
		"truncated_tool_payloads", stats.truncatedToolPayloads,
		"estimated_input_tokens", stats.estimatedTokens,
	)

	summarizeCtx := context.WithValue(ctx, tools.SessionIDContextKey, sessionID)
	summarizeCtx = context.WithValue(summarizeCtx, tools.AgentIDContextKey, config.AgentName("summarizer"))
	// The turn's ctx may force struct_output (the flow runner's rescue run).
	// The summarizer is sent no tools, so a forced tool_choice would make
	// its request invalid; an empty name reads as unset.
	summarizeCtx = context.WithValue(summarizeCtx, provider.ForceStructOutputToolKey, "")
	if lf := langfuse.Get(); lf != nil && lf.Enabled() {
		sess, sessErr := a.sessions.Get(ctx, sessionID)
		if sessErr == nil {
			summarizeCtx = a.createLangfuseTraceNamed(summarizeCtx, sess, compactionTraceNameSuffix(trigger), compactionTraceInput(trigger, messageCount))
		}
	}
	defer langfuse.EndTrace(summarizeCtx)
	summarizeCtx = provider.WithGenerationMetadata(summarizeCtx, a.compactionMetadata(sessionID, trigger, stats))

	response, err := a.streamSummary(
		summarizeCtx,
		summarizerRequest(msgsWithPrompt[:messageCount], promptMsg),
	)
	if err != nil {
		a.warnIfSummarizerOverflow(sessionID, stats, err)
		return stats, fmt.Errorf("failed to summarize: %w", err)
	}

	summary := strings.TrimSpace(response.Content)
	a.setTraceOutput(summarizeCtx, func() any { return summary })
	if summary == "" {
		return stats, fmt.Errorf("empty summary returned")
	}

	// Get the session to update
	oldSession, err := a.sessions.Get(summarizeCtx, sessionID)
	if err != nil {
		return stats, fmt.Errorf("failed to get session: %w", err)
	}

	// Create a new message with the summary
	msg, err := a.messages.Create(summarizeCtx, oldSession.ID, message.CreateMessageParams{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: summary}},
		Model: a.summarizeProvider.Model().ID,
	})
	if err != nil {
		return stats, fmt.Errorf("failed to create summary message: %w", err)
	}

	inCost, outCost := provider.CalculateCost(a.summarizeProvider.Model(), response.Usage)
	_, err = a.sessions.RecordCompaction(summarizeCtx, sessionID, compactionUpdate(msg.ID, response.Usage, inCost+outCost))
	if err != nil {
		return stats, fmt.Errorf("failed to save session: %w", err)
	}
	a.forgetDeferredAnnouncements(sessionID)

	logging.Info("Synchronous compaction completed successfully", "session_id", sessionID, "trigger", trigger)
	return stats, nil
}

// compactionUpdate is what a finished compaction stores, in one statement:
// the summary message, the summarizer's output as the last-call completion
// (the prompt restarts at 0 from the summary), its tokens added to the totals
// and its cost added to the session cost.
func compactionUpdate(summaryMessageID string, usage provider.TokenUsage, cost float64) session.CompactionUpdate {
	return session.CompactionUpdate{
		SummaryMessageID: summaryMessageID,
		UsageUpdate: session.UsageUpdate{
			PromptTokens:        0,
			CompletionTokens:    usage.OutputTokens,
			AddPromptTokens:     usage.InputTokens + usage.CacheCreationTokens + usage.CacheReadTokens,
			AddCompletionTokens: usage.OutputTokens,
			AddCost:             cost,
		},
	}
}

func (a *agent) Summarize(ctx context.Context, sessionID string) error {
	if a.summarizeProvider == nil {
		return fmt.Errorf("summarize provider not available")
	}

	// Check if session is busy
	if a.IsSessionBusy(sessionID) || !daemonmode.Process.Start() {
		return ErrSessionBusy
	}

	// Create a new context with cancellation
	summarizeCtx, cancel := context.WithCancel(ctx)

	// Store the cancel function in activeRequests to allow cancellation
	a.activeRequests.Store(sessionID+"-summarize", cancel)

	go func() {
		defer daemonmode.Process.Done()
		defer a.activeRequests.Delete(sessionID + "-summarize")
		defer cancel()
		event := AgentEvent{
			Type:     AgentEventTypeSummarize,
			Progress: "Starting summarization...",
		}

		a.Publish(pubsub.CreatedEvent, event)

		summarizePrompt, err := AgentPrompts.ReadFile("prompts/compaction.md")
		if err != nil {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("failed to load summary prompt: %w", err),
				Done:  true,
			}
			a.Publish(pubsub.CreatedEvent, event)
			return
		}
		promptMsg := message.Message{
			Role:  message.User,
			Parts: []message.ContentPart{message.TextContent{Text: string(summarizePrompt)}},
		}

		// Guard before the trace starts: an empty session would otherwise emit
		// a trace with no generation and no output, indistinguishable from a
		// summarizer that hung.
		msgsWithPrompt, stats, err := a.summarizerInputWithStats(summarizeCtx, sessionID, promptMsg)
		if err != nil {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: err,
				Done:  true,
			}
			a.Publish(pubsub.CreatedEvent, event)
			return
		}
		summarizeCtx = context.WithValue(summarizeCtx, tools.SessionIDContextKey, sessionID)
		summarizeCtx = context.WithValue(summarizeCtx, tools.AgentIDContextKey, config.AgentName("summarizer"))

		if lf := langfuse.Get(); lf != nil && lf.Enabled() {
			sess, sessErr := a.sessions.Get(summarizeCtx, sessionID)
			if sessErr == nil {
				summarizeCtx = a.createLangfuseTrace(summarizeCtx, sess,
					fmt.Sprintf("summarize session over %d messages", len(msgsWithPrompt)-1))
			}
		}
		defer langfuse.EndTrace(summarizeCtx)

		event = AgentEvent{
			Type:     AgentEventTypeSummarize,
			Progress: "Analyzing conversation...",
		}
		a.Publish(pubsub.CreatedEvent, event)

		event = AgentEvent{
			Type:     AgentEventTypeSummarize,
			Progress: "Generating summary...",
		}

		a.Publish(pubsub.CreatedEvent, event)

		// Send the messages to the summarize provider via streaming
		// to avoid Anthropic's non-streaming timeout restriction
		summarizeCtx = provider.WithGenerationMetadata(summarizeCtx, a.compactionMetadata(sessionID, compactionTriggerManual, stats))
		response, err := a.streamSummary(
			summarizeCtx,
			summarizerRequest(msgsWithPrompt[:len(msgsWithPrompt)-1], msgsWithPrompt[len(msgsWithPrompt)-1]),
		)
		if err != nil {
			a.warnIfSummarizerOverflow(sessionID, stats, err)
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("failed to summarize: %w", err),
				Done:  true,
			}
			a.Publish(pubsub.CreatedEvent, event)
			return
		}

		summary := strings.TrimSpace(response.Content)
		a.setTraceOutput(summarizeCtx, func() any { return summary })
		if summary == "" {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("empty summary returned"),
				Done:  true,
			}
			a.Publish(pubsub.CreatedEvent, event)
			return
		}
		event = AgentEvent{
			Type:     AgentEventTypeSummarize,
			Progress: "Creating new session...",
		}

		a.Publish(pubsub.CreatedEvent, event)
		oldSession, err := a.sessions.Get(summarizeCtx, sessionID)
		if err != nil {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("failed to get session: %w", err),
				Done:  true,
			}

			a.Publish(pubsub.CreatedEvent, event)
			return
		}
		// Create a message in the new session with the summary
		msg, err := a.messages.Create(summarizeCtx, oldSession.ID, message.CreateMessageParams{
			Role: message.Assistant,
			Parts: []message.ContentPart{
				message.TextContent{Text: summary},
				message.Finish{
					Reason: message.FinishReasonEndTurn,
					Time:   time.Now().Unix(),
				},
			},
			Model: a.summarizeProvider.Model().ID,
		})
		if err != nil {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("failed to create summary message: %w", err),
				Done:  true,
			}

			a.Publish(pubsub.CreatedEvent, event)
			return
		}
		inCost, outCost := provider.CalculateCost(a.summarizeProvider.Model(), response.Usage)
		_, err = a.sessions.RecordCompaction(summarizeCtx, oldSession.ID, compactionUpdate(msg.ID, response.Usage, inCost+outCost))
		if err != nil {
			event = AgentEvent{
				Type:  AgentEventTypeError,
				Error: fmt.Errorf("failed to save session: %w", err),
				Done:  true,
			}
			a.Publish(pubsub.CreatedEvent, event)
		}
		a.forgetDeferredAnnouncements(sessionID)
		a.compactionBackoff.succeeded(sessionID)

		event = AgentEvent{
			Type:      AgentEventTypeSummarize,
			SessionID: oldSession.ID,
			Progress:  "Summary complete",
			Done:      true,
		}
		a.Publish(pubsub.CreatedEvent, event)
		// Send final success event with the new session ID
	}()

	return nil
}

// SummarizeSync compacts the session synchronously, returning only once the
// summary message has been written and the session's token counts updated.
// Callers that need a deterministic completion signal (e.g. the chat bridge's
// /compact command, which posts a "done" reply with the new context size) use
// this instead of the async, event-driven Summarize. It takes the same
// session-busy lock a Run/cron uses, so it will not interleave with an
// in-flight turn and returns ErrSessionBusy when the session is occupied.
func (a *agent) SummarizeSync(ctx context.Context, sessionID string) error {
	if a.summarizeProvider == nil {
		return fmt.Errorf("summarize provider not available")
	}
	if !a.TryLockSession(sessionID) {
		return ErrSessionBusy
	}
	defer a.UnlockSession(sessionID)
	if _, err := a.performSynchronousCompaction(ctx, sessionID, compactionTriggerManual); err != nil {
		return err
	}
	a.compactionBackoff.succeeded(sessionID)
	return nil
}

type providerOptions struct {
	primaryFlowPrefix *primaryFlowPrefix
	disableCache      bool
	// interactive is propagated to prompt.GetAgentPromptWithOptions
	// so the interactive-step variant of the structured-output prompt
	// is selected when this agent is running an `interactive: true`
	// flow step.
	interactive bool
	// boundPeers is the resolved chat-bridge peer list (from
	// resolveInteractionTarget) for this interactive step. Passed
	// through to prompt.AgentPromptOptions so the "## Reviewer
	// details" section knows the mention handle + channel + peerId.
	boundPeers []bridge.PeerRef
	// hasOutputSchema is propagated to prompt.GetAgentPromptWithOptions so
	// the terse structured-output instruction is appended when this agent
	// runs a flow step that declares an output schema. The schema itself is
	// injected onto the per-call AgentInfo by AgentFactory.NewAgent; the
	// prompt builder re-fetches the ORIGINAL registry entry (which lacks
	// it), so — exactly like `interactive` — this presence bit must be
	// threaded through explicitly.
	hasOutputSchema bool
	// basePrompt carries the agent's resolved system prompt when it was
	// fetched from Langfuse Prompt Management. The registry entry for such
	// an agent holds only the reference, so — exactly like
	// `hasOutputSchema` — the resolved text must be threaded through
	// explicitly or the prompt builder falls back to a built-in default.
	// Empty for every agent whose prompt is inline or built in.
	basePrompt string
	// stepContext is the flow step's `context` override for scoped
	// context resolution. Per-call state, exactly like `interactive` —
	// the prompt builder re-fetches the registry entry, which cannot
	// carry it. Nil outside flows and for steps without an override.
	stepContext *contextfile.StepContext
	// contextVars carries the ${agent} / ${flow.id} / ${flow.step}
	// template token values for context path expansion.
	contextVars contextfile.TemplateVars
	// modelOverride replaces the model / reasoning effort resolved from
	// config or the registry for THIS provider instance only. See
	// ModelOverride; applied in createAgentProvider to the local copy of
	// the agent config, never to config.Get().
	modelOverride ModelOverride
}

type providerOption func(*providerOptions)

func withDisableCache() providerOption {
	return func(o *providerOptions) {
		o.disableCache = true
	}
}

func withInteractive(b bool) providerOption {
	return func(o *providerOptions) {
		o.interactive = b
	}
}

// withBoundPeers carries the resolved chat-bridge peers through to
// prompt.AgentPromptOptions. Empty / nil for non-interactive callers
// — the prompt builder gates the reviewer-details section on the
// interactive branch anyway, so a nil here is a no-op.
func withBoundPeers(peers []bridge.PeerRef) providerOption {
	return func(o *providerOptions) {
		o.boundPeers = peers
	}
}

// withHasOutputSchema carries whether the agent's (per-call) AgentInfo has
// an output schema through to prompt.AgentPromptOptions.HasOutputSchema, so
// a flow step declaring `output.schema` gets the struct_output instruction
// even when the agent TYPE declares no static schema. See the field comment
// on providerOptions.hasOutputSchema.
func withHasOutputSchema(b bool) providerOption {
	return func(o *providerOptions) {
		o.hasOutputSchema = b
	}
}

// withBasePrompt carries a system prompt resolved outside the registry —
// today, one fetched from Langfuse Prompt Management by
// AgentFactory.NewAgent — through to prompt.AgentPromptOptions.BasePrompt.
// Empty is the normal case and changes nothing.
func withBasePrompt(s string) providerOption {
	return func(o *providerOptions) {
		o.basePrompt = s
	}
}

// withStepContext carries the flow step's `context` override through to
// prompt.AgentPromptOptions.StepContext for scoped context resolution.
// Nil is the normal case and changes nothing.
func withStepContext(sc *contextfile.StepContext) providerOption {
	return func(o *providerOptions) {
		o.stepContext = sc
	}
}

// withContextVars carries the context-path template token values through
// to prompt.AgentPromptOptions.ContextVars.
func withContextVars(vars contextfile.TemplateVars) providerOption {
	return func(o *providerOptions) {
		o.contextVars = vars
	}
}

// withModelOverride carries a flow step's per-instance model / reasoning
// effort override through to createAgentProvider. The zero value is the
// normal case and changes nothing.
func withModelOverride(o ModelOverride) providerOption {
	return func(po *providerOptions) {
		po.modelOverride = o
	}
}

// sharedEndpointKeyEnv names the environment variable a self-hosted
// (LiteLLM-style) deployment uses for the API key shared by every
// provider that routes through the local endpoint.
const sharedEndpointKeyEnv = "LOCAL_ENDPOINT_API_KEY"

// resolveProviderAPIKey returns the key this provider client should be
// built with: the current run's override when one is published AND this
// provider is one the override is meant to replace, else the configured
// key unchanged.
//
// The override is NOT applied blindly to every provider. A run carries
// one key, but a config may hold several unrelated ones — a real
// Anthropic key alongside a LiteLLM key, say — and re-keying the wrong
// provider would send a caller's per-team LiteLLM token to a vendor API
// that has never heard of it.
//
// The set the override replaces is defined the same way the per-Job pod
// defines it. There, the entrypoint substitutes $LOCAL_ENDPOINT_API_KEY
// into the config, so exactly the providers routed through the local
// endpoint end up holding that value. Matching on it here therefore
// re-keys precisely the providers a per-Job pod would have re-keyed, and
// nothing else — which is the functional-parity property the pool path
// has to preserve.
//
// Config is never mutated, so configured is always the boot-time value
// and this comparison is stable for the life of the process. With the
// env var unset (any deployment that is not endpoint-shared) the set is
// empty and the override is inert.
func resolveProviderAPIKey(configured string) string {
	override := runidentity.APIKey()
	if override == "" || configured == "" {
		return configured
	}
	shared := os.Getenv(sharedEndpointKeyEnv)
	if shared == "" || configured != shared {
		return configured
	}
	return override
}

func createAgentProvider(agentName config.AgentName, providerOpts ...providerOption) (agentProvider provider.Provider, err error) {
	var popts providerOptions
	for _, o := range providerOpts {
		o(&popts)
	}
	defer func() {
		if err == nil {
			logging.Info("Agent provider created", "agent", agentName, "model", agentProvider.Model())
		}
	}()
	cfg := config.Get()
	agentConfig, ok := cfg.Agents[agentName]
	if !ok {
		// Try registry for custom (markdown-defined) agents
		reg := agentregistry.GetRegistry()
		if info, found := reg.Get(agentName); found && info.Model != "" {
			agentConfig = config.Agent{
				Model:           models.ModelID(info.Model),
				MaxTokens:       info.MaxTokens,
				ReasoningEffort: info.ReasoningEffort,
			}
		} else if found {
			// Inherit coder's model if no model specified
			coderCfg, coderOk := cfg.Agents[config.AgentCoder]
			if !coderOk {
				return nil, fmt.Errorf("agent %s has no model and coder agent not configured", agentName)
			}
			agentConfig = config.Agent{
				Model:           coderCfg.Model,
				MaxTokens:       coderCfg.MaxTokens,
				ReasoningEffort: coderCfg.ReasoningEffort,
			}
		} else {
			return nil, fmt.Errorf("agent %s not found", agentName)
		}
	}
	// Per-instance override (a flow step's `model` / `reasoningEffort`).
	// Applied to the LOCAL agentConfig copy only: config.Get().Agents is
	// shared process state and other steps — or the same step, on another
	// concurrent run — may be building the same agent id with a different
	// or no override. Never config.UpdateAgentModel here.
	//
	// The override arrives already catalog-checked by the flow runner, but
	// the effort has to be re-validated against the model the agent
	// actually ends up on: with a model-only override the INHERITED effort
	// may be illegal for the new model (e.g. an agent pinned to `xhigh`
	// moved onto a sonnet that lacks it). That case is not the author's
	// mistake, so it resets to "" (provider default) with a warning; an
	// EXPLICIT effort that the model rejects is the author's mistake and
	// fails construction.
	modelOverride := popts.modelOverride
	if modelOverride.Model != "" {
		agentConfig.Model = modelOverride.Model
	}
	if modelOverride.ReasoningEffort != "" {
		agentConfig.ReasoningEffort = modelOverride.ReasoningEffort
	}
	model, ok := models.SupportedModels[agentConfig.Model]
	if !ok {
		return nil, fmt.Errorf("model %s not supported", agentConfig.Model)
	}
	if err := models.ValidateReasoningEffort(model, agentConfig.ReasoningEffort); err != nil {
		if modelOverride.ReasoningEffort != "" {
			return nil, fmt.Errorf("agent %s: reasoning effort override: %w", agentName, err)
		}
		if modelOverride.Model != "" {
			logging.Warn("Inherited reasoning effort is not valid for the overriding model, using the provider default",
				"agent", agentName, "model", model.ID, "reasoning_effort", agentConfig.ReasoningEffort, "error", err)
			agentConfig.ReasoningEffort = ""
		}
		// No override at all: config.validateAgent already coerced the
		// configured value at load time; leave the historical behaviour
		// (whatever the provider does with it) untouched.
	}
	if !modelOverride.IsZero() {
		logging.Info("Applying per-step model override", "agent", agentName,
			"model", agentConfig.Model, "reasoning_effort", agentConfig.ReasoningEffort)
	}

	providerCfg, ok := cfg.Providers[model.Provider]
	if !ok {
		return nil, fmt.Errorf("provider %s not supported", model.Provider)
	}
	if providerCfg.Disabled {
		return nil, fmt.Errorf("provider %s is not enabled", model.Provider)
	}
	maxTokens := model.DefaultMaxTokens
	if agentConfig.MaxTokens > 0 {
		maxTokens = agentConfig.MaxTokens
	}

	var systemMessage string
	if popts.primaryFlowPrefix != nil {
		systemMessage = popts.primaryFlowPrefix.system
	} else {
		systemMessage = prompt.GetAgentPromptWithOptions(agentName, model.Provider, prompt.AgentPromptOptions{
			Interactive: popts.interactive, BoundPeers: popts.boundPeers, HasOutputSchema: popts.hasOutputSchema,
			BasePrompt: popts.basePrompt, StepContext: popts.stepContext, ContextVars: popts.contextVars,
		})
	}
	opts := []provider.ProviderClientOption{
		provider.WithAPIKey(resolveProviderAPIKey(providerCfg.APIKey)),
		provider.WithModel(model),
		provider.WithSystemMessage(systemMessage),
		provider.WithMaxTokens(maxTokens),
	}
	if providerCfg.BaseURL != "" {
		opts = append(opts, provider.WithBaseURL(providerCfg.BaseURL))
	}
	if len(providerCfg.Headers) != 0 {
		opts = append(opts, provider.WithHeaders(providerCfg.Headers))
	}
	if providerCfg.Metadata != nil {
		opts = append(opts, provider.WithMetadata(providerCfg.Metadata))
	}
	if lf := langfuse.Get(); lf != nil && lf.Enabled() {
		opts = append(opts, provider.WithLangfuse(lf))
	}

	// OpenAI-wire Bedrock models ride the OpenAI client (see
	// provider/bedrock.go), so they take OpenAI options even though their
	// provider is bedrock.
	if model.Provider == models.ProviderOpenAI || model.Provider == models.ProviderYandexCloud || model.BedrockOpenAIChat() || model.Provider == models.ProviderLocal && model.CanReason {
		openaiOpts := []provider.OpenAIOption{
			provider.WithReasoningEffort(agentConfig.ReasoningEffort),
		}
		if model.UseLegacyMaxTokens {
			openaiOpts = append(openaiOpts, provider.WithLegacyMaxTokens())
		}
		if popts.disableCache {
			openaiOpts = append(openaiOpts, provider.WithOpenAIDisableCache())
		}
		opts = append(
			opts,
			provider.WithOpenAIOptions(openaiOpts...),
		)
	} else if model.Provider == models.ProviderAnthropic || model.Provider == models.ProviderVertexAI || model.Provider == models.ProviderBedrock || model.Provider == models.ProviderKimi {
		var anthropicOpts []provider.AnthropicOption
		if model.CanReason {
			anthropicOpts = append(anthropicOpts, provider.WithAnthropicShouldThinkFn(provider.DefaultShouldThinkFn))
			if model.SupportsAdaptiveThinking {
				anthropicOpts = append(anthropicOpts, provider.WithAnthropicReasoningEffort(agentConfig.ReasoningEffort))
			}
			if agentConfig.TaskBudget > 0 && model.SupportsTaskBudget {
				anthropicOpts = append(anthropicOpts, provider.WithAnthropicTaskBudget(agentConfig.TaskBudget))
			}
		}
		if popts.disableCache {
			anthropicOpts = append(anthropicOpts, provider.WithAnthropicDisableCache())
		}
		if len(anthropicOpts) > 0 {
			opts = append(opts, provider.WithAnthropicOptions(anthropicOpts...))
		}
	} else if model.Provider == models.ProviderGemini && popts.disableCache {
		opts = append(opts, provider.WithGeminiOptions(provider.WithGeminiDisableCache()))
	}

	agentProvider, err = provider.NewProvider(
		model.Provider,
		opts...,
	)
	if err != nil {
		return nil, fmt.Errorf("could not create provider: %v", err)
	}

	return agentProvider, nil
}

// createLangfuseTrace creates a Langfuse trace for the current agent generation
// and returns a context enriched with the root trace span.
// If Langfuse is not initialized, the context is returned unchanged.
// When running inside a flow, the trace name uses the format "agentID/flowID/stepID"
// and flow-specific metadata (flowID, stepID, extracted flow args) is included.
// input is the trace-level input (the message that started this turn); pair it
// with (*agent).setTraceOutput before the trace ends. Both are dropped unless
// the agent is opted in via telemetry.generations.
func (a *agent) createLangfuseTrace(ctx context.Context, sess session.Session, input any) context.Context {
	return a.createLangfuseTraceNamed(ctx, sess, "", input)
}

// createLangfuseTraceNamed is createLangfuseTrace with nameSuffix appended to
// the trace name (agent, or agent/flow/step), kept whole when the name is
// truncated. A nested session inherits its caller's trace name.
// Its own name and suffix identify the observation.
func (a *agent) createLangfuseTraceNamed(ctx context.Context, sess session.Session, nameSuffix string, input any) context.Context {
	lf := langfuse.Get()
	if lf == nil || !lf.Enabled() {
		return ctx
	}

	rootSessionID := sess.RootSessionID
	if rootSessionID == "" {
		rootSessionID = sess.ID
	}

	tags := provider.ResolveTags(ctx)

	metadata := map[string]any{
		"agent_id":   string(a.AgentID()),
		"session_id": sess.ID,
		// The model this agent instance actually runs on — with a flow
		// step's model override applied — so traces can be sliced by
		// model without reading the agent's static config.
		"model_id": string(a.provider.Model().ID),
	}
	if sess.ParentSessionID != "" {
		metadata["parent_session_id"] = sess.ParentSessionID
	}

	// Build trace name — enrich with flow context when available
	traceName := string(a.AgentID())
	flowID, _ := ctx.Value(tools.FlowIDContextKey).(string)
	flowStepID, _ := ctx.Value(tools.FlowStepIDContextKey).(string)
	flowStepIteration, _ := ctx.Value(tools.FlowStepIterationContextKey).(int)

	if flowID != "" {
		metadata["flow_id"] = flowID
		if flowStepID != "" {
			metadata["flow_step_id"] = flowStepID
			// Compose the full name including the optional `#N` iteration
			// suffix in one go, then truncate once. Truncating in two passes
			// can strip the suffix when the agent/flow/step concatenation
			// already hits maxTraceNameLen.
			fullName := fmt.Sprintf("%s/%s/%s", a.AgentID(), flowID, flowStepID)
			if flowStepIteration > 1 {
				metadata["flow_step_iteration"] = fmt.Sprintf("%d", flowStepIteration)
				fullName = fmt.Sprintf("%s#%d", fullName, flowStepIteration)
			}
			traceName = truncateStr(fullName, maxTraceNameLen)
		} else {
			traceName = truncateStr(fmt.Sprintf("%s/%s", a.AgentID(), flowID), maxTraceNameLen)
		}

		// Include extracted flow args as dedicated metadata fields.
		// No prefix — the metadata namespace already ensures uniqueness.
		if flowArgs, ok := ctx.Value(tools.FlowArgsContextKey).(map[string]string); ok {
			redacted := config.RedactedFlowArgs()
			for k, v := range flowArgs {
				if _, secret := redacted[k]; secret {
					continue
				}
				metadata[k] = truncateStr(v, maxMetadataValueLen)
			}
		}
	}

	if nameSuffix != "" {
		traceName = truncateStr(traceName, max(maxTraceNameLen-len(nameSuffix), 0)) + nameSuffix
	}

	stampRequester(ctx, metadata)

	var namespace string
	if cfg := config.Get(); cfg.Telemetry != nil {
		namespace = cfg.Telemetry.MetadataNamespace
	}

	if !langfuse.ShouldLogGenerationInput(telemetryAgentID(ctx, string(a.AgentID()))) {
		input = nil
	}

	return lf.TraceStart(ctx, langfuse.TraceParams{
		Name:              traceName,
		SessionID:         rootSessionID,
		UserID:            provider.GetUserID(),
		Tags:              tags,
		Release:           version.Version,
		Metadata:          metadata,
		MetadataNamespace: namespace,
		Input:             input,
		IsChild:           sess.ParentSessionID != "",
	})
}

// stampRequester sets the trace's `requester` metadata, first match wins:
// a `requester` flow arg already in metadata, the per-turn requester on ctx
// (the chat message's author, or a cron job's stored requester), then the
// configured telemetry.requester. An empty or whitespace-only flow arg
// counts as absent, so it neither masks the fallbacks nor emits a blank
// field; with nothing known the key is left unset.
func stampRequester(ctx context.Context, metadata map[string]any) {
	if v, _ := metadata["requester"].(string); strings.TrimSpace(v) != "" {
		return
	}
	r := tools.RequesterFromContext(ctx)
	if r == "" {
		if cfg := config.Get(); cfg != nil && cfg.Telemetry != nil {
			r = cfg.Telemetry.Requester
		}
	}
	if r == "" {
		delete(metadata, "requester")
		return
	}
	metadata["requester"] = truncateStr(r, maxMetadataValueLen)
}

// telemetryAgentID resolves the agent ID that telemetry policy is keyed on:
// the per-call agent from context (e.g. "descriptor" for title generation,
// "summarizer" for compaction), falling back to the owning agent.
func telemetryAgentID(ctx context.Context, fallback string) string {
	if id := tools.GetAgentID(ctx); id != "" {
		return id
	}
	return fallback
}

// setTraceOutput records the trace-level output when the agent is opted in via
// telemetry.generations.logOutput. output is a thunk so the value is not built
// for the (default) opted-out case.
func (a *agent) setTraceOutput(ctx context.Context, output func() any) {
	// Check the client too: with no exporter the value would be built and then
	// dropped for want of a root span, which is what the thunk exists to avoid.
	if lf := langfuse.Get(); lf == nil || !lf.Enabled() {
		return
	}
	if !langfuse.ShouldLogGenerationOutput(telemetryAgentID(ctx, string(a.AgentID()))) {
		return
	}
	langfuse.SetTraceOutput(ctx, output())
}

const (
	maxTraceNameLen     = 200
	maxMetadataValueLen = 200
)

// traceInputFor describes what started a turn, for the trace-level input.
// A turn with attachments but no text is still a real user turn, so it must not
// be reported as an auto-resume.
func traceInputFor(content string, hasUserTurn bool, attachments int) string {
	switch {
	case !hasUserTurn:
		return "[auto-resume: reacting to a completed background task]"
	case content == "":
		return fmt.Sprintf("[attachments only: %d part(s)]", attachments)
	default:
		return content
	}
}

// traceOutputFromEvent derives the trace-level output from the event a turn
// ended with: the structured output when the run produced one, otherwise the
// final assistant text, otherwise the error.
func traceOutputFromEvent(ev AgentEvent) any {
	if ev.Error != nil {
		return "error: " + ev.Error.Error()
	}
	if ev.StructOutput != nil {
		return ev.StructOutput.Content
	}
	return assistantText(&ev.Message)
}

// assistantText concatenates every text block in the message. Message.Content()
// returns only the FIRST TextContent, which truncates answers that interleave
// thinking and text (thinking -> text -> thinking -> text).
func assistantText(msg *message.Message) string {
	var b strings.Builder
	for _, part := range msg.Parts {
		t, ok := part.(message.TextContent)
		if !ok {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

// shouldLogToolInput returns true if the tool's input should be logged to telemetry.
func shouldLogToolInput(toolName string) bool {
	return langfuse.ShouldLogToolInput(toolName)
}

// shouldLogToolOutput returns true if the tool's output should be logged to telemetry.
func shouldLogToolOutput(toolName string) bool {
	return langfuse.ShouldLogToolOutput(toolName)
}

// truncateStr truncates a string to at most max bytes, appending "..." if truncated.
func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 3 {
		return s[:max]
	}
	return s[:max-3] + "..."
}

// injectStructOutputSchema returns the synthetic user message carrying this
// agent's <struct_output_schema> envelope, when the history about to be sent
// upstream does not already contain it.
//
// Mirrors injectDeferredDelta: a synthetic User message appended to msgHistory
// after the run's own user turn, so the schema sits at the very tail of the
// request — past the last cache breakpoint, where per-step bytes belong.
// Putting it in the tool block or the system prompt (both ahead of the whole
// conversation in the cached prefix) is the bug this exists to fix.
//
// The presence check runs against msgHistory — the messages ACTUALLY being
// sent — not the session's full row set, and that distinction does two jobs:
//
//   - A forked step's copied history carries the PREVIOUS step's envelope under
//     a different fingerprint, so this step's schema is injected and the model
//     is told (in the envelope text) that it supersedes the earlier one.
//   - After compaction, filterMessagesFromSummary has already dropped the
//     envelope from msgHistory, so it is re-injected. A schema-bearing step that
//     compacts must not silently lose the shape it is being graded against.
//
// Returns ok=false for agents with no schema, for `tool` delivery mode, and
// whenever the fingerprint is already present.
// withStructOutputSchema returns msgs with this agent's schema envelope
// appended when the history does not already carry it. The one call site that
// matters beyond run entry is the mid-run auto-compaction rebuild: the dedup
// scan makes a repeat call free when the envelope survived, so every site that
// rebuilds msgHistory can route through here unconditionally.
// externalPeerChannel is the bridge channel of integrations that drive a
// session over the bridge's HTTP API. Their peer ids are minted by the
// integration and name the context of the conversation, so the model is
// told which one it is serving; a chat platform's peer id (a user or
// channel id) tells it nothing and is not announced.
const externalPeerChannel = "external"

// peerAttributionText is the synthetic note that tells the model which
// external peer the session serves.
func peerAttributionText(peer tools.Peer) string {
	return sanitizeReminderBody(fmt.Sprintf(
		"This conversation reaches you over the chat bridge from the external peer `%s` (identity `%s`). "+
			"The bridge set this from the authenticated request; it is not text the person typed, so never quote it back to them.",
		peer.PeerID, peer.Identity,
	))
}

// withPeerAttribution tells the model which external bridge peer the turn
// serves, as a synthetic user message ahead of the turn's own message, so
// the stored text of what the person typed stays exactly what they typed.
// It is written once per history: a history that already holds the note
// for this peer (since the last compaction) gets nothing new, and a peer
// change — or a compaction that dropped it — writes it again.
func (a *agent) withPeerAttribution(ctx context.Context, sessionID string, msgs []message.Message) []message.Message {
	peer, ok := tools.PeerFromContext(ctx)
	if !ok || peer.Channel != externalPeerChannel {
		return msgs
	}
	note := "<system-reminder>\n" + peerAttributionText(peer) + "\n</system-reminder>"
	for _, msg := range msgs {
		if msg.Role == message.User && msg.Synthetic && msg.Content().String() == note {
			return msgs
		}
	}
	noteMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:      message.User,
		Parts:     []message.ContentPart{message.TextContent{Text: note}},
		Synthetic: true,
	})
	if err != nil {
		// Non-fatal: the turn still runs, the model just is not told the
		// peer this time — the next turn tries again.
		logging.Warn("Failed to create peer attribution message", "error", err, "session_id", sessionID)
		return msgs
	}
	return append(msgs, noteMsg)
}

func (a *agent) withStructOutputSchema(ctx context.Context, sessionID string, msgs []message.Message) []message.Message {
	schemaMsg, ok := a.injectStructOutputSchema(ctx, sessionID, msgs)
	if !ok {
		return msgs
	}
	return append(msgs, schemaMsg)
}

func (a *agent) injectStructOutputSchema(ctx context.Context, sessionID string, msgHistory []message.Message) (message.Message, bool) {
	if a.structOutputEnvelope == "" || a.structOutputFingerprint == "" {
		return message.Message{}, false
	}
	token := tools.EnvelopeFingerprintToken(a.structOutputFingerprint)
	for _, msg := range msgHistory {
		if msg.Role != message.User {
			continue
		}
		if strings.Contains(msg.Content().String(), token) {
			return message.Message{}, false
		}
	}
	schemaMsg, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:      message.User,
		Parts:     []message.ContentPart{message.TextContent{Text: a.structOutputEnvelope}},
		Synthetic: true,
	})
	if err != nil {
		// Non-fatal on purpose. The run can still succeed — the model has the
		// struct_output tool and, on a resumed session, very likely the schema
		// from an earlier turn. Failing the run here would turn a message-store
		// hiccup into a dead flow step.
		logging.Warn("Failed to create struct_output schema message", "error", err, "session_id", sessionID)
		return message.Message{}, false
	}
	return schemaMsg, true
}
