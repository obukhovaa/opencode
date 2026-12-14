package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/question"
)

// tracedStreamingProvider streams scripted turns as a real provider does (the
// text arrives as a delta) and remembers the run's root trace span from the
// first model call.
type tracedStreamingProvider struct {
	streamingProvider
	once sync.Once
	span trace.Span
}

func (p *tracedStreamingProvider) StreamResponse(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) <-chan provider.ProviderEvent {
	p.once.Do(func() { p.span = trace.SpanFromContext(ctx) })
	return p.streamingProvider.StreamResponse(ctx, msgs, ts)
}

// answerThenCall is a Piano AI-shaped turn: the answer as reply text, then a
// tool call (a follow-up question, a lookup).
func answerThenCall(text string, call message.ToolCall) *provider.ProviderResponse {
	return &provider.ProviderResponse{Content: text, ToolCalls: []message.ToolCall{call}, FinishReason: message.FinishReasonToolUse}
}

const (
	interruptedAnswer = "Your plan renews on 1 January."
	followUpQuestion  = `{"questions":[{"question":"Anything else?","options":[{"label":"No, thanks"}]}]}`
)

// endedToolSpan returns the ended span of the named tool in the trace of root.
func endedToolSpan(t *testing.T, recorder *tracetest.SpanRecorder, root trace.Span, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range recorder.Ended() {
		if s.Name() == name && s.SpanContext().TraceID() == root.SpanContext().TraceID() {
			return s
		}
	}
	t.Fatalf("no ended %q span in the run's trace", name)
	return nil
}

func spanAttr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString()
		}
	}
	return ""
}

// tracedRun is what one run returned and what its trace recorded.
type tracedRun struct {
	res          AgentEvent
	finishReason string
	output       string
	toolSpan     sdktrace.ReadOnlySpan
}

// traceRun runs one turn whose first model call writes an answer and calls
// tool, then reads what the run's trace recorded.
func traceRun(t *testing.T, ctx context.Context, tool tools.BaseTool, call message.ToolCall) tracedRun {
	t.Helper()
	loadConfigIn(t, ".")
	recorder := setLangfuseClient(t, true)
	config.Get().Telemetry = &config.TelemetryConfig{
		MetadataNamespace: "piano",
		Generations:       &config.GenerationTelemetryConfig{Enabled: true, LogOutput: []string{"*"}},
	}
	withFreshTaskRegistry(t)
	p := &tracedStreamingProvider{streamingProvider: streamingProvider{&scriptedProvider{
		respond: func(n int, _ bool) *provider.ProviderResponse {
			if n == 1 {
				return answerThenCall(interruptedAnswer, call)
			}
			return endTurn()
		},
	}}}
	a := newLoopAgentWithTools(t, p, []tools.BaseTool{tool})

	res := a.processGeneration(ctx, "sess-"+strings.ReplaceAll(t.Name(), "/", "-"), "When does my plan renew?", 10, nil, RunOptions{})
	if p.span == nil {
		t.Fatal("provider never saw a trace span")
	}
	md := spanMetadata(t, recorder, p.span, "langfuse.trace.")
	return tracedRun{
		res:          res,
		finishReason: md["metadata.piano.finish_reason"],
		output:       md["output"],
		toolSpan:     endedToolSpan(t, recorder, p.span, call.Name),
	}
}

func questionTool(ask func(context.Context) ([][]string, error)) tools.BaseTool {
	svc := loopQuestionService{ask: func(ctx context.Context, _ string, _ []question.Prompt) ([][]string, error) {
		return ask(ctx)
	}}
	return tools.NewQuestionTool(svc, permission.NewPermissionService())
}

// CD-5615: the piano-ai daemon got SIGTERM for a redeploy while a question
// was open. The trace read finish_reason=canceled, the question at level
// ERROR and the output "error: context canceled", so the frustration watch
// filed "the agent's only reply was an error". The person had read the
// answer; nothing failed.
func TestTraceRecordsAQuestionCutOffByShutdownAsInterrupted(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	t.Cleanup(shutdown)
	tool := questionTool(func(qctx context.Context) ([][]string, error) {
		shutdown() // SIGTERM while the question waits for the person
		<-qctx.Done()
		return nil, question.ErrQuestionRejected
	})

	run := traceRun(t, ctx, tool, message.ToolCall{ID: "q-1", Name: tools.QuestionToolName, Input: followUpQuestion, Finished: true})

	// The run itself still ends as cancelled: only its trace changes.
	if !errors.Is(run.res.Error, context.Canceled) {
		t.Fatalf("run error = %v, want the cancellation", run.res.Error)
	}
	if run.finishReason != "interrupted" {
		t.Errorf("piano.finish_reason = %q, want interrupted", run.finishReason)
	}
	if run.output != interruptedAnswer {
		t.Errorf("trace output = %q, want the answer the person read, %q", run.output, interruptedAnswer)
	}
	if level := spanAttr(run.toolSpan, "langfuse.observation.level"); level == "ERROR" {
		t.Error("question span is at level ERROR; an interrupted wait is not a failure")
	}
	if run.toolSpan.Status().Code == codes.Error {
		t.Errorf("question span status = %v, want unset", run.toolSpan.Status())
	}
	if msg := spanAttr(run.toolSpan, "langfuse.observation.status_message"); !strings.Contains(msg, "interrupted") {
		t.Errorf("question span status message = %q, want it to say interrupted", msg)
	}
}

