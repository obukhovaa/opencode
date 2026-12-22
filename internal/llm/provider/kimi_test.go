package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/message"
)

func TestNewProviderKimiDefaultBaseURL(t *testing.T) {
	p, err := NewProvider(models.ProviderKimi,
		WithModel(models.KimiModels[models.KimiK3]),
		WithAPIKey("test-key"),
		WithMaxTokens(1024),
	)
	if err != nil {
		t.Fatalf("NewProvider(kimi): %v", err)
	}
	bp, ok := p.(*baseProvider[AnthropicClient])
	if !ok {
		t.Fatalf("kimi provider is not anthropic-client-backed: %T", p)
	}
	if bp.options.baseURL != "https://api.moonshot.ai/anthropic" {
		t.Fatalf("default baseURL = %q", bp.options.baseURL)
	}
}

func TestNewProviderKimiBaseURLOverride(t *testing.T) {
	p, err := NewProvider(models.ProviderKimi,
		WithModel(models.KimiModels[models.KimiK3]),
		WithAPIKey("test-key"),
		WithBaseURL("http://localhost:9999/anthropic"),
	)
	if err != nil {
		t.Fatalf("NewProvider(kimi): %v", err)
	}
	bp := p.(*baseProvider[AnthropicClient])
	if bp.options.baseURL != "http://localhost:9999/anthropic" {
		t.Fatalf("baseURL override not honored: %q", bp.options.baseURL)
	}
}

func TestKimiModelCapabilities(t *testing.T) {
	m, ok := models.SupportedModels[models.KimiK3]
	if !ok {
		t.Fatal("kimi.kimi-k3 not registered in SupportedModels")
	}
	if m.Provider != models.ProviderKimi || m.APIModel != "kimi-k3" {
		t.Fatalf("identity mismatch: %+v", m)
	}
	if m.ContextWindow != 1_000_000 {
		t.Fatalf("context window = %d, want 1M", m.ContextWindow)
	}
	if !m.CanReason || !m.SupportsAdaptiveThinking || !m.SupportsMaximumThinking {
		t.Fatalf("reasoning capabilities wrong: %+v", m)
	}
	if !m.SupportsAttachments {
		t.Fatal("kimi-k3 must support attachments (native vision)")
	}
	if m.SupportsTaskBudget || m.SupportsXHighThinking {
		t.Fatalf("anthropic-only capabilities must stay off: %+v", m)
	}
}

func TestKimiK27CodeModelCapabilities(t *testing.T) {
	tests := []struct {
		id       models.ModelID
		apiModel string
		in, out  float64
		cacheHit float64
	}{
		{models.KimiK27Code, "kimi-k2.7-code", 0.95, 4.0, 0.19},
		{models.KimiK27CodeHighspeed, "kimi-k2.7-code-highspeed", 1.90, 8.0, 0.38},
	}
	for _, tt := range tests {
		t.Run(string(tt.id), func(t *testing.T) {
			m, ok := models.SupportedModels[tt.id]
			if !ok {
				t.Fatalf("%s not registered in SupportedModels", tt.id)
			}
			if m.Provider != models.ProviderKimi || m.APIModel != tt.apiModel {
				t.Fatalf("identity mismatch: %+v", m)
			}
			if m.ContextWindow != 262_144 {
				t.Fatalf("context window = %d, want 256K", m.ContextWindow)
			}
			// Cache writes carry no premium, so they bill at the input price.
			if m.CostPer1MIn != tt.in || m.CostPer1MInCached != tt.in || m.CostPer1MOut != tt.out || m.CostPer1MOutCached != tt.cacheHit {
				t.Fatalf("pricing mismatch: %+v", m)
			}
			if !m.CanReason || !m.SupportsAdaptiveThinking || !m.SupportsMaximumThinking || !m.SupportsAttachments {
				t.Fatalf("capabilities wrong: %+v", m)
			}
			if m.SupportsTaskBudget || m.SupportsXHighThinking {
				t.Fatalf("anthropic-only capabilities must stay off: %+v", m)
			}
		})
	}
}

