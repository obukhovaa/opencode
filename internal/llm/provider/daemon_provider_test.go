package provider

import (
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/models"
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
