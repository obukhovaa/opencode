package agent

import (
	"context"
	"sync"

	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
)

func (a *agent) dispatchCompositionChild(ctx context.Context, sessionID string, call tools.ToolCall, tracker *callTracker, accounting *sync.Mutex) tools.CompositionChildOutcome {
	if err := ctx.Err(); err != nil {
		return tools.CompositionChildOutcome{FailureCode: "cancelled", ControlErr: err}
	}
	if err := tools.CheckFlowOwnership(ctx); err != nil {
		return tools.CompositionChildOutcome{FailureCode: "ownership_lost", ControlErr: err}
	}
	tool, err := a.compositionChildTool(ctx, call.Name)
	if err != nil {
		return tools.CompositionChildOutcome{FailureCode: "ineligible_tool"}
	}
	// A targeted shape probe is a different observation from reading values.
	// Keep one bounded probe streak per tool, independent of selector names;
	// probes must also respect a block already established by ordinary reads.
	trackerName := call.Name
	if tools.IsComposeShapeProbe(ctx) {
		trackerName += "\x00shape"
	}
	accounting.Lock()
	blocked := tracker.Blocked(call.Name, call.Input) || (trackerName != call.Name && tracker.Blocked(trackerName, call.Input))
	accounting.Unlock()
	if blocked {
		return tools.CompositionChildOutcome{FailureCode: "loop_detected"}
	}
	out := a.dispatchTool(ctx, ctx, sessionID, tool, call, true)
	if out.Executed && ctx.Err() == nil {
		accounting.Lock()
		repeated := tracker.Track(trackerName, call.Input, message.ToolResult{Type: message.ToolResultType(out.Response.Type),
			Content: appendHookContext(out.Response.Content, out.HookContext), IsError: out.Response.IsError})
		accounting.Unlock()
		if repeated {
			out.FailureCode = "loop_detected"
			out.Response = tools.NewTextErrorResponse("Repeated child call detected")
		}
	}
	return out
}
