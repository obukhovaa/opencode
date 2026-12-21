package langfuse

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/version"
)

const (
	defaultBaseURL = "https://cloud.langfuse.com"
	tracerName     = "opencode"

	// environmentEnvVar is the variable Langfuse's own SDKs read for the
	// trace environment. It is the fallback when the configured
	// environment is empty, the way LANGFUSE_BASE_URL is for baseURL.
	environmentEnvVar = "LANGFUSE_TRACING_ENVIRONMENT"
	// maxEnvironmentLen is Langfuse's length limit for an environment name.
	maxEnvironmentLen = 40
)

// Client wraps an OpenTelemetry TracerProvider configured to export
// spans to Langfuse via the OTLP HTTP endpoint.
type Client struct {
	tracer   trace.Tracer
	provider *sdktrace.TracerProvider
	enabled  bool
}

// New creates a new Langfuse client backed by the OTEL OTLP HTTP exporter.
// Keys, baseURL and environment are resolved from the provided values,
// falling back to environment variables. environment is the trace
// environment every exported span is filed under (see newResource); an
// invalid value is dropped with a warning and never disables the client.
func New(publicKey, secretKey, baseURL, environment string) *Client {
	pk := resolveKey(publicKey, "LANGFUSE_PUBLIC_KEY")
	sk := resolveKey(secretKey, "LANGFUSE_SECRET_KEY")
	if pk == "" || sk == "" {
		return &Client{enabled: false}
	}

	bu := resolveKey(baseURL, "LANGFUSE_BASE_URL")
	if bu == "" {
		bu = defaultBaseURL
	}
	bu = strings.TrimRight(bu, "/")

	authStr := base64.StdEncoding.EncodeToString([]byte(pk + ":" + sk))

	exporter, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(bu+"/api/public/otel/v1/traces"),
		otlptracehttp.WithHeaders(map[string]string{
			"Authorization":                "Basic " + authStr,
			"x-langfuse-ingestion-version": "4",
		}),
		// Spans carrying captured prompts/completions (telemetry.generations)
		// are large and highly compressible text; without this a batch can
		// exceed the ingestion endpoint's body limit and be dropped whole.
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
	)
	if err != nil {
		logging.Warn("langfuse: failed to create OTEL exporter", "error", err)
		return &Client{enabled: false}
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Second)),
		sdktrace.WithResource(newResource(environment)),
	)

	return &Client{
		tracer:   tp.Tracer(tracerName),
		provider: tp,
		enabled:  true,
	}
}

// newResource builds the OTel resource every exported span carries:
// service.name, service.version and, when set and valid, the trace
// environment.
//
// environment is the configured value, resolved like the credentials: it
// supports "env:VAR_NAME" and falls back to LANGFUSE_TRACING_ENVIRONMENT.
// Empty after resolution adds no environment attribute. An invalid value is
// logged and dropped the same way; tracing stays on.
//
// This is not the whole exported resource: sdktrace.WithResource merges
// OTEL_RESOURCE_ATTRIBUTES (and OTEL_SERVICE_NAME) underneath it, with the
// keys built here winning. So when the environment is unset or dropped, an
// environment set in OTEL_RESOURCE_ATTRIBUTES is still exported, and it is
// not validated here. With neither, Langfuse uses its "default" environment.
//
// A valid value is written under two keys. Langfuse reads either one
// (https://langfuse.com/docs/observability/features/environments):
// langfuse.environment is its own key, deployment.environment.name is the
// current OTel semantic-convention key that other OTLP consumers read. The
// deprecated deployment.environment key (the name in the semconv version
// imported here) is not set.
func newResource(environment string) *resource.Resource {
	attrs := []attribute.KeyValue{
		semconv.ServiceName(tracerName),
		semconv.ServiceVersion(version.Version),
	}
	if env := resolveKey(environment, environmentEnvVar); env != "" {
		if err := validateEnvironment(env); err != nil {
			logging.Warn("langfuse: dropping invalid trace environment; tracing stays enabled",
				"environment", env, "reason", err)
		} else {
			attrs = append(attrs,
				attribute.String("langfuse.environment", env),
				attribute.String("deployment.environment.name", env),
			)
		}
	}
	res, _ := resource.New(context.Background(), resource.WithAttributes(attrs...))
	return res
}

