package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/message"
)

func TestDaemonPolicyAtProviderConstruction(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	if _, err := NewProvider(models.ProviderVertexAI); err == nil {
		t.Fatal("daemon created Vertex provider")
	}
	t.Setenv("RUN_AS_DAEMON", "")
	if _, err := NewProvider(models.ProviderVertexAI); err != nil {
		t.Fatalf("ordinary runner: %v", err)
	}
}

func TestKimiDaemonGateway(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	t.Setenv("OPENCODE_DAEMON_PROVIDER", "kimi")
	t.Setenv("LOCAL_ENDPOINT_API_KEY", "fixture")
	t.Setenv("ANTHROPIC_API_KEY", "unrelated")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Api-Key") != "" {
			t.Error("wrong credentials")
		}
		http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	t.Setenv("LOCAL_ENDPOINT", srv.URL)
	model := WithModel(models.KimiModels[models.KimiK31ProHighspeed])
	for _, opts := range [][]ProviderClientOption{
		{WithAPIKey("fixture")}, {WithBaseURL(srv.URL)}, {WithBaseURL(srv.URL), WithAPIKey("other")},
		{WithBaseURL("https://other.invalid"), WithAPIKey("fixture")},
		{WithBaseURL(srv.URL), WithAPIKey("fixture"), WithHeaders(map[string]string{"Authorization": "other"})},
	} {
		if _, err := NewProvider(models.ProviderKimi, append(opts, model)...); err == nil {
			t.Fatal("accepted invalid gateway")
		}
	}
	if _, err := NewProvider(models.ProviderBedrock); err == nil {
		t.Fatal("accepted Bedrock")
	}
	p, err := NewProvider(models.ProviderKimi, model, WithBaseURL(srv.URL), WithAPIKey("fixture"), WithMaxTokens(64))
	if err != nil {
		t.Fatal(err)
	}
	c := p.(*baseProvider[AnthropicClient]).client.(*anthropicClient)
	_, _ = c.countKimiTokens(context.Background(), nil)
	params, _ := c.requestFor(context.Background(), []message.Message{newMsg(message.User, message.TextContent{Text: "test"})}, nil)
	_, _ = c.client.Messages.New(context.Background(), params)
	if requests.Load() != 2 {
		t.Fatalf("expected one request per endpoint, got %d", requests.Load())
	}
}
