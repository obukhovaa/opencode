package agent

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/permission"
)

type Output struct {
	Schema map[string]any `json:"schema,omitempty" yaml:"schema,omitempty"`
}

type AgentInfo struct {
	ID              string           `yaml:"-"`
	Name            string           `yaml:"name,omitempty"`
	Description     string           `yaml:"description,omitempty"`
	Mode            config.AgentMode `yaml:"mode,omitempty"`
	Native          bool             `yaml:"native,omitempty"`
	Hidden          bool             `yaml:"hidden,omitempty"`
	Disabled        bool             `yaml:"disabled,omitempty"`
	Color           string           `yaml:"color,omitempty"`
	Model           string           `yaml:"model,omitempty"`
	MaxTokens       int64            `yaml:"maxTokens,omitempty"`
	MaxTurns        int              `yaml:"maxTurns,omitempty"`
	ReasoningEffort string           `yaml:"reasoningEffort,omitempty"`
	TaskBudget      int64            `yaml:"taskBudget,omitempty"`
	Prompt          string           `yaml:"-"`
	// CompactionThreshold mirrors config.Agent.CompactionThreshold: the
	// context-window fraction in (0, 1] at which this agent's sessions
	// auto-compact. Zero inherits the default.
	CompactionThreshold float64 `yaml:"compactionThreshold,omitempty"`
	// SummarizerMaxInputTokens mirrors config.Agent.SummarizerMaxInputTokens:
	// the cap on what this agent's compaction sends the summarizer, in
	// estimated tokens. Zero means no cap beyond the summarizer's window.
	SummarizerMaxInputTokens int64 `yaml:"summarizerMaxInputTokens,omitempty"`
	// ToolCallTimeoutSeconds mirrors config.Agent.ToolCallTimeoutSeconds:
	// the bound on one tool call in this agent's loop. Nil inherits the
	// top-level value; 0 disables the bound.
	ToolCallTimeoutSeconds *int `yaml:"toolCallTimeoutSeconds,omitempty"`
	// SelfCompact mirrors config.Agent.SelfCompact: whether the agent gets
	// the compact_session tool, and its token floor. Nil when unset.
	SelfCompact *config.SelfCompact `yaml:"selfCompact,omitempty"`
	// MaxParallelTasks mirrors config.Agent.MaxParallelTasks: the hard cap
	// on task-tool subagents running concurrently anywhere in a session
	// rooted at this agent. Zero inherits the default (unlimited).
	MaxParallelTasks int `yaml:"maxParallelTasks,omitempty"`

	// AnswerBeforeQuestion mirrors config.Agent.AnswerBeforeQuestion: the
	// opt-in guard that holds back a question the user would see without
	// an answer after the agent's latest lookup.
	AnswerBeforeQuestion *bool               `yaml:"answerBeforeQuestion,omitempty"`
	DynamicFlow          *config.DynamicFlow `yaml:"dynamicFlow,omitempty"`
	// LangfusePromptPath references this agent's system prompt in Langfuse
	// Prompt Management instead of carrying its text. For a markdown agent
	// it is a frontmatter key and the body must be empty — the body IS the
	// inline prompt, so a non-empty one is the mutual-exclusivity error.
	//
	// Unlike Prompt this IS a YAML field: it is authored in frontmatter,
	// whereas Prompt is assembled from the body.
	LangfusePromptPath string `yaml:"langfusePromptPath,omitempty"`
	// LangfusePromptLabel selects which labelled version of
	// LangfusePromptPath to resolve. Empty means the configured default
	// ("production"). Only legal alongside LangfusePromptPath.
	LangfusePromptLabel string   `yaml:"langfusePromptLabel,omitempty"`
	Skills              []string `yaml:"skills,omitempty"`
	// StructOutputSchemaDelivery overrides the global
	// structOutputSchemaDelivery for this agent ("message" / "tool"). Empty
	// inherits. See openspec/specs/struct-output-schema-delivery/spec.md.
	StructOutputSchemaDelivery string          `yaml:"structOutputSchemaDelivery,omitempty"`
	Permission                 map[string]any  `yaml:"permission,omitempty"`
	Tools                      map[string]bool `yaml:"tools,omitempty"`
	// AllowTools is the allow-list counterpart of Tools. A non-empty value
	// puts the agent in allowlist mode: it gets exactly the tools listed
	// here (exact names or wildcards) and Tools is never consulted, so a
	// tool added to the harness later is not silently granted. Declaring
	// both keys in one source is an error (config.ValidateAgentToolsSource);
	// across sources the later one wins and drops the other, loudly.
	AllowTools      []string        `yaml:"allowTools,omitempty"`
	DeferredTools   map[string]bool `yaml:"deferredTools,omitempty"`
	Output          *Output         `yaml:"output,omitempty"`
	Location        string          `yaml:"-"`
	ParallelToolUse *bool           `yaml:"parallelToolUse,omitempty"`
	// Interactive is set in-memory by AgentFactory.NewAgent when the
	// agent is being constructed for a flow step with `interactive: true`.
	// NOT persisted via YAML — agent-level interactiveness is derived
	// from the flow step, not from the agent definition.
	//
	// When true, GetAgentPrompt replaces the terse "use struct_output
	// for your final response" prompt with one that encourages
	// multi-turn dialogue via the chat bridge first and reserves
	// struct_output for the END of the conversation. The agent
	// effectively becomes a human-in-the-loop collaborator instead of
	// a one-shot answerer.
	Interactive bool `yaml:"-"`
	// BoundPeers is the resolved chat-bridge peer list for the
	// current interactive flow step. Populated by AgentFactory.NewAgent
	// for `interactive: true` steps; nil otherwise. NOT persisted via
	// YAML — derived per-step from interaction.target. Plumbs into
	// GetAgentPromptWithOptions so the "## Reviewer details" section
	// of the interactive prompt knows the mention handle / channel /
	// peerId without flow authors having to template ${args.reviewer.*}
	// into the YAML prompt.
	BoundPeers []bridge.PeerRef `yaml:"-"`
	// Context scopes which context files feed this agent's system prompt
	// (paths, replace/append mode, nested-disclosure opt-out). A YAML
	// frontmatter field for markdown agents; `.opencode.json` overrides it
	// whole via applyConfigOverrides. See docs/context.md.
	Context *contextfile.AgentContext `yaml:"context,omitempty"`
	// StepContext is the flow step's `context` override for the current
	// construction. Populated in-memory by AgentFactory.NewAgent — like
	// Interactive/BoundPeers it is per-call state the prompt builder
	// cannot re-fetch from the registry. NOT persisted via YAML.
	StepContext *contextfile.StepContext `yaml:"-"`
	// ContextVars carries the ${agent} / ${flow.id} / ${flow.step}
	// template token values for context path expansion. Populated
	// in-memory by AgentFactory.NewAgent. NOT persisted via YAML.
	ContextVars contextfile.TemplateVars `yaml:"-"`
	// ListingScope is the flow run's resolved listing scope for this
	// construction. Populated in-memory by AgentFactory.NewAgent. NOT
	// persisted via YAML.
	ListingScope ListingScope `yaml:"-"`
}

