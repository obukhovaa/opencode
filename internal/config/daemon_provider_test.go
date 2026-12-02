package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"

	"github.com/opencode-ai/opencode/internal/llm/models"
)

func TestDaemonProvidersAfterWorkspaceMerge(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("RUN_AS_DAEMON", "true")
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	for dir, body := range map[string]string{
		home:    `{"providers":{"bedrock":{"apiKey":"test-bedrock"},"vertexai":{"disabled":true}}}`,
		project: `{"providers":{"vertexai":{"disabled":false,"apiKey":"workspace-key"},"kimi":{"apiKey":"kimi-key"}}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, ".opencode.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	viper.Reset()
	Reset()
	t.Cleanup(func() { viper.Reset(); Reset() })
	cfg, err := Load(project, false)
	if err != nil {
		t.Fatal(err)
	}
	for id, p := range cfg.Providers {
		if id != models.ProviderBedrock && (!p.Disabled || p.APIKey != "") {
			t.Errorf("provider %s enabled or retained credential", id)
		}
	}
	if p := cfg.Providers[models.ProviderBedrock]; p.Disabled || p.APIKey != "test-bedrock" {
		t.Fatal("bedrock unavailable")
	}
	for name, a := range cfg.Agents {
		if m, ok := models.SupportedModels[a.Model]; ok && m.Provider != models.ProviderBedrock {
			t.Errorf("%s selected %s", name, a.Model)
		}
	}
	if err := UpdateAgentModel(AgentCoder, models.VertexAISonnet46); err == nil {
		t.Fatal("daemon accepted a Vertex model switch")
	}
}
