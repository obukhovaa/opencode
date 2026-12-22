package langfuse

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type contextKey string

const rootSpanKey contextKey = "langfuse_root_span"

// A nested run has its own span and observation metadata, but shares
// attribution with the enclosing trace. The attribute slice is immutable once
// the context is published, so concurrent observations can reuse it.
type rootSpan struct {
	span             trace.Span
	isChild          bool
	observationAttrs []attribute.KeyValue
}

func rootFromContext(ctx context.Context) rootSpan {
	root, _ := ctx.Value(rootSpanKey).(rootSpan)
	return root
}

// metadataPrefix is the attribute prefix for a trace's own metadata: trace
// metadata on a root, observation metadata on a child trace (a subagent),
// whose trace-level keys would overwrite the parent trace's.
func metadataPrefix(isChild bool) string {
	if isChild {
		return "langfuse.observation.metadata."
	}
	return "langfuse.trace.metadata."
}

// SetTraceOutput records the final output of the trace held in context.
// On a root trace it sets the trace-level output; on a child trace
// (subagent) it sets the observation output so the parent trace's own
// output is not overwritten. No-op when context has no trace.
func SetTraceOutput(ctx context.Context, output any) {
	v := rootFromContext(ctx)
	if v.span == nil {
		return
	}
	key := "langfuse.trace.output"
	if v.isChild {
		key = "langfuse.observation.output"
	}
	v.span.SetAttributes(
		attribute.String(key, payload(output, maxGenIOSize)),
	)
}

// SetTraceMetadata records metadata on the trace held in context after it
// started, for run facts known only later (turns used, finish reason). On a
// root trace it sets trace-level metadata; on a child trace (subagent) it
// sets the observation's metadata so the parent trace's own keys are not
// overwritten. Keys are written as given — namespacing is the caller's.
// No-op when context has no trace.
func SetTraceMetadata(ctx context.Context, metadata map[string]any) {
	v := rootFromContext(ctx)
	if v.span == nil || len(metadata) == 0 {
		return
	}
	prefix := metadataPrefix(v.isChild)
	attrs := make([]attribute.KeyValue, 0, len(metadata))
	for k, val := range metadata {
		attrs = append(attrs, attribute.String(prefix+k, redactString(fmt.Sprint(val))))
	}
	v.span.SetAttributes(attrs...)
}

// SetTraceInput updates the current run's input without overwriting its parent's
// trace. It uses the same redaction and size limit as initial trace input.
func SetTraceInput(ctx context.Context, input any) {
	v := rootFromContext(ctx)
	if v.span == nil {
		return
	}
	key := "langfuse.trace.input"
	if v.isChild {
		key = "langfuse.observation.input"
	}
	v.span.SetAttributes(attribute.String(key, payload(input, maxGenIOSize)))
}