// ListingScope holds the resolved path patterns that decide which skills and
// subagent types an agent's listings show in full. A nil list means that
// listing is not scoped; an item outside a non-nil list is listed by name.
type ListingScope struct {
	Skills    []string
	Subagents []string
}

type Registry interface {
	Get(id string) (AgentInfo, bool)
	List() []AgentInfo
	ListByMode(mode config.AgentMode) []AgentInfo
	// Resolves agent specific permission action for a given tool
	EvaluatePermission(agentID, toolName, input string) permission.Action
	// EvaluateReadPermission resolves permission for read-category tools
	// (read, grep, glob, ls). Falls back from specific tool → "read" → "*" → allow.
	EvaluateReadPermission(agentID, toolName, input string) permission.Action
	// ReadDenyPatterns returns file patterns with "deny" action from the
	// read-category permission chain for the given agent and tool.
	ReadDenyPatterns(agentID, toolName string) []string
	IsToolEnabled(agentID, toolName string) bool
	// IsToolExplicitlyEnabled returns true only when the agent's tools map
	// names this tool with an explicit `true` value (or a matching wildcard
	// set to true). Used by tools that are default-deny — the registry's
	// regular IsToolEnabled returns true for unmentioned tools, which is
	// wrong for tools like cron that should require opt-in. Patch additionally
	// requires an exact name; matching wildcard patterns never opt it in.
	IsToolExplicitlyEnabled(agentID, toolName string) bool
	HasTools(agentID string) bool
	GlobalPermissions() map[string]any
}

type registry struct {
	runtimeTools sync.Map
	agents       map[string]AgentInfo
	globalPerms  map[string]any
}

var (
	registryInstance Registry
	registryOnce     sync.Once
)

func GetRegistry() Registry {
	registryOnce.Do(func() {
		registryInstance = newRegistry()
	})
	return registryInstance
}

func InvalidateRegistry() {
	registryOnce = sync.Once{}
	registryInstance = nil
}

func newRegistry() Registry {
	cfg := config.Get()
	agents := make(map[string]AgentInfo)

	registerBuiltins(agents, cfg)
	discoverMarkdownAgents(agents, cfg)
	applyConfigOverrides(agents, cfg)
	normalisePromptSources(agents)
	warnAllowlistOmissions(agents)
	removeDisabledAgents(agents)

	globalPerms := buildGlobalPerms(cfg)

	for _, a := range agents {
		path := "default"
		if a.Location != "" {
			path = a.Location
		}
		// The effective gating model is worth a word in the boot summary: an
		// allowlisted agent and one with no tools config at all are opposite
		// extremes that would otherwise both print as something bland.
		var tools any
		switch {
		case a.UsesToolAllowlist():
			tools = fmt.Sprintf("allowlist: %s", strings.Join(a.AllowTools, ", "))
		case len(a.Tools) == 0:
			tools = "default"
		default:
			tools = a.Tools
		}
		var permissions any
		if len(a.Permission) == 0 {
			permissions = "default"
		} else {
			permissions = a.Permission
		}
		args := []any{"agentID", a.ID, "mode", a.Mode, "model", a.Model, "path", path, "tools", tools, "permissions", permissions}
		if len(a.Skills) > 0 {
			args = append(args, "skills", a.Skills)
		}
		if a.TaskBudget > 0 {
			args = append(args, "taskBudget", a.TaskBudget)
		}
		if a.CompactionThreshold > 0 {
			args = append(args, "compactionThreshold", a.CompactionThreshold)
		}
		if a.SummarizerMaxInputTokens > 0 {
			args = append(args, "summarizerMaxInputTokens", a.SummarizerMaxInputTokens)
		}
		if a.ToolCallTimeoutSeconds != nil {
			args = append(args, "toolCallTimeoutSeconds", *a.ToolCallTimeoutSeconds)
		}
		if a.SelfCompact != nil && a.SelfCompact.Enabled {
			args = append(args, "selfCompactMinTokens", a.SelfCompact.MinTokens)
		}
		if a.RequiresAnswerBeforeQuestion() {
			args = append(args, "answerBeforeQuestion", true)
		}
		logging.Info("Agent discovered", args...)
	}
	return &registry{
		agents:      agents,
		globalPerms: globalPerms,
	}
}