// A real failure stays an error: only a cancellation that cuts off a wait for
// a person's input is an interruption.
func TestTraceKeepsRealToolFailuresAsErrors(t *testing.T) {
	t.Run("question wait past the step deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		t.Cleanup(cancel)
		tool := questionTool(func(qctx context.Context) ([][]string, error) {
			<-qctx.Done()
			return nil, question.ErrQuestionRejected
		})

		run := traceRun(t, ctx, tool, message.ToolCall{ID: "q-1", Name: tools.QuestionToolName, Input: followUpQuestion, Finished: true})

		if run.finishReason != "error" {
			t.Errorf("piano.finish_reason = %q, want error", run.finishReason)
		}
		if level := spanAttr(run.toolSpan, "langfuse.observation.level"); level != "ERROR" {
			t.Errorf("question span level = %q, want ERROR", level)
		}
		if !strings.HasPrefix(run.output, "error: ") {
			t.Errorf("trace output = %q, want the error", run.output)
		}
	})

	t.Run("tool that is not a human wait, cut off by cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		tool := dispatchProbe{name: "export_report", run: func(tctx context.Context, _ tools.ToolCall) (tools.ToolResponse, error) {
			cancel()
			<-tctx.Done()
			return tools.ToolResponse{}, tctx.Err()
		}}

		run := traceRun(t, ctx, tool, message.ToolCall{ID: "x-1", Name: "export_report", Input: `{}`, Finished: true})

		if run.finishReason != "canceled" {
			t.Errorf("piano.finish_reason = %q, want canceled", run.finishReason)
		}
		if level := spanAttr(run.toolSpan, "langfuse.observation.level"); level != "ERROR" {
			t.Errorf("export_report span level = %q, want ERROR", level)
		}
		if run.output != "error: context canceled" {
			t.Errorf("trace output = %q, want the cancellation error", run.output)
		}
	})

	t.Run("tool that fails while the run goes on", func(t *testing.T) {
		tool := dispatchProbe{name: "lookup_plan", run: func(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
			return tools.ToolResponse{}, errors.New("upstream returned 500")
		}}

		run := traceRun(t, context.Background(), tool, message.ToolCall{ID: "l-1", Name: "lookup_plan", Input: `{}`, Finished: true})

		if run.res.Error != nil {
			t.Fatalf("run error = %v; a failed tool call is reported to the model", run.res.Error)
		}
		if run.finishReason != "end_turn" {
			t.Errorf("piano.finish_reason = %q, want end_turn", run.finishReason)
		}
		if level := spanAttr(run.toolSpan, "langfuse.observation.level"); level != "ERROR" {
			t.Errorf("lookup_plan span level = %q, want ERROR", level)
		}
		if msg := spanAttr(run.toolSpan, "langfuse.observation.status_message"); !strings.Contains(msg, "upstream returned 500") {
			t.Errorf("lookup_plan span status message = %q, want the tool's error", msg)
		}
	})
}

// An interrupted run that wrote no reply text before the wait gets a neutral
// marker, never the cancellation error.
func TestTraceRunOutput(t *testing.T) {
	cancelled := AgentEvent{Error: context.Canceled}
	tests := []struct {
		name         string
		ev           AgentEvent
		finishReason string
		lastText     string
		want         string
	}{
		{name: "interrupted keeps the last reply", ev: cancelled, finishReason: "interrupted", lastText: "the answer", want: "the answer"},
		{name: "interrupted with no reply", ev: cancelled, finishReason: "interrupted", want: traceOutputInterrupted},
		{name: "canceled keeps the error", ev: cancelled, finishReason: "canceled", lastText: "the answer", want: "error: context canceled"},
		{name: "natural end keeps the final message", ev: AgentEvent{Message: message.Message{Parts: []message.ContentPart{message.TextContent{Text: "done"}}}}, finishReason: "end_turn", lastText: "earlier", want: "done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := traceRunOutput(tt.ev, tt.finishReason, tt.lastText); got != tt.want {
				t.Errorf("traceRunOutput = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestTraceInterruptedQuestionMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tool := questionTool(func(qctx context.Context) ([][]string, error) {
		cancel()
		return nil, question.ErrQuestionRejected
	})
	run := traceRun(t, ctx, tool, askWith(1, stepAnswer))
	if run.output != stepAnswer || run.finishReason != "interrupted" {
		t.Errorf("finish_reason=%q output=%q, want interrupted with the question message", run.finishReason, run.output)
	}
}
