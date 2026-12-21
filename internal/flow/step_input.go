package flow

import (
	"context"
	"sync/atomic"

	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
)

type stepEntryKey struct{}
type stepDeliveryKey struct{}

// StepEntry identifies the execution whose args BeforeStep is about to persist.
type StepEntry struct {
	SessionID string
	Iteration int
}

func StepEntryFromContext(ctx context.Context) StepEntry {
	entry, _ := ctx.Value(stepEntryKey{}).(StepEntry)
	return entry
}

type StepDelivery struct {
	Attachments []message.Attachment
	MessageID   string
	InputStored func()
}

// WithStepDelivery carries bytes only in memory; the frozen inbox IDs live in args.
func WithStepDelivery(ctx context.Context, delivery StepDelivery) context.Context {
	return context.WithValue(ctx, stepDeliveryKey{}, delivery)
}
func stepDeliveryFromContext(ctx context.Context) StepDelivery {
	delivery, _ := ctx.Value(stepDeliveryKey{}).(StepDelivery)
	return delivery
}

// A failed attempt before message storage must retain its files. Once stored,
// later attempts send their own prompt without repeating the delivery.
type stepInputAttempts struct {
	delivery StepDelivery
	stored   atomic.Bool
}

func (a *stepInputAttempts) prepare(opts *agentpkg.RunOptions) []message.Attachment {
	if a.stored.Load() {
		return nil
	}
	opts.DeliveryMessageID = a.delivery.MessageID
	opts.InputStored = func() {
		a.stored.Store(true)
		if a.delivery.InputStored != nil {
			a.delivery.InputStored()
		}
	}
	return a.delivery.Attachments
}