func (r *registry) Get(id string) (AgentInfo, bool) {
	if v, ok := r.runtimeTools.Load(id); ok {
		return v.(AgentInfo), true
	}
	a, ok := r.agents[id]
	return a, ok
}

func (r *registry) List() []AgentInfo {
	result := make([]AgentInfo, 0, len(r.agents))
	for id := range r.agents {
		a, _ := r.Get(id)
		result = append(result, a)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Mode != result[j].Mode {
			return result[i].Mode == config.AgentModeAgent
		}
		return result[i].ID < result[j].ID
	})
	return result
}

func (r *registry) ListByMode(mode config.AgentMode) []AgentInfo {
	var result []AgentInfo
	for id := range r.agents {
		a, _ := r.Get(id)
		if a.Mode == mode && !a.Hidden {
			result = append(result, a)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	return result
}

func (r *registry) EvaluatePermission(agentID, toolName, input string) permission.Action {
	a, ok := r.Get(agentID)
	if !ok {
		if toolName == "patch" {
			return permission.ActionDeny
		}
		return permission.EvaluateToolPermission(toolName, input, nil, r.globalPerms)
	}

	if !a.ToolEnabled(toolName) {
		return permission.ActionDeny
	}

	return permission.EvaluateToolPermission(toolName, input, a.Permission, r.globalPerms)
}

func (r *registry) EvaluateReadPermission(agentID, toolName, input string) permission.Action {
	a, ok := r.Get(agentID)
	if !ok {
		if toolName == "patch" {
			return permission.ActionDeny
		}
		return permission.EvaluateReadToolPermission(toolName, input, nil, r.globalPerms)
	}

	if !a.ToolEnabled(toolName) {
		return permission.ActionDeny
	}

	return permission.EvaluateReadToolPermission(toolName, input, a.Permission, r.globalPerms)
}

func (r *registry) ReadDenyPatterns(agentID, toolName string) []string {
	a, ok := r.Get(agentID)
	if !ok {
		return permission.ReadDenyPatterns(toolName, nil, r.globalPerms)
	}
	return permission.ReadDenyPatterns(toolName, a.Permission, r.globalPerms)
}

func (r *registry) IsToolEnabled(agentID, toolName string) bool {
	a, ok := r.Get(agentID)
	if !ok {
		return toolName != "patch"
	}
	return a.ToolEnabled(toolName)
}

// IsToolExplicitlyEnabled returns true only when the agent's tools map
// contains an explicit entry for this tool that is set to true (either by
// exact match or by a matching wildcard). Unlike IsToolEnabled it returns
// false for tools the agent never mentions — used for default-deny tools
// (e.g. cron) that must require opt-in. Patch only accepts an exact name.
func (r *registry) IsToolExplicitlyEnabled(agentID, toolName string) bool {
	a, ok := r.Get(agentID)
	if !ok {
		return false
	}
	return a.ToolExplicitlyEnabled(toolName)
}

func (r *registry) HasTools(agentID string) bool {
	a, ok := r.Get(agentID)
	if !ok {
		return true
	}
	return a.HasToolAccess()
}

func (r *registry) GlobalPermissions() map[string]any {
	return r.globalPerms
}

// UsesToolAllowlist reports whether this agent gates tools with allowTools
// rather than tools. The two are never both in effect on one entry.
func (info AgentInfo) UsesToolAllowlist() bool {
	return len(info.AllowTools) > 0
}

// ToolEnabled reports whether the named tool is available to this agent.
//
// It is the single place the two gating models are chosen between, so that
// every caller — the construction gate in NewToolSet, the permission gates,
// and the prompt builder — agrees. Allowlist mode grants only what it lists;
// deny-list mode keeps its allow-by-default behaviour except for patch,
// which requires an exact named grant in either mode.
func (info AgentInfo) ToolEnabled(toolName string) bool {
	// Patch is retained for compatibility, but only an exact named grant
	// opts in. Wildcards must not restore the retired default tool.
	if toolName == "patch" {
		return info.ToolExplicitlyEnabled(toolName)
	}
	if info.UsesToolAllowlist() {
		return permission.IsToolAllowlisted(toolName, info.AllowTools)
	}
	return permission.IsToolEnabled(toolName, info.Tools)
}

// ToolExplicitlyEnabled reports whether the agent opted this tool in by name,
// as default-deny tools (cron*) require. In allowlist mode listing a tool IS
// the opt-in — with one exception: a bare "*" entry is the "everything the
// deny-list default would have given me" escape hatch, and that default never
// included the cron tools, so "*" alone must not grant them either. Patch
// accepts only an exact name in either mode, never a wildcard pattern.
func (info AgentInfo) ToolExplicitlyEnabled(toolName string) bool {
	if toolName == "patch" {
		if info.UsesToolAllowlist() {
			return slices.Contains(info.AllowTools, toolName)
		}
		return info.Tools[toolName]
	}
	if info.UsesToolAllowlist() {
		for _, entry := range info.AllowTools {
			if entry == "*" {
				continue
			}
			if entry == toolName || permission.MatchWildcard(entry, toolName) {
				return true
			}
		}
		return false
	}
	if enabled, ok := info.Tools[toolName]; ok {
		return enabled
	}
	for pattern, enabled := range info.Tools {
		if pattern == "*" {
			continue // wildcard "*" doesn't count as explicit opt-in
		}
		if permission.MatchWildcard(pattern, toolName) {
			return enabled
		}
	}
	return false
}

// HasToolAccess reports whether the agent has any tools at all. It drives the
// parallel-tool-use and background-task prompt sections, which are noise for
// a genuinely tool-less agent (summarizer, descriptor) and correct for
// everyone else.
//
// "*": false alone means tool-less. "*": false alongside any explicit grant
// does not: that combination is how an agent narrowed itself down to a
// handful of tools before allowTools existed, and reading it as tool-less
// withheld both sections from agents that were using tools all along.
func (info AgentInfo) HasToolAccess() bool {
	if info.UsesToolAllowlist() {
		return true
	}
	if v, exists := info.Tools["*"]; exists && !v {
		for name, enabled := range info.Tools {
			if name != "*" && enabled {
				return true
			}
		}
		return false
	}
	return true
}

func (info AgentInfo) RequiresAnswerBeforeQuestion() bool {
	return info.AnswerBeforeQuestion != nil && *info.AnswerBeforeQuestion
}

func (info *AgentInfo) AllowsParallelToolUse() bool {
	if info.ParallelToolUse == nil {
		return true
	}
	return *info.ParallelToolUse
}

func registerBuiltins(agents map[string]AgentInfo, cfg *config.Config) {
	builtins := []AgentInfo{
		{
			ID:          config.AgentCoder,
			Name:        "Coder Agent",
			Description: "The default coding agent. Has full access to all tools for development work.",
			Mode:        config.AgentModeAgent,
			Native:      true,
		},
		{
			ID:          config.AgentHivemind,
			Name:        "Hivemind Agent",
			Description: "Supervisory agent for coordinating work across different subagents to achieve complex goals.",
			Mode:        config.AgentModeAgent,
			Native:      true,
			Tools: map[string]bool{
				"bash":      false,
				"edit":      false,
				"multiedit": false,
				"write":     false,
				"delete":    false,
				"patch":     false,
				"lsp":       false,
				// Cron tools are default-deny across the fleet (see
				// IsToolExplicitlyEnabled). Hivemind opts in here so the
				// coordinator can schedule recurring tasks out of the box.
				"croncreate": true,
				"crondelete": true,
				"cronlist":   true,
			},
		},
		{
			ID:          config.AgentExplorer,
			Name:        "Explorer Agent",
			Description: "Fast agent specialized for exploring codebases. Use this when you need to quickly find files by patterns, search code for keywords, or answer questions about the codebase. Do not use it to run bash commands. When calling this agent, specify the desired thoroughness level: \"quick\" for basic searches, \"medium\" for moderate exploration, or \"very thorough\" for comprehensive analysis.",
			Mode:        config.AgentModeSubagent,
			Native:      true,
			Tools: map[string]bool{
				"bash":      false,
				"edit":      false,
				"multiedit": false,
				"write":     false,
				"delete":    false,
				"patch":     false,
				"task":      false,
			},
		},
		{
			ID:          config.AgentWorkhorse,
			Name:        "Workhorse Agent",
			Description: "Autonomous coding agent that receives a task and works until completion. Has full tool access like the coder agent, including bash commands. Use this for tasks that require writing or modifying code.",
			Mode:        config.AgentModeSubagent,
			Native:      true,
			Tools: map[string]bool{
				"task":      false,
				"websearch": false,
			},
		},
		{
			ID:          config.AgentSummarizer,
			Name:        "Summarizer Agent",
			Description: "Summarizes conversation history for context compaction.",
			Mode:        config.AgentModeSubagent,
			Native:      true,
			Hidden:      true,
			Tools: map[string]bool{
				"*": false,
			},
		},
		{
			ID:          config.AgentDescriptor,
			Name:        "Descriptor Agent",
			Description: "Generates short session titles.",
			Mode:        config.AgentModeSubagent,
			Native:      true,
			Hidden:      true,
			Tools: map[string]bool{
				"*": false,
			},
		},
	}

	for _, b := range builtins {
		if agentCfg, ok := cfg.Agents[b.ID]; ok {
			b.Model = string(agentCfg.Model)
			b.MaxTokens = agentCfg.MaxTokens
			b.ReasoningEffort = agentCfg.ReasoningEffort
			b.TaskBudget = agentCfg.TaskBudget
			b.CompactionThreshold = agentCfg.CompactionThreshold
			b.SummarizerMaxInputTokens = agentCfg.SummarizerMaxInputTokens
			b.ToolCallTimeoutSeconds = agentCfg.ToolCallTimeoutSeconds
			b.SelfCompact = agentCfg.SelfCompact
			b.DynamicFlow = agentCfg.DynamicFlow
			b.MaxParallelTasks = agentCfg.MaxParallelTasks
		}
		agents[b.ID] = b
	}
}

func discoverMarkdownAgents(agents map[string]AgentInfo, cfg *config.Config) {
	globalAgents := discoverGlobalMarkdownAgents()
	for _, a := range globalAgents {
		if existing, ok := agents[a.ID]; ok && existing.Native {
			mergeMarkdownIntoExisting(&existing, &a)
			agents[a.ID] = existing
		} else {
			agents[a.ID] = a
		}
	}

	projectAgents := discoverProjectMarkdownAgents(cfg.WorkingDir)
	for _, a := range projectAgents {
		if existing, ok := agents[a.ID]; ok {
			mergeMarkdownIntoExisting(&existing, &a)
			agents[a.ID] = existing
		} else {
			agents[a.ID] = a
		}
	}

	// Custom agent paths have the lowest precedence among discovery
	// sources (mirroring skills' custom-path handling): they contribute
	// only agents whose ID isn't already provided by a builtin, global,
	// or project source. Config overrides (applyConfigOverrides) still
	// win over everything, since they run after this.
	customAgents := discoverCustomPathMarkdownAgents(cfg)
	for _, a := range customAgents {
		if _, ok := agents[a.ID]; ok {
			continue
		}
		agents[a.ID] = a
	}
}

func applyConfigOverrides(agents map[string]AgentInfo, cfg *config.Config) {
	if cfg.Agents == nil {
		return
	}
	for name, agentCfg := range cfg.Agents {
		existing, ok := agents[name]
		if !ok {
			existing = AgentInfo{
				ID:   name,
				Mode: config.AgentModeSubagent,
			}
		}

		if agentCfg.Model != "" {
			existing.Model = string(agentCfg.Model)
		}
		if agentCfg.MaxTokens > 0 {
			existing.MaxTokens = agentCfg.MaxTokens
		}
		if agentCfg.MaxTurns > 0 {
			existing.MaxTurns = agentCfg.MaxTurns
		}
		if agentCfg.ReasoningEffort != "" {
			existing.ReasoningEffort = agentCfg.ReasoningEffort
		}
		if agentCfg.TaskBudget > 0 {
			existing.TaskBudget = agentCfg.TaskBudget
		}
		if agentCfg.CompactionThreshold > 0 {
			existing.CompactionThreshold = agentCfg.CompactionThreshold
		}
		if agentCfg.SummarizerMaxInputTokens > 0 {
			existing.SummarizerMaxInputTokens = agentCfg.SummarizerMaxInputTokens
		}
		if agentCfg.ToolCallTimeoutSeconds != nil {
			existing.ToolCallTimeoutSeconds = agentCfg.ToolCallTimeoutSeconds
		}
		if agentCfg.DynamicFlow != nil {
			existing.DynamicFlow = agentCfg.DynamicFlow
		}
		if agentCfg.SelfCompact != nil {
			existing.SelfCompact = agentCfg.SelfCompact
		}
		if agentCfg.MaxParallelTasks > 0 {
			existing.MaxParallelTasks = agentCfg.MaxParallelTasks
		}
		if agentCfg.AnswerBeforeQuestion != nil {
			existing.AnswerBeforeQuestion = agentCfg.AnswerBeforeQuestion
		}
		if agentCfg.Name != "" {
			existing.Name = agentCfg.Name
		}
		if agentCfg.Description != "" {
			existing.Description = agentCfg.Description
		}
		if agentCfg.Mode != "" {
			existing.Mode = agentCfg.Mode
		}
		if agentCfg.Color != "" {
			existing.Color = agentCfg.Color
		}
		// A prompt source overrides the whole source, not just its own
		// field: a JSON agent that switches an existing markdown agent to
		// a Langfuse reference must clear the inherited body, or the
		// registry would carry both and the reference would look ignored.
		if agentCfg.Prompt != "" {
			existing.Prompt = agentCfg.Prompt
			existing.LangfusePromptPath = ""
			existing.LangfusePromptLabel = ""
		}
		if agentCfg.LangfusePromptPath != "" {
			existing.LangfusePromptPath = agentCfg.LangfusePromptPath
			existing.LangfusePromptLabel = agentCfg.LangfusePromptLabel
			existing.Prompt = ""
		} else if agentCfg.LangfusePromptLabel != "" {
			// A label with no path of its own re-labels the path this agent
			// already has (from a markdown definition, typically) — the
			// natural way to point one environment at a `staging` prompt.
			// Every other agent key is a partial override; without this
			// branch the prompt source would be the sole exception, and the
			// label would be silently dropped.
			existing.LangfusePromptLabel = agentCfg.LangfusePromptLabel
		}
		if agentCfg.Hidden {
			existing.Hidden = true
		}
		if agentCfg.Disabled {
			existing.Disabled = true
		}
		if agentCfg.Permission != nil {
			existing.Permission = mergePermissions(existing.Permission, agentCfg.Permission)
		}
		// len, not != nil: encoding/json unmarshals `"allowTools": []` into a
		// non-nil empty slice, and an empty declaration grants nothing — it must
		// not switch the agent into allowlist mode nor drop the inherited tools
		// map, or the agent ends up with no gate at all. Same for tools below.
		if len(agentCfg.AllowTools) > 0 {
			dropInheritedTools(&existing, "config")
			existing.AllowTools = deduplicateAllowTools(agentCfg.AllowTools, name)
		}
		if len(agentCfg.Tools) > 0 {
			dropInheritedAllowTools(&existing, "config")
			if existing.Tools == nil {
				existing.Tools = make(map[string]bool)
			}
			maps.Copy(existing.Tools, agentCfg.Tools)
		}
		if agentCfg.DeferredTools != nil {
			if existing.DeferredTools == nil {
				existing.DeferredTools = make(map[string]bool)
			}
			maps.Copy(existing.DeferredTools, agentCfg.DeferredTools)
		}
		if agentCfg.Output != nil && agentCfg.Output.Schema != nil {
			if existing.Output == nil {
				existing.Output = &Output{}
			}
			existing.Output.Schema = agentCfg.Output.Schema
		}
		if agentCfg.ParallelToolUse != nil {
			existing.ParallelToolUse = agentCfg.ParallelToolUse
		}
		if agentCfg.Skills != nil {
			existing.Skills = deduplicateSkills(agentCfg.Skills, name)
		}
		if agentCfg.StructOutputSchemaDelivery != "" {
			existing.StructOutputSchemaDelivery = agentCfg.StructOutputSchemaDelivery
		}
		// Like Output: a declared context object replaces the whole
		// inherited one — paths/mode/nested travel together.
		if agentCfg.Context != nil {
			existing.Context = agentCfg.Context
		}

		agents[name] = existing
	}
}

func mergePermissions(base, overlay map[string]any) map[string]any {
	if base == nil {
		return overlay
	}
	if overlay == nil {
		return base
	}
	merged := make(map[string]any, len(base))
	maps.Copy(merged, base)
	maps.Copy(merged, overlay)
	return merged
}

func mergeMarkdownIntoExisting(existing, md *AgentInfo) {
	if md.Name != "" {
		existing.Name = md.Name
	}
	if md.Description != "" {
		existing.Description = md.Description
	}
	if md.Mode != "" {
		existing.Mode = md.Mode
	}
	if md.Color != "" {
		existing.Color = md.Color
	}
	if md.Model != "" {
		existing.Model = md.Model
	}
	if md.MaxTurns > 0 {
		existing.MaxTurns = md.MaxTurns
	}
	if md.TaskBudget > 0 {
		existing.TaskBudget = md.TaskBudget
	}
	if md.CompactionThreshold > 0 {
		existing.CompactionThreshold = md.CompactionThreshold
	}
	if md.SummarizerMaxInputTokens > 0 {
		existing.SummarizerMaxInputTokens = md.SummarizerMaxInputTokens
	}
	if md.ToolCallTimeoutSeconds != nil {
		existing.ToolCallTimeoutSeconds = md.ToolCallTimeoutSeconds
	}
	if md.DynamicFlow != nil {
		existing.DynamicFlow = md.DynamicFlow
	}
	if md.SelfCompact != nil {
		existing.SelfCompact = md.SelfCompact
	}
	if md.MaxParallelTasks > 0 {
		existing.MaxParallelTasks = md.MaxParallelTasks
	}
	if md.AnswerBeforeQuestion != nil {
		existing.AnswerBeforeQuestion = md.AnswerBeforeQuestion
	}
	// As in applyConfigOverrides: a prompt source replaces the source, so
	// the two can never both be set on one registry entry.
	if md.Prompt != "" {
		existing.Prompt = md.Prompt
		existing.LangfusePromptPath = ""
		existing.LangfusePromptLabel = ""
	}
	if md.LangfusePromptPath != "" {
		existing.LangfusePromptPath = md.LangfusePromptPath
		existing.LangfusePromptLabel = md.LangfusePromptLabel
		existing.Prompt = ""
	} else if md.LangfusePromptLabel != "" {
		// As in applyConfigOverrides: a label alone re-labels an inherited
		// path rather than being dropped.
		existing.LangfusePromptLabel = md.LangfusePromptLabel
	}
	if md.Permission != nil {
		existing.Permission = mergePermissions(existing.Permission, md.Permission)
	}
	// len, not != nil: yaml.v3 unmarshals an empty `allowTools: []` sequence
	// into a non-nil empty slice. See applyConfigOverrides.
	if len(md.AllowTools) > 0 {
		dropInheritedTools(existing, md.Location)
		existing.AllowTools = deduplicateAllowTools(md.AllowTools, existing.ID)
	}
	if len(md.Tools) > 0 {
		dropInheritedAllowTools(existing, md.Location)
		if existing.Tools == nil {
			existing.Tools = make(map[string]bool)
		}
		maps.Copy(existing.Tools, md.Tools)
	}
	if md.DeferredTools != nil {
		if existing.DeferredTools == nil {
			existing.DeferredTools = make(map[string]bool)
		}
		maps.Copy(existing.DeferredTools, md.DeferredTools)
	}
	if md.Output != nil && md.Output.Schema != nil {
		if existing.Output == nil {
			existing.Output = &Output{}
		}
		existing.Output.Schema = md.Output.Schema
	}
	if md.Hidden {
		existing.Hidden = true
	}
	if md.Disabled {
		existing.Disabled = true
	}
	if md.ParallelToolUse != nil {
		existing.ParallelToolUse = md.ParallelToolUse
	}
	if md.Skills != nil {
		existing.Skills = deduplicateSkills(md.Skills, existing.ID)
	}
	if md.StructOutputSchemaDelivery != "" {
		existing.StructOutputSchemaDelivery = md.StructOutputSchemaDelivery
	}
	// As in applyConfigOverrides: a declared context replaces the whole
	// inherited object.
	if md.Context != nil {
		existing.Context = md.Context
	}
	existing.Location = md.Location
}

// dropInheritedTools clears a deny-list inherited from a lower-precedence
// definition tier because a higher one switched the agent to an allowlist.
// The two models cannot be in effect at once, and keeping the map would make
// the allowlist look like it had been ignored.
//
// It warns with the dropped keys rather than dropping them quietly: a
// built-in's `croncreate: true` opt-in is among them, so an operator moving
// e.g. hivemind to an allowlist has to be able to see what they gave up.
func dropInheritedTools(existing *AgentInfo, source string) {
	if len(existing.Tools) == 0 {
		existing.Tools = nil
		return
	}
	dropped := make([]string, 0, len(existing.Tools))
	for name := range existing.Tools {
		dropped = append(dropped, name)
	}
	sort.Strings(dropped)
	logging.Warn("Agent switched to allowTools — inherited tools map dropped",
		"agent", existing.ID, "source", sourceLabel(source), "dropped", dropped)
	existing.Tools = nil
}

// dropInheritedAllowTools is the mirror image: a higher tier declaring a
// deny-list discards an allowlist inherited from below.
func dropInheritedAllowTools(existing *AgentInfo, source string) {
	if len(existing.AllowTools) == 0 {
		existing.AllowTools = nil
		return
	}
	logging.Warn("Agent switched to tools — inherited allowTools dropped",
		"agent", existing.ID, "source", sourceLabel(source), "dropped", existing.AllowTools)
	existing.AllowTools = nil
}

func sourceLabel(source string) string {
	if source == "" {
		return "unknown"
	}
	return source
}

// deduplicateAllowTools returns a new slice with duplicate entries removed,
// preserving the order of first occurrence. Mirrors deduplicateSkills: the
// whole slice replaces the inherited one, so a repeated entry is an authoring
// slip worth naming rather than a merge artefact.
func deduplicateAllowTools(entries []string, agentID string) []string {
	if len(entries) == 0 {
		return entries
	}
	seen := make(map[string]bool, len(entries))
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		if seen[entry] {
			logging.Warn("Duplicate allowTools entry in agent definition, ignoring", "agentID", agentID, "tool", entry)
			continue
		}
		seen[entry] = true
		result = append(result, entry)
	}
	return result
}

// Tool names the engine injects on the agent's behalf rather than the author
// calling them. Duplicated here instead of imported from internal/llm/tools,
// which imports this package — same reason internal/llm/prompt keeps its own
// copies of taskToolName and cronCreateToolName.
const (
	structOutputToolName = "struct_output"
	toolSearchToolName   = "toolsearch"
)

// warnAllowlistOmissions flags allowlisted agents whose declaration needs a
// tool they did not list. Allowlist mode deliberately has no implicit grants:
// an output schema does not conjure struct_output, and deferredTools does not
// conjure toolsearch (NewToolSet already fails open on the latter). Both are
// warnings rather than errors because either combination can be legitimate
// mid-migration, and refusing the boot over one is worse than the agent
// running one tool short of what its author expected.
func warnAllowlistOmissions(agents map[string]AgentInfo) {
	for id, a := range agents {
		if !a.UsesToolAllowlist() {
			continue
		}
		if a.Output != nil && a.Output.Schema != nil && !a.ToolEnabled(structOutputToolName) {
			logging.Warn("Agent declares an output schema but allowTools omits struct_output — structured output will not be available",
				"agent", id, "allowTools", a.AllowTools)
		}
		if len(a.DeferredTools) > 0 && !a.ToolEnabled(toolSearchToolName) {
			logging.Warn("Agent declares deferredTools but allowTools omits toolsearch — deferral will be ignored",
				"agent", id, "allowTools", a.AllowTools)
		}
	}
}

// deduplicateSkills returns a new slice with duplicate skill names removed,
// preserving the order of first occurrence. Logs a warning for each duplicate found.
func deduplicateSkills(skills []string, agentID string) []string {
	if len(skills) == 0 {
		return skills
	}
	seen := make(map[string]bool, len(skills))
	result := make([]string, 0, len(skills))
	for _, name := range skills {
		if seen[name] {
			logging.Warn("Duplicate skill in agent definition, ignoring", "agentID", agentID, "skill", name)
			continue
		}
		seen[name] = true
		result = append(result, name)
	}
	return result
}

func removeDisabledAgents(agents map[string]AgentInfo) {
	for id, a := range agents {
		if a.Disabled {
			logging.Info("Agent disabled, removing from registry", "agentID", id)
			delete(agents, id)
		}
	}
}

func buildGlobalPerms(cfg *config.Config) map[string]any {
	perms := make(map[string]any)
	if cfg.Permission != nil {
		if cfg.Permission.Skill != nil {
			perms["skill"] = cfg.Permission.Skill
		}
		maps.Copy(perms, cfg.Permission.Rules)
	}
	return perms
}

func discoverGlobalMarkdownAgents() []AgentInfo {
	var agents []AgentInfo

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return agents
	}

	globalDirs := []string{
		filepath.Join(homeDir, ".config", config.ProfileAppName(), "agents"),
		filepath.Join(homeDir, config.ProfileAgentsDirName(), "types"),
	}

	for _, dir := range globalDirs {
		found := scanAgentDirectory(dir)
		agents = append(agents, found...)
	}
	return agents
}

