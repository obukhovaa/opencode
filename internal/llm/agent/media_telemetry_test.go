package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/langfuse"
	"github.com/opencode-ai/opencode/internal/message"
)

func TestMediaTelemetryHistoryAndDrainedInput(t *testing.T) {
	loadConfigIn(t, t.TempDir())
	config.Get().Telemetry = &config.TelemetryConfig{Media: &config.MediaTelemetryConfig{Enabled: true, Agents: []string{"file-agent"}}, Generations: &config.GenerationTelemetryConfig{Enabled: true, LogInput: []string{"*"}}}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/public/media" {
			requests.Add(1)
			io.WriteString(w, `{"mediaId":"id","uploadUrl":null}`)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	langfuse.Init("test-public", "test-secret", server.URL, "")
	defer func() { langfuse.ShutdownGlobal(); langfuse.Init("", "", "", "") }()
	ctx := langfuse.Get().TraceStart(context.Background(), langfuse.TraceParams{Name: "files"})
	defer langfuse.EndTrace(ctx)
	a := &agent{agentID: config.AgentName("file-agent")}
	history := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "old turn"}, message.BinaryContent{Name: "old.pdf", MIMEType: "application/pdf", Data: []byte("old")}}}}
	current := message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "Our brand book"}, message.BinaryContent{Name: "book.pdf", MIMEType: "application/pdf", Data: []byte("new")}}}
	history = append(history, current)
	a.ensureMediaTelemetry(ctx, history, []message.Message{current})
	if requests.Load() != 2 {
		t.Fatal("did not ensure replay history and new input")
	}
	text := mediaTraceInput("file-agent", []message.Message{current})
	if !strings.Contains(text, "Our brand book\nbook.pdf: @@@langfuseMedia:") || strings.Contains(text, "old turn") {
		t.Fatal("wrong turn input")
	}
	// A new inbox message is ensured, while already uploaded history is reused.
	drained := message.Message{Role: message.User, Parts: []message.ContentPart{message.BinaryContent{MIMEType: "text/csv", Data: []byte("drain")}}}
	history = append(history, drained)
	a.ensureMediaTelemetry(ctx, history, []message.Message{current, drained})
	if requests.Load() != 3 || !strings.Contains(mediaTraceInput("file-agent", []message.Message{drained}), "attachment: @@@") {
		t.Fatal("drain media missing")
	}
	a.ensureMediaTelemetry(ctx, history, nil)
	if requests.Load() != 3 {
		t.Fatal("history uploaded twice")
	}
	if strings.Contains(mediaTraceInput("coder", []message.Message{current}), "langfuseMedia") {
		t.Fatal("another agent rendered media")
	}
}
