package agent

import (
	"context"
	"fmt"
	"os"

	"github.com/opencode-ai/opencode/internal/db"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/task"
)

// subagentBaseContext returns the base context for a detached async
// subagent run: the step-scoped ctx installed by the flow runner when
// present (see tools.StepScopedContextKey — survives single turns, dies
// with the step), else context.Background(). Interactive callers never
// install the value, so their async subagents keep today's unbounded
// lifetime.
func subagentBaseContext(ctx context.Context) context.Context {
	if base := tools.StepScopedContext(ctx); base != nil {
		return base
	}
	return context.Background()
}

// subagentRunOptions derives a subagent's RunOptions from the caller's
// tool-execution ctx: the NonInteractive marker is inherited, nothing
// else. A flow step's subagent therefore holds its turn open until its
// own background tasks finish and has its foreground sleeps redirected,
// the two halves of the no-poll contract that the zero-value Run shim
// had switched off for every subagent (GENAI-140). Interactive callers
// carry no marker, so their subagents are unchanged.
func subagentRunOptions(callerCtx context.Context) RunOptions {
	return RunOptions{NonInteractive: tools.IsNonInteractive(callerCtx)}
}

// runAsync spawns the subagent in the background and returns an immediate
// ack ToolResult. A goroutine waits on the subagent's `done` channel; when
// it fires, cost is rolled up to the parent session and the final response
// content is injected as a synthetic Assistant(ToolCall name="task") +
// Tool(ToolResult) pair via task.EnqueueTaskCompletion.
func (b *agentTool) runAsync(
	ctx context.Context,
	call tools.ToolCall,
	params TaskParams,
	sessionID string,
	subagentType string,
	subagentInfo agentregistry.AgentInfo,
	taskSession session.Session,
	isResumed bool,
	a Service,
	prompt string,
) (tools.ToolResponse, error) {
	reg := task.GlobalRegistry()
	if reg == nil {
		return tools.NewTextErrorResponse("async tasks not available: task registry not initialized"), nil
	}

	release, acquired := tools.AcquireFlowTask(ctx)
	if !acquired {
		return tools.NewTextErrorResponse(fmt.Sprintf("Parallel subagent limit reached (%d); wait for a running task to finish.", tools.FlowTaskLimit(ctx))), nil
	}
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	taskID := task.NewTaskID(task.KindTask)
	outputPath, outputFile, err := reg.PrepareOutputFile(taskID)
	if err != nil {
		return tools.ToolResponse{}, fmt.Errorf("async task: prepare output file: %w", err)
	}

	// Run the subagent against a context detached from the parent's
	// per-turn ctx so the parent's turn ending does not cancel the
	// subagent. The base is the step-scoped ctx when the caller installed
	// one (flow steps — bounded by Step.Timeout / the env default, and
	// cancelled when the step completes), else context.Background()
	// (interactive callers — unchanged). We retain a cancel function so
	// taskstop can kill it. Re-installing the step-scope value on runCtx
	// lets nested async spawns inherit the same step bound.
	runCtx, cancel := context.WithCancel(subagentBaseContext(ctx))
	if stepScope := tools.StepScopedContext(ctx); stepScope != nil {
		runCtx = context.WithValue(runCtx, tools.StepScopedContextKey, stepScope)
	}
	// The detached base drops the parent turn's values; carry the requester
	// across so the subagent's traces stay attributed to the same person.
	runCtx = tools.InheritFlowLimits(runCtx, ctx)
	runCtx = tools.WithRequester(runCtx, tools.RequesterFromContext(ctx))
	// Likewise the bridge peer, so the subagent's MCP calls carry the same
	// peer header as the turn that spawned it.
	if peer, ok := tools.PeerFromContext(ctx); ok {
		runCtx = tools.WithPeer(runCtx, peer)
	}
	runCtx = tools.WithPeerAuthor(runCtx, tools.PeerAuthorFromContext(ctx))
	// And the job args, so its MCP calls stamp the same flowArgHeaders.
	jobArgs, _ := tools.JobArgsFromContext(ctx)
	runCtx = tools.WithJobArgs(runCtx, jobArgs)
	runCtx = inheritStepToolShaping(runCtx, ctx)
	// The run and its roll-up (in waitAsyncAndNotify) hold the task's
	// ledger claim; every return before the hand-off releases it.
	baseline, err := b.beginTaskRun(ctx, taskSession, isResumed)
	if err != nil {
		cancel()
		_ = outputFile.Close()
		_ = os.Remove(outputPath)
		return tools.ToolResponse{}, fmt.Errorf("async task: start subagent: %w", err)
	}
	// Inherit the caller's NonInteractive marker from the PARENT turn ctx
	// (runCtx is detached and carries no values) — see subagentRunOptions.
	done, err := a.RunWith(runCtx, taskSession.ID, prompt, tools.FlowTaskTurns(ctx), subagentRunOptions(ctx))
	if err != nil {
		activeTaskRuns.Delete(taskSession.ID)
		cancel()
		_ = outputFile.Close()
		_ = os.Remove(outputPath)
		return tools.ToolResponse{}, fmt.Errorf("async task: start subagent: %w", err)
	}

	tk := &task.Task{
		WriteGuard:            db.WriteGuardFromContext(ctx),
		ID:                    taskID,
		SessionID:             sessionID,
		ParentSessionID:       tools.ParentSessionIDFromContext(ctx),
		AgentSessionID:        taskSession.ID,
		Kind:                  task.KindTask,
		OutputPath:            outputPath,
		OriginatingToolCallID: call.ID,
		OriginatingToolName:   TaskToolName,
		Description:           params.TaskTitle,
		FlowOwned:             tools.StepScopedContext(ctx) != nil,
		Requester:             tools.RequesterFromContext(ctx),
		JobArgs:               jobArgs,
		Cancel:                cancel,
	}
	if err := reg.Register(tk); err != nil {
		// The run already started; cancel it and roll up whatever it spent
		// once it stops, so the claim is released only after its delta.
		cancel()
		handedOff = true
		go func() {
			defer release()
			defer logging.RecoverPanic("agent.runAsync.unregistered", nil)
			b.finishAsyncTaskRun(done, sessionID, taskSession.ID, baseline)
		}()
		_ = outputFile.Close()
		_ = os.Remove(outputPath)
		return tools.ToolResponse{}, fmt.Errorf("async task: register task: %w", err)
	}

	// Abort can cancel the spawning turn between RunWith and Register,
	// before its kill pass could see this task. Finish the handoff so
	// output, cost and the slot are still finalized by the waiter.
	if !tk.FlowOwned && ctx.Err() != nil {
		tk.SuppressResume.Store(true)
		_ = reg.Kill(taskID)
	}

	syntheticInput := call.Input
	handedOff = true
	go func() {
		defer release()
		b.waitAsyncAndNotify(done, outputFile, outputPath, sessionID, call.ID, taskID, taskSession.ID, syntheticInput, baseline)
	}()

	agentName := subagentType
	if subagentInfo.Name != "" {
		agentName = subagentInfo.Name
	}
	body := fmt.Sprintf(
		"Async subagent task started.\ntask_id: %s\ntask_session_id: %s\nsubagent: %s\noutput_file: %s\ntitle: %s\nresumed: %t\n\nThe subagent is running in the background. A synthetic tool result with its final response will arrive automatically when it completes — do NOT poll and do NOT sleep while waiting. In a non-interactive (flow) step the runtime holds the turn open until the subagent reaches a terminal state, so sleeping cannot observe progress sooner. The output_file receives the final response only AFTER completion (it is not a progress log). To continue this subagent later, call the task tool again with the same task_id to reattach to its session. Use `tasklist` for a one-shot inventory query and `taskstop` to cancel.",
		taskID, taskSession.ID, agentName, outputPath, params.TaskTitle, isResumed,
	)

	// Metadata mirrors the synchronous path so downstream consumers
	// (TUI, transcript exporter) see the same shape.
	return tools.WithResponseMetadata(
		tools.NewTextResponse(body),
		TaskResponseMetadata{
			TaskID:       taskSession.ID,
			SubagentType: subagentType,
			SubagentName: agentName,
			IsResumed:    isResumed,
		}), nil
}