func discoverProjectMarkdownAgents(workingDir string) []AgentInfo {
	var agents []AgentInfo
	if workingDir == "" {
		return agents
	}

	projectDirs := []string{
		filepath.Join(workingDir, ".opencode", "agents"),
		filepath.Join(workingDir, ".agents", "types"),
	}

	for _, dir := range projectDirs {
		found := scanAgentDirectory(dir)
		agents = append(agents, found...)
	}
	return agents
}

// discoverCustomPathMarkdownAgents scans the directories listed in
// cfg.AgentPaths for markdown agent definitions. It mirrors the skills
// package's discoverCustomPaths: "~/" is expanded to the home directory and
// relative paths are resolved against the working directory. Missing paths and
// non-directories are logged and skipped rather than failing discovery.
func discoverCustomPathMarkdownAgents(cfg *config.Config) []AgentInfo {
	if cfg == nil || len(cfg.AgentPaths) == 0 {
		return nil
	}

	var agents []AgentInfo
	homeDir, _ := os.UserHomeDir()

	for _, agentPath := range cfg.AgentPaths {
		// Expand ~ to the home directory.
		expanded := agentPath
		if strings.HasPrefix(agentPath, "~/") && homeDir != "" {
			expanded = filepath.Join(homeDir, agentPath[2:])
		}

		// Resolve relative paths against the working directory.
		resolved := expanded
		if !filepath.IsAbs(expanded) {
			resolved = filepath.Join(cfg.WorkingDir, expanded)
		}

		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			logging.Warn("Agent path not found or not a directory", "path", resolved)
			continue
		}

		agents = append(agents, scanAgentDirectory(resolved)...)
	}

	return agents
}