// validateEnvironment applies Langfuse's rule for an environment name, as
// stated at https://langfuse.com/docs/observability/features/environments:
// the name "follows this regex pattern: ^(?!langfuse)[a-z0-9-_]+$" and is
// "at most 40 characters". That is lowercase letters, digits, '-' and '_'
// only, and no "langfuse" prefix. Go's regexp has no lookahead, so the
// prefix is checked on its own. This is the one place the rule lives;
// config only carries the string.
func validateEnvironment(env string) error {
	if strings.Contains(env, "$") {
		// Deployments may fill "$VAR" placeholders in the config file from
		// their own environment before opencode reads it. A "$" that is
		// still here means that substitution did not happen.
		return errors.New("contains '$' and looks like an unexpanded placeholder; only lowercase letters, digits, '-' and '_' are allowed")
	}
	for _, r := range env {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return fmt.Errorf("contains %q; only lowercase letters, digits, '-' and '_' are allowed", r)
		}
	}
	// Every allowed character is one byte, so len counts characters here.
	if len(env) > maxEnvironmentLen {
		return fmt.Errorf("is %d characters long; at most %d are allowed", len(env), maxEnvironmentLen)
	}
	if strings.HasPrefix(env, "langfuse") {
		return errors.New(`starts with "langfuse", a prefix Langfuse reserves`)
	}
	return nil
}

// Enabled returns true if the client has valid credentials and a working exporter.
func (c *Client) Enabled() bool {
	return c != nil && c.enabled
}

// Shutdown flushes all pending spans and stops the exporter.
// Blocks until complete or timeout. Safe to call on a nil/disabled client.
func (c *Client) Shutdown() {
	if c == nil || c.provider == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.provider.Shutdown(ctx); err != nil {
		logging.Warn("langfuse: shutdown error", "error", err)
	}
}

// Langfuse v4 aggregates by the attributes on each observation. Capture
// the identity once per trace, independently of input/output logging.
func traceIdentity(params TraceParams) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	if params.SessionID != "" {
		attrs = append(attrs, attribute.String("langfuse.session.id", params.SessionID))
	}
	if params.UserID != "" {
		attrs = append(attrs, attribute.String("langfuse.user.id", params.UserID))
	}
	if len(params.Tags) > 0 {
		attrs = append(attrs, attribute.StringSlice("langfuse.trace.tags", params.Tags))
	}
	if params.Release != "" {
		attrs = append(attrs, attribute.String("langfuse.release", params.Release))
	}
	return attrs
}

// Only forward attribution metadata. Flow arguments can contain arbitrary
// payloads, and run outcomes or token counts belong to their original span.
func isAttributionKey(key string) bool {
	switch key {
	case "requester", "team", "flow_id", "flow_step_id", "flow_step_iteration":
		return true
	}
	return false
}

// TraceStart begins a root span representing a Langfuse trace.
// The returned context carries the root span for child span creation.
// Call TraceEnd (or EndTrace) when the agent turn completes.
func (c *Client) TraceStart(ctx context.Context, params TraceParams) context.Context {
	if !c.Enabled() {
		return ctx
	}

	// A child trace is a subagent run nested in a trace this process started,
	// so ctx carries that trace's root span. A child session run on a
	// detached ctx (an async subagent, an auto-resumed subagent session, its
	// title generation) has no parent trace to nest in or write over: OTel
	// starts a new trace for it, and it is that trace's root.
	root := rootFromContext(ctx)
	isChild := params.IsChild && root.span != nil
	if !isChild {
		root = rootSpan{identity: traceIdentity(params)}
		root.observationAttrs = root.identity
	}
	root.isChild = isChild

	var attrs []attribute.KeyValue
	if isChild {
		// Child spans (subagents) are observations within the parent trace.
		// Do NOT set langfuse.trace.name — it would overwrite the parent trace's name.
		attrs = []attribute.KeyValue{
			attribute.String("langfuse.observation.type", "span"),
		}
	} else {
		// Root spans define a new Langfuse trace.
		attrs = []attribute.KeyValue{
			attribute.String("langfuse.trace.name", params.Name),
		}
	}
	attrs = append(attrs, root.identity...)
	// A child's metadata (its agent_id, session_id, model_id,
	// parent_session_id, requester, ...) describes the subagent run, not the
	// trace: written at trace level it would overwrite the parent's keys.
	metaPrefix := metadataPrefix(isChild)
	if params.MetadataNamespace != "" {
		metaPrefix += params.MetadataNamespace + "."
	}
	for k, v := range params.Metadata {
		kv := attribute.String(metaPrefix+k, redactString(fmt.Sprint(v)))
		attrs = append(attrs, kv)
		if !isChild && isAttributionKey(k) {
			root.observationAttrs = append(root.observationAttrs, kv)
		}
	}
	if params.Input != nil {
		// On a child trace the trace-level input belongs to the parent;
		// record the input as this observation's input instead.
		inputKey := "langfuse.trace.input"
		if isChild {
			inputKey = "langfuse.observation.input"
		}
		attrs = append(attrs, attribute.String(inputKey, payload(params.Input, maxGenIOSize)))
	}

	opts := []trace.SpanStartOption{trace.WithAttributes(attrs...)}
	if !isChild {
		opts = append(opts, trace.WithNewRoot())
	}
	ctx, root.span = c.tracer.Start(ctx, params.Name, opts...)
	return context.WithValue(ctx, rootSpanKey, root)
}

