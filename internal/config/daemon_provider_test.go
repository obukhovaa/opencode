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

func TestKimiDaemonConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, provider, override string
		ok                       bool
	}{
		{"gateway", "kimi", `{}`, true},
		{"unknown", "other", `{}`, false},
		{"disabled", "kimi", `{"providers":{"kimi":{"disabled":true}}}`, false},
		{"workspace endpoint", "kimi", `{"providers":{"kimi":{"baseURL":"https://other.invalid"}}}`, false},
		{"workspace credential", "kimi", `{"providers":{"kimi":{"apiKey":"other"}}}`, false},
		{"custom headers", "kimi", `{"providers":{"kimi":{"headers":{"Authorization":"other"}}}}`, false},
		{"other model", "kimi", `{"agents":{"coder":{"model":"bedrock.eu-claude-opus-5-5"}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, project := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", home)
			t.Setenv("RUN_AS_DAEMON", "true")
			t.Setenv("OPENCODE_DAEMON_PROVIDER", tc.provider)
			t.Setenv("LOCAL_ENDPOINT", "http://gateway.invalid:4000")
			t.Setenv("LOCAL_ENDPOINT_API_KEY", "fixture")
			for dir, body := range map[string]string{
				home:    `{"providers":{"kimi":{"baseURL":"${LOCAL_ENDPOINT}","apiKey":"${LOCAL_ENDPOINT_API_KEY}"},"bedrock":{"apiKey":"other"}}}`,
				project: tc.override,
			} {
				if err := os.WriteFile(filepath.Join(dir, ".opencode.json"), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			viper.Reset()
			Reset()
			t.Cleanup(func() { viper.Reset(); Reset() })
			config, err := Load(project, false)
			if (err == nil) != tc.ok {
				t.Fatalf("load success=%v want %v, error %v", err == nil, tc.ok, err)
			}
			if !tc.ok {
				return
			}
			if config.Agents[AgentCoder].Model != models.KimiK31ProHighspeed {
				t.Fatalf("unexpected default: %s", config.Agents[AgentCoder].Model)
			}
			if bedrock := config.Providers[models.ProviderBedrock]; !bedrock.Disabled || bedrock.APIKey != "" {
				t.Fatal("Bedrock still enabled")
			}
			if err := UpdateAgentModel(AgentCoder, models.BedrockEUSonnet46); err == nil {
				t.Fatal("switched away from Kimi")
			}
		})
	}
}