func scanAgentDirectory(dir string) []AgentInfo {
	var agents []AgentInfo

	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return agents
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		logging.Warn("Failed to read agent directory", "dir", dir, "error", err)
		return agents
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".md") {
			continue
		}

		fullPath := filepath.Join(dir, name)
		agent, err := parseAgentMarkdown(fullPath)
		if err != nil {
			// Error, not Warn: the whole definition is discarded, so the
			// agent silently reverts to its built-in defaults (or vanishes
			// entirely). The equivalent mistake in .opencode.json fails the
			// boot — this is the quiet half of that asymmetry, and it needs
			// to be findable in the log.
			logging.Error("Failed to parse agent markdown — definition ignored", "path", fullPath, "error", err)
			continue
		}
		agents = append(agents, *agent)
	}
	return agents
}

func parseAgentMarkdown(path string) (*AgentInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read agent file: %w", err)
	}

	content := string(data)

	if !strings.HasPrefix(content, "---\n") && !strings.HasPrefix(content, "---\r\n") {
		return nil, fmt.Errorf("missing frontmatter delimiter in %s", path)
	}

	lines := strings.Split(content, "\n")
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx == -1 {
		return nil, fmt.Errorf("missing frontmatter end delimiter in %s", path)
	}

	frontmatter := strings.Join(lines[1:endIdx], "\n")
	body := ""
	if endIdx+1 < len(lines) {
		body = strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n"))
	}

	var agent AgentInfo
	if err := yaml.Unmarshal([]byte(frontmatter), &agent); err != nil {
		return nil, fmt.Errorf("invalid YAML frontmatter in %s: %w", path, err)
	}

	baseName := strings.TrimSuffix(filepath.Base(path), ".md")
	agent.ID = baseName
	if agent.Name == "" {
		agent.Name = baseName
	}
	// For a markdown agent the body IS the inline prompt, so "declared
	// both" reads as "frontmatter names a Langfuse prompt AND the file has
	// a body". Reject it here rather than picking one: a file carrying
	// both is a half-finished migration, and silently running the body
	// would make the reference look broken on the Langfuse side.
	if err := config.ValidateAgentPromptSource(baseName, strings.TrimSpace(body) != "", agent.LangfusePromptPath); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// One file picks one tool-gating model. Cross-source overrides are still
	// legal (that is how a builtin's Go-declared Tools map can be replaced by
	// an allowlist), so this is deliberately a per-file check.
	if err := config.ValidateAgentToolsSource(baseName, len(agent.Tools) > 0, len(agent.AllowTools) > 0); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if agent.CompactionThreshold != 0 && !config.ValidCompactionThreshold(agent.CompactionThreshold) {
		logging.Warn("invalid compactionThreshold in agent frontmatter, must be in (0, 1]; using the default",
			"agent", baseName, "path", path, "compaction_threshold", agent.CompactionThreshold)
		agent.CompactionThreshold = 0
	}
	if agent.SummarizerMaxInputTokens < 0 {
		logging.Warn("invalid summarizerMaxInputTokens in agent frontmatter, must be positive; ignoring it",
			"agent", baseName, "path", path, "summarizer_max_input_tokens", agent.SummarizerMaxInputTokens)
		agent.SummarizerMaxInputTokens = 0
	}
	if agent.MaxParallelTasks < 0 {
		logging.Warn("invalid maxParallelTasks in agent frontmatter, must not be negative; treating as unlimited",
			"agent", baseName, "path", path, "max_parallel_tasks", agent.MaxParallelTasks)
		agent.MaxParallelTasks = 0
	}
	if agent.ToolCallTimeoutSeconds != nil && *agent.ToolCallTimeoutSeconds < 0 {
		logging.Warn("invalid toolCallTimeoutSeconds in agent frontmatter, must not be negative; ignoring it",
			"agent", baseName, "path", path, "tool_call_timeout_seconds", *agent.ToolCallTimeoutSeconds)
		agent.ToolCallTimeoutSeconds = nil
	}
	if sc, ok := config.ValidSelfCompact(agent.SelfCompact); !ok {
		logging.Warn("invalid selfCompact.minTokens in agent frontmatter, must not be negative; using no floor",
			"agent", baseName, "path", path, "min_tokens", agent.SelfCompact.MinTokens)
		agent.SelfCompact = sc
	}
	if !config.ValidDynamicFlow(agent.DynamicFlow) {
		return nil, fmt.Errorf("invalid dynamicFlow settings (flowComplexity or namedFlows) in %s", path)
	}
	agent.Prompt = body
	agent.Location = path

	// For compatibility with upstream opencode
	if agent.Mode == "primary" {
		agent.Mode = config.AgentModeAgent
	}

	if agent.Mode == "" {
		agent.Mode = config.AgentModeSubagent
	}

	return &agent, nil
}

