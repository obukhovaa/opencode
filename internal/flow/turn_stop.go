package flow

import (
	"context"
	"errors"
	"time"

	"github.com/opencode-ai/opencode/internal/inbox"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/message"
)

const (
	resumeBusyRetries = 20
	resumeBusyBackoff = 50 * time.Millisecond
)

// runStepTurns runs one attempt of a step: a RunWith on the step's session
// under the step-scoped ctx, and returns its terminal event.
//
// A turn the person stopped (the run ended with agent.ErrTurnStopped as its
// cause) on an interactive step is not an outcome of the attempt. The agent
// is waiting for the person, so the step waits on the session's inbox for
// their next message and runs again on the same session; that run drains the
// inbox at its start like any run with pending input. Nothing of the stopped
// turn is kept: its terminal event, prose included, is dropped. Every other
// ending is returned as it is, and so is a stop whose step has been
// cancelled or timed out meanwhile — the cause arrives with the cancellation
// itself, so a flow cancel, a shutdown or a job cancel is never read as a
// stop.
func (s *service) runStepTurns(ctx context.Context, step Step, agentSvc agentpkg.Service, sessionID, prompt string, runOpts agentpkg.RunOptions, onRetryStarted func(), attachments ...message.Attachment) (agentpkg.AgentEvent, error) {
	resumed := false
	for {
		stepScopedCtx, cancelStep := stepCtx(ctx, step)
		// Install the step-scoped ctx as a value so the async task
		// spawn path (agent-tool-async.go) can derive detached
		// subagent contexts from it: a subagent then survives any
		// single turn ending but is cancelled when the step deadline
		// elapses or the step completes (cancelStep below) — instead
		// of running unbounded on context.Background(). See openspec
		// flow-runtime-resume "step-scoped context" requirement.
		runCtx := context.WithValue(stepScopedCtx, tools.StepScopedContextKey, stepScopedCtx)
		// A re-prompt or a resume can beat the previous turn's slot release.
		// Keep the initial attempt's immediate busy error and the re-prompt's
		// existing six-attempt budget.
		retries := 0
		if resumed {
			retries = resumeBusyRetries
		} else if onRetryStarted != nil {
			retries = 5
		}
		done, runErr := agentSvc.RunWith(runCtx, sessionID, prompt, step.MaxTurns, runOpts, attachments...)
		for ; retries > 0 && errors.Is(runErr, agentpkg.ErrSessionBusy); retries-- {
			select {
			case <-runCtx.Done():
				cancelStep()
				return agentpkg.AgentEvent{}, runCtx.Err()
			case <-time.After(resumeBusyBackoff):
			}
			done, runErr = agentSvc.RunWith(runCtx, sessionID, prompt, step.MaxTurns, runOpts, attachments...)
		}
		if runErr != nil {
			cancelStep()
			return agentpkg.AgentEvent{}, runErr
		}
		if !resumed && onRetryStarted != nil {
			onRetryStarted()
		}
		result := <-done
		cancelStep()
		if !step.Interactive || !result.TurnStopped() {
			return result, nil
		}
		logging.Info("Interactive step's turn stopped by the person; waiting for their next message",
			"step", step.ID, "session", sessionID)
		if !waitForSessionInput(ctx, sessionID) || ctx.Err() != nil {
			return agentpkg.AgentEvent{
				Type:  agentpkg.AgentEventTypeError,
				Error: agentpkg.ErrRequestCancelled,
				Cause: context.Cause(ctx),
			}, nil
		}
		// The next run starts from the inbox alone: the original prompt
		// was answered, or stopped, by the earlier turns.
		prompt = ""
		attachments = nil
		runOpts.DeliveryMessageID = ""
		runOpts.InputStored = nil
		resumed = true
	}
}

// waitForSessionInput blocks until input is queued in the session's inbox and
// reports true, or reports false once ctx ends first.
func waitForSessionInput(ctx context.Context, sessionID string) bool {
	box := inbox.Default()
	for {
		changed := box.Watch(sessionID)
		if box.Len(sessionID) > 0 {
			return true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}
