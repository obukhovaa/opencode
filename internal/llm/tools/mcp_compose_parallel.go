package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"sync"

	"github.com/opencode-ai/opencode/internal/permission"
)

const composeParallelLimit = 3

func composeGroupEnd(plan composePlan, start int) int {
	end := start + 1
	if !plan.Parallel || len(plan.Steps[start].Bindings) > 0 {
		return end
	}
	for end < len(plan.Steps) && end-start < composeParallelLimit {
		next := plan.Steps[end]
		if len(next.Bindings) > 0 || containsComposeRequest(plan.Steps[start:end], next) {
			break
		}
		end++
	}
	return end
}

func containsComposeRequest(group []composeStep, next composeStep) bool {
	for _, step := range group {
		if step.Tool == next.Tool && reflect.DeepEqual(step.Arguments, next.Arguments) {
			return true
		}
	}
	return false
}

func composeChildCall(parentID string, step composeStep, projections map[string]any) (ToolCall, error) {
	for _, binding := range step.Bindings {
		source, _ := composePointer(binding.Pointer)
		value, err := composeLookup(projections[binding.Step], source)
		if err != nil {
			return ToolCall{}, err
		}
		target, _ := composePointer(binding.Target)
		if err := composeBind(step.Arguments, target, value); err != nil {
			return ToolCall{}, err
		}
	}
	input, err := json.Marshal(step.Arguments)
	if err != nil {
		return ToolCall{}, err
	}
	digest := sha256.Sum256([]byte(parentID + "\x00" + step.ID))
	return ToolCall{ID: "compose_" + hex.EncodeToString(digest[:]), Name: step.Tool, Input: string(input)}, nil
}

type composePendingChild struct {
	done chan CompositionChildOutcome
	mu   sync.Mutex
	hook string
}

type composeShapeProbeKey struct{}

// IsComposeShapeProbe identifies structural inspection to the child repetition tracker.
func IsComposeShapeProbe(ctx context.Context) bool {
	probe, _ := ctx.Value(composeShapeProbeKey{}).(bool)
	return probe
}

func dispatchComposeGroup(ctx context.Context, runtime CompositionRuntime, calls []ToolCall, steps []composeStep) ([]*composePendingChild, context.CancelFunc) {
	groupCtx, cancel := context.WithCancel(ctx)
	groupCtx, done := permission.WithWaitGroup(groupCtx, len(calls))
	children := make([]*composePendingChild, 0, len(calls))
	for i, call := range calls {
		child := &composePendingChild{done: make(chan CompositionChildOutcome, 1)}
		childCtx := context.WithValue(groupCtx, permission.HookAllowKey, false)
		if steps[i].Select.Shape != nil {
			childCtx = context.WithValue(childCtx, composeShapeProbeKey{}, true)
		}
		childCtx = WithCompositionHookContextObserver(childCtx, func(hook string) {
			child.mu.Lock()
			defer child.mu.Unlock()
			child.hook = hook
		})
		children = append(children, child)
		go func() {
			outcome := runtime.Dispatch(childCtx, call)
			done()
			child.done <- outcome
			if outcome.ControlErr != nil {
				cancel()
			}
		}()
	}
	return children, cancel
}

func (p *composePendingChild) hookContext() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hook
}