// TraceEnd ends the root trace span stored in context.
// No-op if context has no root span.
func (c *Client) TraceEnd(ctx context.Context) {
	if span := rootFromContext(ctx).span; span != nil {
		span.End()
	}
}

// An explicit tool parent wins for both span ancestry and attribution.
// Keep usage, cost and content on the observation that produced them.
func (c *Client) startObservation(ctx context.Context, name string, parent *Span, attrs []attribute.KeyValue) *Span {
	root := rootFromContext(ctx)
	ancestor, attribution := root.span, root.observationAttrs
	if parent != nil {
		ancestor, attribution = parent.span, parent.attribution
	}
	if ancestor != nil {
		ctx = trace.ContextWithSpan(ctx, ancestor)
	}
	_, span := c.tracer.Start(ctx, name, trace.WithAttributes(attribution...), trace.WithAttributes(attrs...))
	return &Span{span: span, attribution: attribution}
}

// GenerationStart begins a generation observation as a child of the root trace span.
// Returns a Span handle; call Span.End() when the LLM call completes.
func (c *Client) GenerationStart(ctx context.Context, params GenerationParams) *Span {
	if !c.Enabled() {
		return nil
	}

	attrs := []attribute.KeyValue{
		attribute.String("langfuse.observation.type", "generation"),
	}
	if params.Model != "" {
		attrs = append(attrs, attribute.String("langfuse.observation.model.name", params.Model))
		attrs = append(attrs, attribute.String("gen_ai.request.model", params.Model))
	}
	if params.Input != nil {
		attrs = append(attrs, attribute.String("langfuse.observation.input", payload(params.Input, maxGenIOSize)))
	}
	for k, v := range params.Metadata {
		attrs = append(attrs, attribute.String("langfuse.observation.metadata."+k, redactString(fmt.Sprint(v))))
	}

	return c.startObservation(ctx, params.Name, nil, attrs)
}

// ToolStart begins a tool call observation under an explicit parent or the root trace span.
// Returns a Span handle; call Span.End() when the tool execution completes.
func (c *Client) ToolStart(ctx context.Context, params ToolParams) *Span {
	if !c.Enabled() {
		return nil
	}

	attrs := []attribute.KeyValue{
		attribute.String("langfuse.observation.type", "tool"),
	}
	if params.Input != nil {
		attrs = append(attrs, attribute.String("langfuse.observation.input", payload(params.Input, maxIOSize)))
	}

	return c.startObservation(ctx, params.Name, params.Parent, attrs)
}

// BackgroundWaitStart records time spent waiting between model calls. It is a
// span, not a tool invocation: no tool watchdog or generation is kept running.
func (c *Client) BackgroundWaitStart(ctx context.Context, params BackgroundWaitParams) *Span {
	if !c.Enabled() {
		return nil
	}
	attrs := []attribute.KeyValue{
		attribute.String("langfuse.observation.type", "span"),
		attribute.String("langfuse.observation.metadata.session_id", redactString(params.SessionID)),
		attribute.String("langfuse.observation.metadata.trigger", params.Trigger),
		attribute.Int("langfuse.observation.metadata.pending_tasks", params.PendingTasks),
	}
	for _, kind := range []string{"task", "bash", "monitor"} {
		attrs = append(attrs, attribute.Int("langfuse.observation.metadata.pending_"+kind, params.PendingKinds[kind]))
	}
	return c.startObservation(ctx, "background_wait", nil, attrs)
}

// Nop returns a disabled client that discards all events.
func Nop() *Client {
	return &Client{enabled: false}
}

// --- Global singleton ---

var globalClient *Client

// Init creates the global Langfuse client. Should be called once at startup.
// Returns true if the client is enabled.
func Init(publicKey, secretKey, baseURL, environment string) bool {
	globalClient = New(publicKey, secretKey, baseURL, environment)
	return globalClient.Enabled()
}

// Get returns the global Langfuse client, or nil if not initialized.
func Get() *Client {
	return globalClient
}

// ShutdownGlobal shuts down the global client, flushing remaining spans.
func ShutdownGlobal() {
	if globalClient != nil {
		globalClient.Shutdown()
	}
}

// EndTrace is a convenience function that ends the root trace span in context.
// Safe to call even when Langfuse is not initialized or context has no span.
func EndTrace(ctx context.Context) {
	if span := rootFromContext(ctx).span; span != nil {
		span.End()
	}
}

// FormatGenerationName builds a generation name like "coder/claude-sonnet-4-6".
func FormatGenerationName(agentID, model string) string {
	return fmt.Sprintf("%s/%s", agentID, model)
}

// resolveKey resolves a config value: supports "env:VAR_NAME" syntax,
// falls back to the given environment variable, or returns the raw value.
func resolveKey(value, envFallback string) string {
	if value == "" {
		return os.Getenv(envFallback)
	}
	if after, ok := strings.CutPrefix(value, "env:"); ok {
		return os.Getenv(after)
	}
	return value
}
