package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
)

func TestOpenAIResponsesToolRoundTrip(t *testing.T) {
	loadConfigIn(t, t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		if r.URL.Path != "/responses" || req.Get("model").Str != "gpt-6.3-astra" ||
			req.Get("reasoning.effort").Str != "max" || req.Get("store").Type != gjson.False ||
			req.Get("max_output_tokens").Int() != 1024 || req.Get("instructions").Str != "Weather" {
			t.Errorf("unexpected request %s %s", r.URL.Path, body)
		}
		if !req.Get("stream").Bool() {
			if req.Get("tools.0.name").Str != "get_weather" || req.Get("input.0.content.0.text").Str != "Oslo?" {
				t.Errorf("missing tool or prompt: %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{}"}]}`)
			return
		}
		if req.Get("input.1.call_id").Str != "call_1" || req.Get("input.2.call_id").Str != "call_1" ||
			req.Get("input.2.type").Str != "function_call_output" || req.Get("input.2.output").Str != "sunny" {
			t.Errorf("tool history: %s", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: "+`{"type":"response.output_text.delta","delta":"Sun"}`+"\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Sun"}]}],"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":8},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":3}}}}`+"\n\n")
	}))
	defer srv.Close()
	client := newOpenAIClient(providerClientOptions{model: models.OpenAIModels[models.GPT63Astra],
		apiKey: "test", baseURL: srv.URL, systemMessage: "Weather", maxTokens: 1024, openaiOptions: []OpenAIOption{WithReasoningEffort("max")}})
	ctx := context.Background()
	history := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "Oslo?"}}}}
	first, err := client.send(ctx, history, []tools.BaseTool{weatherTool{}})
	if err != nil || len(first.ToolCalls) != 1 || first.ToolCalls[0].ID != "call_1" || first.FinishReason != message.FinishReasonToolUse {
		t.Fatalf("first turn = %+v, %v", first, err)
	}
	history = append(history,
		message.Message{Role: message.Assistant, Parts: []message.ContentPart{first.ToolCalls[0]}},
		message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "call_1", Name: "get_weather", Content: "sunny"}}})
	var final *ProviderResponse
	var text string
	for event := range client.stream(ctx, history, nil) {
		switch event.Type {
		case EventContentDelta:
			text += event.Content
		case EventComplete:
			final = event.Response
		case EventError:
			t.Fatal(event.Error)
		}
	}
	want := TokenUsage{InputTokens: 12, CacheReadTokens: 8, OutputTokens: 5, ThinkingTokens: 3}
	if final == nil || text != "Sun" || final.Content != text || final.Usage != want {
		t.Fatalf("stream = %q, final = %+v", text, final)
	}
}
