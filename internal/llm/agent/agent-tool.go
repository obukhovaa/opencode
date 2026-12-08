package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/contextfile"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/session"
)

type agentTool struct {
	sessions    session.Service
	permissions permission.Service
	registry    agentregistry.Registry
	factory     AgentFactory
	// listingScope is the run's resolved subagent scope: subagent types
	// outside it are listed by name only. Nil means unscoped.
	listingScope []string
	logScopeOnce sync.Once
	agentID      string
}

const (
	TaskToolName = "task"
)

type TaskParams struct {
	Prompt       string `json:"prompt"`
	SubagentType string `json:"subagent_type"`
	TaskID       string `json:"task_id,omitempty"`
	TaskTitle    string `json:"task_title,omitempty"`
	// Async spawns the subagent in the background. The tool returns an
	// immediate ack containing the task_id; the subagent's final response
	// arrives later as a synthetic Assistant(ToolCall name="task") +
	// Tool(ToolResult) pair injected via task.EnqueueTaskCompletion.
	//
	// Default (false) preserves the synchronous behavior every existing
	// caller relies on — the tool blocks on the subagent's `done` channel
	// and returns the final response in-line.
	Async bool `json:"async,omitempty"`
}

type TaskResponseMetadata struct {
	TaskID         string `json:"task_id"`
	SubagentType   string `json:"subagent_type"`
	SubagentName   string `json:"subagent_name"`
	IsResumed      bool   `json:"is_resumed"`
	IsStructOutput bool   `json:"is_struct_output"`
}

// Deprecated: use TaskParams instead
type AgentParams = TaskParams

func (b *agentTool) Info() tools.ToolInfo {
	var agentDescs []string
	var namesOnly []string

	for _, a := range b.registry.ListByMode(config.AgentModeSubagent) {
		if b.listingScope != nil && !tools.InListingScope(b.listingScope, a.Location) {
			namesOnly = append(namesOnly, a.ID)
			continue
		}
		desc := a.Description
		if desc == "" {
			desc = "No description available"
		}
		agentDescs = append(agentDescs, fmt.Sprintf("- %s: %s", a.ID, desc))
	}

	availableAgents := strings.Join(agentDescs, "\n")
	if len(namesOnly) > 0 {
		sort.Strings(namesOnly)
		availableAgents += "\n\nOther subagent types (listed by name only, outside this run's focus; any of them can still be used as subagent_type when the task needs it): " +
			strings.Join(namesOnly, ", ")
	}
	if b.listingScope != nil {
		b.logScopeOnce.Do(func() {
			logging.Info("Scoped subagent listing", "agent", b.agentID, "listing", "subagents", "full", len(agentDescs), "names_only", len(namesOnly))
		})
	}
	description := "Launch a new agent to handle complex, multistep tasks autonomously.\n\n" +
		"Available subagent types:\n" + availableAgents + "\n\n" +
		"When to use the Task tool:\n" +
		"- When you have to coordinate work across different subagents with or without explicitly provided Flow.\n" +
		"- When you are searching for a keyword or file and are not confident that you will find the right match on the first try.\n" +
		"- When you need to inspect and analyze images, use the agent tool to perform the search and inspection for you.\n\n" +
		"When NOT to use the Task tool:\n" +
		"- If you want to read a specific file path, use the read or glob tool instead of the Task tool, to find the match more quickly\n" +
		"- If you are searching for a specific class definition like \"class Foo\", use the glob tool instead, to find the match more quickly\n\n" +
		"Usage notes:\n" +
		"1. Launch independent agents with non-conflicting writes concurrently using a single message with multiple tool uses. Run dependent tasks sequentially after inspecting earlier results; never guess values from unfinished tasks.\n" +
		"2. When the agent is done, it will return a single message back to you. The result returned by the agent is not visible to the user. To show the user the result, you should send a text message back to the user with a concise summary of the result.\n" +
		"3. Each agent invocation starts with a fresh context unless you provide task_id to resume the same subagent session (which continues with its previous messages and tool outputs). When starting fresh, your prompt should contain a highly detailed task description for the agent to perform autonomously and you should specify exactly what information the agent should return back to you in its final and only message to you.\n" +
		"4. Use subagent results as evidence. Check completion claims against reported failures and relevant verification; avoid duplicating research already delegated.\n" +
		"5. Clearly tell the agent whether you expect it to write code or just to do research (search, file reads, web fetches, etc.), since it is not aware of the user's intent."

	return tools.ToolInfo{
		Name:        TaskToolName,
		Description: description,
		Parameters: map[string]any{
			"prompt": map[string]any{
				"type":        "string",
				"description": "The task for the agent to perform",
			},
			"subagent_type": map[string]any{
				"type":        "string",
				"description": "The type of subagent to use (e.g., 'explorer', 'workhorse')",
			},
			"task_id": map[string]any{
				"type":        "string",
				"description": "Optional. Provide a task_id from a previous invocation to resume that subagent session with its prior context.",
			},
			"task_title": map[string]any{
				"type":        "string",
				"description": "A short (up to 80 char long) title describing the task to perform",
			},
			"async": map[string]any{
				"type":        "boolean",
				"description": "If true, spawn the subagent in the background. The tool returns IMMEDIATELY with an ack containing a `task_id`. When the subagent finishes, a synthetic completion notification is automatically injected into THIS session (no polling). Use this to fan out independent work with non-conflicting writes. Continue useful independent work while the subagent runs; when only asynchronous work remains, follow the background-task waiting instructions without claiming success or emitting struct_output. The synchronous default (false) blocks until the subagent finishes. Use `tasklist`/`taskstop` to inspect/kill async tasks.",
			},
		},
		Required: []string{"prompt", "subagent_type", "task_title"},
	}
}

