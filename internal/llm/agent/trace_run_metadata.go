package agent

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/langfuse"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/session"
)

// Run-level trace metadata keys (GENAI-499), written bare and namespaced
// like every other custom key, so a run can be measured from the trace
// alone without fetching its observations.
const (
	traceKeyMaxTurns     = "max_turns"
	traceKeyTurnsUsed    = "turns_used"
	traceKeyFinishReason = "finish_reason"
)

// traceFinishTurnsExhausted is the finish_reason of a run that ran out of its
// turn budget. It has no message.FinishReason counterpart: the forced wrap-up
// turn itself finishes with end_turn (or a struct_output tool call).
const traceFinishTurnsExhausted = "turns_exhausted"

// traceFinishInterrupted is the finish_reason of a run cancelled while a tool
// waited for a person's input (CD-5615): a `question` open when the process
// shut down for a redeploy, or when the caller cancelled the run. Nothing
// failed. The person had already read the reply written before the question,
// and the run stopped before they answered it.
const traceFinishInterrupted = "interrupted"

// traceOutputInterrupted is the trace output of an interrupted run that wrote
// no reply text before the wait.
const traceOutputInterrupted = "[interrupted while waiting for the user's answer]"

type runTraceKey struct{}

// runTrace collects, during one run, the facts its trace needs that the
// event the run returns does not carry. An interrupted run returns a bare
// cancellation error: the reply the person read and the wait it was cut off
// in are known only to the loop and the tool dispatch.
type runTrace struct {
	mu              sync.Mutex
	lastText        string
	waitInterrupted bool
}

// withRunTrace installs a fresh runTrace on ctx. Each run installs its own,
// so a subagent's run never writes to its caller's.
func withRunTrace(ctx context.Context) (context.Context, *runTrace) {
	rt := &runTrace{}
	return context.WithValue(ctx, runTraceKey{}, rt), rt
}

// runTraceFrom returns the runTrace of the run that owns ctx, or nil. Its
// methods are nil-safe, so callers outside a run need no check.
func runTraceFrom(ctx context.Context) *runTrace {
	rt, _ := ctx.Value(runTraceKey{}).(*runTrace)
	return rt
}

// noteAssistantText records the text of an assistant message the run
// finished streaming. Blank text keeps the previous one: a message that only
// calls a tool does not erase the reply the person read before it.
func (rt *runTrace) noteAssistantText(text string) {
	if rt == nil || strings.TrimSpace(text) == "" {
		return
	}
	rt.mu.Lock()
	rt.lastText = text
	rt.mu.Unlock()
}

// noteWaitInterrupted records that a tool waiting for a person's input was
// cut off by the run's cancellation.
func (rt *runTrace) noteWaitInterrupted() {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.waitInterrupted = true
	rt.mu.Unlock()
}

func (rt *runTrace) snapshot() (lastText string, waitInterrupted bool) {
	if rt == nil {
		return "", false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.lastText, rt.waitInterrupted
}

// startRunTrace creates the turn's Langfuse trace and stamps the turn budget
// on it. The budget is known up front, so it is stamped whatever path the run
// ends on. Like every attribute of the root span it reaches Langfuse when the
// span ends: a process killed mid-run exports none of them.
func (a *agent) startRunTrace(ctx context.Context, sess session.Session, input any, maxTurns int) context.Context {
	ctx = a.createLangfuseTrace(ctx, sess, input)
	stampTraceMetadata(ctx, map[string]any{traceKeyMaxTurns: maxTurns})
	return ctx
}

// stampTraceMetadata adds metadata to the trace on ctx after it started,
// under the configured telemetry.metadataNamespace. Unlike the trace output
// it is not gated by telemetry.generations: these are counters, not content.
// A subagent's values go on its own observation, never its parent's trace
// (see langfuse.SetTraceMetadata).
func stampTraceMetadata(ctx context.Context, metadata map[string]any) {
	if lf := langfuse.Get(); lf == nil || !lf.Enabled() {
		return
	}
	if cfg := config.Get(); cfg != nil && cfg.Telemetry != nil && cfg.Telemetry.MetadataNamespace != "" {
		metadata = langfuse.NamespaceMetadata(metadata, cfg.Telemetry.MetadataNamespace)
	}
	langfuse.SetTraceMetadata(ctx, metadata)
}

// traceFinishReason classifies how a RunWith call ended, from the event it
// returned, runErr, the run context's error at that moment, and
// waitInterrupted, whether the run's cancellation cut off a tool waiting for a
// person's input. A run that would read canceled reads interrupted when
// waitInterrupted is set. Otherwise, in order:
//
//   - an error event: canceled for a cancellation, error for anything else
//     (a step deadline included);
//   - turns_exhausted when a turn-budget gate ended the run, even if its
//     forced wrap-up call then failed or was cancelled;
//   - a cancelled or expired run context: canceled, or error for a deadline.
//     A run cut short this way can still return a result with no error: a
//     non-interactive run whose wait on background tasks is interrupted
//     returns its last natural result, and a tool call interrupted mid-run
//     finishes its message as canceled whatever stopped it;
//   - the final message's permission_denied, canceled or error;
//   - max_tokens when the final model call stopped on the output-token
//     limit. The loop does not continue a truncated reply, so this is the
//     run's last word; a truncated reply the run re-entered past (a
//     non-interactive wait on background tasks) does not count;
//   - end_turn for every other finish (a text reply, an accepted
//     struct_output).
func traceFinishReason(ev AgentEvent, runErr error, waitInterrupted bool) string {
	reason := baseFinishReason(ev, runErr)
	if waitInterrupted && reason == string(message.FinishReasonCanceled) {
		return traceFinishInterrupted
	}
	return reason
}

func baseFinishReason(ev AgentEvent, runErr error) string {
	if ev.Error != nil {
		return errorFinishReason(ev.Error)
	}
	if ev.TurnsExhausted {
		return traceFinishTurnsExhausted
	}
	if runErr != nil {
		return errorFinishReason(runErr)
	}
	switch reason := ev.Message.FinishReason(); reason {
	case message.FinishReasonPermissionDenied, message.FinishReasonCanceled, message.FinishReasonError,
		message.FinishReasonMaxTokens:
		return string(reason)
	}
	return string(message.FinishReasonEndTurn)
}

// traceRunOutput is the trace output of a run that ended with finishReason.
// An interrupted run returns a bare cancellation error, which would read as
// "error: context canceled", the agent's only reply. Its output is instead
// the last reply text the run wrote, which the person had already read.
func traceRunOutput(ev AgentEvent, finishReason, lastText string) any {
	if finishReason != traceFinishInterrupted {
		return traceOutputFromEvent(ev)
	}
	if lastText == "" {
		return traceOutputInterrupted
	}
	return lastText
}

// errorFinishReason is canceled for a cancellation and error for any other
// error, a context deadline included.
func errorFinishReason(err error) string {
	if errors.Is(err, ErrRequestCancelled) || errors.Is(err, context.Canceled) {
		return string(message.FinishReasonCanceled)
	}
	return string(message.FinishReasonError)
}
