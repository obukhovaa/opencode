package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/spf13/viper"
)

// maxParallelTasks must survive the real loader path, exactly like
// SelfCompact (TestConfig_SelfCompactViperRoundTrip): a plain Unmarshal
// doesn't exercise viper's own key case-folding / decode quirks.
func TestConfig_MaxParallelTasksViperRoundTrip(t *testing.T) {
	dir := t.TempDir()
	body := `{"agents":{"coder":{"model":"claude-4-sonnet","maxParallelTasks":3},"summarizer":{"model":"claude-4-sonnet"}}}`
	if err := os.WriteFile(filepath.Join(dir, ".opencode.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	v := viper.New()
	v.SetConfigName(".opencode")
	v.SetConfigType("json")
	v.AddConfigPath(dir)
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read: %v", err)
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if got := cfg.Agents[AgentCoder].MaxParallelTasks; got != 3 {
		t.Errorf("coder maxParallelTasks = %d, want 3", got)
	}
	if got := cfg.Agents[AgentSummarizer].MaxParallelTasks; got != 0 {
		t.Errorf("an agent that never set maxParallelTasks = %d, want 0 (unlimited)", got)
	}
}

func TestValidateAgentMaxParallelTasks(t *testing.T) {
	cases := []struct {
		name string
		in   int
		want int
	}{
		{"unset stays unlimited", 0, 0},
		{"positive kept", 3, 3},
		{"negative zeroed (treated as unlimited)", -1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			c := &Config{
				Agents: map[AgentName]Agent{
					AgentCoder: {Model: models.KimiK3, MaxParallelTasks: tc.in},
				},
				Providers: map[models.ModelProvider]Provider{
					models.ProviderKimi: {APIKey: "test-key"},
				},
			}
			if err := validateAgent(c, AgentCoder, c.Agents[AgentCoder]); err != nil {
				t.Fatalf("validateAgent: %v", err)
			}
			if got := c.Agents[AgentCoder].MaxParallelTasks; got != tc.want {
				t.Errorf("maxParallelTasks = %d, want %d", got, tc.want)
			}
		})
	}
}