// normalisePromptSources cleans up prompt-source fields once every
// definition layer has been merged, which is the first point at which an
// entry's final prompt source is known.
//
// Two jobs:
//
//   - Trim the path. ValidateAgentPromptSource compares it trimmed, so
//     `"langfusePromptPath": "  "` validates as "no reference", but every
//     consumer checks it untrimmed and would send "  " to Langfuse and fail
//     agent construction on a key validation already discounted.
//   - Drop a label that has no path. A label alone selects a version of
//     nothing. It is legal per layer — that is what makes a label-only
//     override possible — so it can only be judged here, and it is a
//     no-op rather than a failure: refusing to boot over a stray key on an
//     agent that is otherwise fine is worse than ignoring it loudly.
func normalisePromptSources(agents map[string]AgentInfo) {
	for id, a := range agents {
		trimmed := strings.TrimSpace(a.LangfusePromptPath)
		changed := trimmed != a.LangfusePromptPath
		a.LangfusePromptPath = trimmed

		if a.LangfusePromptPath == "" && a.LangfusePromptLabel != "" {
			logging.Warn("Agent sets langfusePromptLabel with no langfusePromptPath — ignoring the label",
				"agent", id, "label", a.LangfusePromptLabel)
			a.LangfusePromptLabel = ""
			changed = true
		}
		if changed {
			agents[id] = a
		}
	}
}