// Release the run slot before publishing the completion. Its recipient can
// immediately resume the same task.
func (b *agentTool) finishAsyncTaskRun(done <-chan AgentEvent, parentID, taskID string, baseline float64) AgentEvent {
	defer activeTaskRuns.Delete(taskID)
	result := completedTaskRun(done)
	b.rollUpSubagentCost(context.Background(), parentID, taskID, baseline)
	return result
}

func (b *agentTool) waitAsyncAndNotify(
	done <-chan AgentEvent,
	outputFile *os.File,
	outputPath, sessionID, callID, taskID, taskSessionID, syntheticInput string,
	baseline float64,
) {
	defer logging.RecoverPanic("agent.runAsync.wait", nil)
	result := b.finishAsyncTaskRun(done, sessionID, taskSessionID, baseline)

	var content string
	status := task.StatusCompleted
	if result.Error != nil {
		content = fmt.Sprintf("Async task error: %s", result.Error)
		status = task.StatusFailed
	} else {
		var isStructOutput bool
		content, isStructOutput = buildTaskResponseContent(result, taskSessionID)
		_ = isStructOutput
	}

	// If taskstop was used, the registry state was set to Killed before
	// the context cancellation reached us. Honor that by overriding status.
	if reg := task.GlobalRegistry(); reg != nil {
		if existing, ok := reg.Get(taskID); ok && existing.State() == task.StateKilled {
			status = task.StatusKilled
			if content == "" {
				content = "Async task killed by taskstop"
			}
		}
	}

	// Persist the final response to the output file so a Read tool call on
	// the path returns the same content (background-tasks spec requires
	// the file to be the canonical record).
	if _, err := outputFile.WriteString(content); err != nil {
		logging.Warn("async task: write output file", "task_id", taskID, "err", err)
	}
	_ = outputFile.Sync()
	_ = outputFile.Close()

	if err := task.EnqueueTaskCompletion(context.Background(), task.CompletionInput{
		SessionID:             sessionID,
		OriginatingToolCallID: callID,
		OriginatingToolName:   TaskToolName,
		TaskID:                taskID,
		Kind:                  task.KindTask,
		Status:                status,
		Input:                 syntheticInput,
		Content:               content,
		SuppressIfNotified:    true,
	}); err != nil {
		logging.Warn("async task: enqueue completion failed", "task_id", taskID, "err", err)
	}
}

// inheritStepToolShaping copies the step's denyTools and listing scope from
// the spawning turn's ctx onto the detached async run ctx, so the dispatch
// guard holds for the subagent and anything it spawns is built with the same
// tool set and listings (the subagent's own tool set was built from ctx).
func inheritStepToolShaping(runCtx, ctx context.Context) context.Context {
	runCtx = tools.WithDeniedTools(runCtx, tools.DeniedTools(ctx))
	return tools.WithListingScope(runCtx, tools.ListingScopeFrom(ctx))
}