func (b *agentTool) Run(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
	var params TaskParams
	if err := json.Unmarshal([]byte(call.Input), &params); err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}
	if params.Prompt == "" {
		return tools.NewTextErrorResponse("prompt is required"), nil
	}
	if params.SubagentType == "" {
		return tools.NewTextErrorResponse("subagent_type is required"), nil
	}

	sessionID, messageID := tools.GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return tools.ToolResponse{}, fmt.Errorf("session_id and message_id are required")
	}

	// Validate the subagent exists in the registry
	subagentType := params.SubagentType
	subagentInfo, ok := b.registry.Get(subagentType)
	if !ok || subagentInfo.Mode != config.AgentModeSubagent {
		available := b.registry.ListByMode(config.AgentModeSubagent)
		names := make([]string, 0, len(available))
		for _, a := range available {
			names = append(names, a.ID)
		}
		return tools.NewTextErrorResponse(fmt.Sprintf("unknown subagent type %q. Available: %s", subagentType, strings.Join(names, ", "))), nil
	}

	// Subagents invoked via the task tool never represent an
	// interactive flow step — that's the parent agent's role. Pass
	// interactive=false.
	a, err := b.factory.NewAgent(ctx, subagentType, nil, "", false, nil, nil, contextfile.TemplateVars{}, ModelOverride{})
	if err != nil {
		return tools.ToolResponse{}, fmt.Errorf("error creating agent: %s", err)
	}

	var taskSession session.Session
	isResumed := false
	if params.TaskID != "" {
		existing, getErr := b.sessions.Get(ctx, params.TaskID)
		if getErr == nil {
			taskSession = existing
			isResumed = true
		}
	}
	if !isResumed {
		childID := call.TaskSessionID
		if childID == "" {
			childID = uuid.NewString()
		}
		taskSession, err = b.sessions.CreateTaskSession(ctx, childID, sessionID, fmt.Sprintf("%s task: %s", subagentType, params.TaskTitle))
		if err != nil {
			return tools.ToolResponse{}, fmt.Errorf("error creating session: %s", err)
		}
	}
	// Link the subagent session to its caller so it resolves auto-approve
	// (and persistent grants) through the caller live. A one-time copy here
	// goes stale: toggling auto-approve after the subagent was spawned — or
	// resuming a task created before the toggle — left the subagent
	// prompting for every tool call while the status bar showed
	// auto-approve enabled.
	b.permissions.LinkSession(taskSession.ID, sessionID)

	prompt := params.Prompt
	if !isResumed {
		// Prepend task_id context so the subagent is aware of its own task_id.
		// Only on first invocation — resumed sessions already have this in history.
		prompt = fmt.Sprintf(
			"<task_context>\nYou have been spawned as subagent %q to work on task: %q.\nYour task_id is %q — the caller can pass this task_id back to the task tool to resume this same subagent session with its prior messages and tool outputs preserved.\n</task_context>\n\n%s",
			subagentType, params.TaskTitle, taskSession.ID, params.Prompt,
		)
	}

	// Async path: spawn the subagent in the background, return an
	// immediate ack. A goroutine waits on `done` and fires the synthetic
	// completion via task.EnqueueTaskCompletion when the subagent exits.
	if params.Async {
		return b.runAsync(ctx, call, params, sessionID, subagentType, subagentInfo, taskSession, isResumed, a, prompt)
	}

	release, acquired := tools.AcquireFlowTask(ctx)
	if !acquired {
		return tools.NewTextErrorResponse(fmt.Sprintf("Parallel subagent limit reached (%d); wait for a running task to finish.", tools.FlowTaskLimit(ctx))), nil
	}
	defer release()

	baseline, err := b.beginTaskRun(ctx, taskSession, isResumed)
	if err != nil {
		return tools.ToolResponse{}, fmt.Errorf("error while running task agent: %w", err)
	}
	defer activeTaskRuns.Delete(taskSession.ID)

	// The subagent inherits the caller's NonInteractive marker (GENAI-140).
	// Under a flow step that means the subagent drains its own background
	// tasks before it answers and has its foreground sleeps redirected,
	// exactly like the step's primary agent; in the TUI the marker is
	// false and nothing changes. Launching through the zero-value Run shim
	// switched both halves of the no-poll contract off for every subagent.
	done, err := a.RunWith(ctx, taskSession.ID, prompt, tools.FlowTaskTurns(ctx), subagentRunOptions(ctx))
	if err != nil {
		return tools.ToolResponse{}, fmt.Errorf("error while running task agent: %s", err)
	}
	result := completedTaskRun(done)

	// Attribute this run's spend to the parent BEFORE any error/early-return
	// branch, so a failed, cancelled or hung run still hands over what it
	// cost. The roll-up is a side effect: on failure it logs and the caller
	// still sees the real subagent result.
	b.rollUpSubagentCost(ctx, sessionID, taskSession.ID, baseline)

	if result.Error != nil {
		return tools.ToolResponse{}, fmt.Errorf("error while running task agent: %s", result.Error)
	}

	response := result.Message
	if response.Role != message.Assistant {
		return tools.NewTextErrorResponse("no response"), nil
	}
	responseContent, isStructOutput := buildTaskResponseContent(result, taskSession.ID)
	logging.Debug("Task completed", "subagent", subagentType, "structured", isStructOutput, "error", result.Error)

	agentName := subagentType
	if subagentInfo.Name != "" {
		agentName = subagentInfo.Name
	}

	return tools.WithResponseMetadata(
		tools.NewTextResponse(responseContent),
		TaskResponseMetadata{
			taskSession.ID,
			subagentType,
			agentName,
			isResumed,
			isStructOutput,
		}), nil
}