// TestCountTokensDisablesAfter404 covers the kimi-provider requirement that
// an Anthropic-dialect endpoint without count_tokens (404/405) is probed at
// most once: the first failure latches, later calls short-circuit with
// ErrUnsupported and the provider layer falls back to local estimation.
func TestCountTokensDisablesAfter404(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"not_found_error","message":"count_tokens not implemented"}}`))
	}))
	defer srv.Close()

	client, ok := newAnthropicClient(providerClientOptions{
		apiKey:  "test-key",
		baseURL: srv.URL,
		model:   models.KimiModels[models.KimiK3],
	}).(*anthropicClient)
	if !ok {
		t.Fatal("newAnthropicClient did not return *anthropicClient")
	}

	_, err := client.countTokens(context.Background(), nil, nil)
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("first call: want ErrUnsupported, got %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 HTTP probe, got %d", got)
	}

	_, err = client.countTokens(context.Background(), nil, nil)
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("second call: want ErrUnsupported, got %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("second call must not hit the endpoint, probes = %d", got)
	}
}

// TestKimiCountTokensUsesEstimateEndpoint confirms Kimi bypasses the
// Anthropic count_tokens route and uses Moonshot's estimate API instead.
func TestKimiCountTokensUsesEstimateEndpoint(t *testing.T) {
	var hits atomic.Int32
	var authHeader atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		authHeader.Store(r.Header.Get("Authorization"))
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tokenizers/estimate-token-count" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body["model"] != "kimi-k3" {
			t.Errorf("model = %v, want kimi-k3", body["model"])
		}
		if _, ok := body["tools"]; ok {
			t.Error("estimate endpoint does not accept tool schemas")
		}
		messages, _ := body["messages"].([]any)
		if len(messages) != 1 {
			t.Fatalf("messages = %v, want the system prompt", body["messages"])
		}
		system, _ := messages[0].(map[string]any)
		if system["role"] != "system" || system["content"] != "count this prompt" {
			t.Errorf("system message = %v", system)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_tokens":42}}`))
	}))
	defer srv.Close()

	client := newAnthropicClient(providerClientOptions{
		apiKey:        "test-key",
		baseURL:       srv.URL + "/anthropic",
		model:         models.KimiModels[models.KimiK3],
		systemMessage: "count this prompt",
	}).(*anthropicClient)

	for i := range 2 {
		n, err := client.countTokens(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		if n != 42 {
			t.Fatalf("call %d: tokens = %d, want 42", i+1, n)
		}
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 endpoint hits, got %d", got)
	}
	if got, _ := authHeader.Load().(string); got != "Bearer test-key" {
		t.Fatalf("Authorization = %q, want Bearer test-key", got)
	}
}

// TestCountTokensKimiCarriesNoDocumentBlocks covers the session that
// 400'd count_tokens on every iteration: a bridged PDF in its history was
// sent as a document block, which Moonshot rejects on count_tokens exactly
// as on messages. count_tokens shares convertMessages, so the request body
// must carry the attachments as text blocks only.
func TestCountTokensKimiCarriesNoDocumentBlocks(t *testing.T) {
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_tokens":42}}`))
	}))
	defer srv.Close()

	client := newAnthropicClient(providerClientOptions{
		apiKey:  "test-key",
		baseURL: srv.URL,
		model:   models.KimiModels[models.KimiK3],
	}).(*anthropicClient)

	history := []message.Message{newMsg(message.User,
		message.TextContent{Text: "see attached"},
		message.BinaryContent{MIMEType: "application/pdf", Path: ".opencode/bridge/media/scan.pdf", Data: []byte("%PDF-1.7")},
		message.BinaryContent{MIMEType: "text/plain", Data: []byte("notes")},
	)}
	if _, err := client.countTokens(context.Background(), history, nil); err != nil {
		t.Fatalf("countTokens: %v", err)
	}
	got, _ := body.Load().(string)
	if strings.Contains(got, `"type":"document"`) {
		t.Fatalf("count_tokens body carries a document block: %s", got)
	}
	if !strings.Contains(got, "scan.pdf") || !strings.Contains(got, "notes") {
		t.Fatalf("count_tokens body lost the attachments: %s", got)
	}
}

