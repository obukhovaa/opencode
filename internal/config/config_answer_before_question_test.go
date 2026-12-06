package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// Viper case-folds map keys, so an agent named in mixed case must still carry
// its answerBeforeQuestion after the real loader path, not just json.Unmarshal.
func TestConfig_AnswerBeforeQuestionViperRoundTrip(t *testing.T) {
	dir := t.TempDir()
	body := `{"agents":{"PianoAI":{"model":"claude-4-sonnet","answerBeforeQuestion":true},"coder":{"model":"claude-4-sonnet"}}}`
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

	piano, ok := cfg.Agents["pianoai"]
	if !ok {
		t.Fatalf("agent 'pianoai' not loaded under its case-folded key; agents: %v", cfg.Agents)
	}
	if piano.AnswerBeforeQuestion == nil || !*piano.AnswerBeforeQuestion {
		t.Error("pianoai answerBeforeQuestion = false, want true")
	}
	if cfg.Agents[AgentCoder].AnswerBeforeQuestion != nil {
		t.Error("coder answerBeforeQuestion = true, want false (unset is off)")
	}
}