// costRollUpTimeout bounds the roll-up's own database work. Its ctx is
// detached from the caller's cancellation (a cancelled run must still hand
// over its spend) but must not hang a finished task on a stuck database.
const costRollUpTimeout = 30 * time.Second

// rollUpSubagentCost adds the spend since this run started to its caller.
func (b *agentTool) rollUpSubagentCost(ctx context.Context, parentSessionID, taskSessionID string, baseline float64) {
	accCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), costRollUpTimeout)
	defer cancel()

	child, err := b.sessions.Get(accCtx, taskSessionID)
	if err != nil {
		logging.Warn("task tool: cost rollup get subagent failed",
			"task_session", taskSessionID, "err", err)
		return
	}
	delta := child.Cost - baseline
	switch {
	case delta > 0:
		if _, err := b.sessions.AddCost(accCtx, parentSessionID, delta); err != nil {
			logging.Warn("task tool: cost rollup add to parent failed",
				"parent_session", parentSessionID, "task_session", taskSessionID, "delta", delta, "err", err)
		}
	case delta < 0:
		logging.Warn("task tool: subagent cost below its run baseline; nothing rolled up",
			"task_session", taskSessionID, "baseline", baseline, "cost", child.Cost)
	}
}

// buildTaskResponseContent produces the content body for the task tool's
// response — either the subagent's normal text response (with task_id and
// task_resume_hint trailers) or its struct_output content. Returns the
// content and whether it was a struct output.
func buildTaskResponseContent(result AgentEvent, taskSessionID string) (content string, isStructOutput bool) {
	content = result.Message.Content().String()
	isStructOutput = result.StructOutput != nil && result.StructOutput.Content != ""
	if isStructOutput {
		content = result.StructOutput.Content
		return
	}
	content = fmt.Sprintf(
		"%s\n\n<task_id>%s</task_id>\n<task_resume_hint>To continue this same subagent session later, call the %s tool again with task_id=%q. Mention this task_id (alongside a short description of what was done) in your reply so the user can reference or resume it.</task_resume_hint>",
		content, taskSessionID, TaskToolName, taskSessionID,
	)
	return
}

func (a *agentTool) AllowParallelism(call tools.ToolCall, allCalls []tools.ToolCall) bool {
	return true
}

func (b *agentTool) IsBaseline() bool { return true }

func NewAgentTool(
	sessions session.Service,
	permissions permission.Service,
	reg agentregistry.Registry,
	factory AgentFactory,
	agentID string,
	listingScope []string,
) tools.BaseTool {
	return &agentTool{
		sessions:     sessions,
		permissions:  permissions,
		registry:     reg,
		factory:      factory,
		listingScope: listingScope,
		agentID:      agentID,
	}
}