// TestKimiRequestShape pins the request contract Moonshot documents for K3:
// adaptive thinking with output_config.effort=max and temperature 1.
func TestKimiRequestShape(t *testing.T) {
	client := newAnthropicClient(providerClientOptions{
		apiKey:           "test-key",
		baseURL:          "https://api.moonshot.ai/anthropic",
		model:            models.KimiModels[models.KimiK3],
		maxTokens:        1024,
		anthropicOptions: []AnthropicOption{WithAnthropicReasoningEffort("max")},
	}).(*anthropicClient)

	msgs := client.convertMessagesUnfiltered([]message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hello"}}},
	})
	params := client.preparedMessages(context.Background(), msgs, nil)

	if params.Thinking.OfAdaptive == nil {
		t.Fatalf("expected adaptive thinking config, got %+v", params.Thinking)
	}
	if got := string(params.OutputConfig.Effort); got != "max" {
		t.Fatalf("output_config.effort = %q, want max", got)
	}
	if !params.Temperature.Valid() || params.Temperature.Value != 1 {
		t.Fatalf("temperature = %+v, want 1 (K3's locked sampling)", params.Temperature)
	}
}

// TestCountTokensTransientErrorDoesNotLatch ensures a 500 is never
// misclassified into the immediate 404/405 unsupported latch and keeps getting
// probed. Repeated 500s do eventually put the endpoint on a temporary cooldown
// (see TestCountTokensCoolsDownAfterRepeatedShapeRejections); this test stays
// one call below that threshold on purpose.
func TestCountTokensTransientErrorDoesNotLatch(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"blip"}}`))
	}))
	defer srv.Close()

	client := newAnthropicClient(providerClientOptions{
		apiKey:  "test-key",
		baseURL: srv.URL,
		model:   models.KimiModels[models.KimiK3],
	}).(*anthropicClient)

	// Pinned to the threshold so lowering the constant surfaces here as a
	// real signal rather than a confusing failure.
	calls := countTokensShapeErrorThreshold - 1
	for i := range calls {
		_, err := client.countTokens(context.Background(), nil, nil)
		if err == nil {
			t.Fatalf("call %d: expected error", i+1)
		}
		if errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("call %d: 500 must not be classified unsupported", i+1)
		}
	}
	if got := int(hits.Load()); got != calls {
		t.Fatalf("500s must keep probing below the threshold, probes = %d, want %d", got, calls)
	}
}

func TestKimiTokenCountEndpoint(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
	}{
		{"default", "", "https://api.moonshot.ai/v1/tokenizers/estimate-token-count"},
		{"native base", "https://api.moonshot.ai/anthropic", "https://api.moonshot.ai/v1/tokenizers/estimate-token-count"},
		{"trailing slash", "https://api.moonshot.ai/anthropic/", "https://api.moonshot.ai/v1/tokenizers/estimate-token-count"},
		{"coding override", "https://api.kimi.ai/coding", "https://api.kimi.ai/coding/v1/tokenizers/estimate-token-count"},
		{"proxy base path", "https://proxy.example/kimi/anthropic", "https://proxy.example/kimi/v1/tokenizers/estimate-token-count"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := kimiTokenCountEndpoint(tt.baseURL)
			if err != nil {
				t.Fatalf("kimiTokenCountEndpoint: %v", err)
			}
			if got != tt.want {
				t.Fatalf("endpoint = %q, want %q", got, tt.want)
			}
		})
	}
	if _, err := kimiTokenCountEndpoint("://bad-url"); err == nil {
		t.Fatal("expected an invalid base URL to fail")
	}
}

func TestKimiTokenMessagesIncludeAgenticHistoryAndImages(t *testing.T) {
	client := newAnthropicClient(providerClientOptions{
		model:         models.KimiModels[models.KimiK31Pro],
		systemMessage: "system prompt",
	}).(*anthropicClient)
	messages := []message.Message{
		newMsg(message.User,
			message.TextContent{Text: "look at this"},
			message.BinaryContent{MIMEType: "image/png", Data: testPNG(t)},
		),
		newMsg(message.Assistant,
			message.TextContent{Text: "checking"},
			message.ToolCall{ID: "call-1", Name: "bash", Input: `{"command":"pwd"}`, Type: "function"},
		),
		newMsg(message.Tool, message.ToolResult{ToolCallID: "call-1", Name: "bash", Content: "/workdir"}),
	}
	payload, err := json.Marshal(kimiTokenCountRequest{
		Model:    "kimi-k3.1-pro",
		Messages: client.kimiTokenMessages(messages),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	body := string(payload)
	for _, want := range []string{
		`"model":"kimi-k3.1-pro"`,
		`"role":"system","content":"system prompt"`,
		`"type":"image_url"`,
		`"image_url":{"url":"data:image/png;base64,`,
		`bash`,
		`pwd`,
		`"role":"tool","content":"/workdir"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("request does not contain %s: %s", want, body)
		}
	}
	if strings.Contains(body, `"tools"`) || strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("request uses fields absent from the estimate API: %s", body)
	}
}

func TestKimiK31ProModels(t *testing.T) {
	tests := []struct {
		id            models.ModelID
		api           string
		input, output float64
	}{
		{models.KimiK31Pro, "kimi-k3.1-pro", 2, 10},
		{models.KimiK31ProHighspeed, "kimi-k3.1-pro-highspeed", 4, 20},
	}
	for _, tt := range tests {
		t.Run(string(tt.id), func(t *testing.T) {
			m, ok := models.SupportedModels[tt.id]
			if !ok || m.Provider != models.ProviderKimi || m.APIModel != tt.api {
				t.Fatal("missing or invalid model registration")
			}
			if m.ContextWindow != 1_048_576 || m.DefaultMaxTokens != 131_072 || !m.CanReason || !m.SupportsAdaptiveThinking || !m.SupportsMaximumThinking || !m.SupportsAttachments || m.SupportsTaskBudget || m.SupportsXHighThinking {
				t.Fatalf("invalid capabilities: %+v", m)
			}
			in, out := CalculateCost(m, TokenUsage{InputTokens: 1_000_000, CacheCreationTokens: 1_000_000, CacheReadTokens: 1_000_000, OutputTokens: 1_000_000})
			if in != tt.input*2+0.2 || out != tt.output {
				t.Fatalf("incorrect official pricing: input %v output %v", in, out)
			}
			client := newAnthropicClient(providerClientOptions{apiKey: "test", model: m, maxTokens: 131072}).(*anthropicClient)
			msgs := client.convertMessagesUnfiltered([]message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hello"}}}})
			params := client.preparedMessages(context.Background(), msgs, nil)
			if params.Thinking.OfAdaptive == nil || string(params.OutputConfig.Effort) != "max" || params.Model != m.APIModel || params.MaxTokens != 131072 {
				t.Fatalf("incorrect request: %+v", params)
			}
		})
	}
}

func TestKimiK32Flash(t *testing.T) {
	m := models.SupportedModels[models.KimiK32Flash]
	if m.ID != "kimi.kimi-k3.2-flash" || m.APIModel != "kimi-k3.2-flash" || m.Provider != models.ProviderKimi || !models.IsKimiK3(m.ID) {
		t.Fatalf("registration: %+v", m)
	}
	if m.ContextWindow != 1_048_576 || m.DefaultMaxTokens != 131_072 || !m.SupportsAttachments || m.SupportsToolSearch || m.SupportsTaskBudget || !m.RejectsForcedToolChoice || m.LongContextThreshold != 0 {
		t.Fatalf("capabilities: %+v", m)
	}
	if m.CostPer1MIn != 0.30 || m.CostPer1MOut != 1.20 || m.CostPer1MInCached != 0.30 || m.CostPer1MOutCached != 0.006 {
		t.Fatalf("rates: %+v", m)
	}
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		if err := models.ValidateReasoningEffort(m, effort); err != nil {
			t.Fatal(err)
		}
		client := newAnthropicClient(providerClientOptions{apiKey: "fixture", model: m, maxTokens: m.DefaultMaxTokens, anthropicOptions: []AnthropicOption{WithAnthropicReasoningEffort(effort)}}).(*anthropicClient)
		msgs := client.convertMessagesUnfiltered([]message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hello"}}}})
		p := client.preparedMessages(context.Background(), msgs, nil)
		want := effort
		if want == "" {
			want = "max"
		}
		if p.Thinking.OfAdaptive == nil || p.Thinking.OfAdaptive.Display != "" || p.Temperature.Valid() || string(p.OutputConfig.Effort) != want || p.Model != m.APIModel {
			t.Fatalf("wrong Flash parameters for effort %q", effort)
		}
	}
}
