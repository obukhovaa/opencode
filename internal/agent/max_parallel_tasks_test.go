package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/opencode-ai/opencode/internal/config"
)

// Mirrors TestSummarizerMaxInputTokensMerge: frontmatter -> markdown merge
// -> config overlay, in that precedence order, plus the frontmatter clamp.
func TestMaxParallelTasksMerge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "neo.md")
	md := "---\nmode: agent\nmaxParallelTasks: 4\n---\n\nBody.\n"
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := parseAgentMarkdown(path)
	if err != nil {
		t.Fatalf("parseAgentMarkdown() error = %v", err)
	}
	if a.MaxParallelTasks != 4 {
		t.Fatalf("frontmatter MaxParallelTasks = %v, want 4", a.MaxParallelTasks)
	}

	existing := AgentInfo{ID: "neo", Mode: config.AgentModeAgent}
	mergeMarkdownIntoExisting(&existing, a)
	if existing.MaxParallelTasks != 4 {
		t.Errorf("markdown merge = %v, want 4", existing.MaxParallelTasks)
	}
	agents := map[string]AgentInfo{"neo": existing}
	applyConfigOverrides(agents, &config.Config{Agents: map[config.AgentName]config.Agent{"neo": {MaxParallelTasks: 2}}})
	if got := agents["neo"].MaxParallelTasks; got != 2 {
		t.Errorf("config overlay = %v, want 2 (wins over markdown's 4)", got)
	}
	mergeMarkdownIntoExisting(&existing, &AgentInfo{})
	if existing.MaxParallelTasks != 4 {
		t.Errorf("merge of a markdown file without the key = %v, want 4 kept", existing.MaxParallelTasks)
	}

	t.Run("negative frontmatter value is dropped", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "neo.md")
		md := "---\nmode: agent\nmaxParallelTasks: -5\n---\n\nBody.\n"
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
		a, err := parseAgentMarkdown(path)
		if err != nil {
			t.Fatalf("parseAgentMarkdown() error = %v", err)
		}
		if a.MaxParallelTasks != 0 {
			t.Errorf("MaxParallelTasks = %v, want 0 (negative clamped to unlimited)", a.MaxParallelTasks)
		}
	})
}

// A zero (unset) config override must not clobber a markdown-provided value
// — mirrors the ">0 wins" rule applyConfigOverrides uses for every other
// per-agent int field.
func TestMaxParallelTasksConfigOverrideZeroDoesNotClobber(t *testing.T) {
	agents := map[string]AgentInfo{"neo": {ID: "neo", MaxParallelTasks: 5}}
	applyConfigOverrides(agents, &config.Config{Agents: map[config.AgentName]config.Agent{"neo": {MaxParallelTasks: 0}}})
	if got := agents["neo"].MaxParallelTasks; got != 5 {
		t.Errorf("maxParallelTasks = %v, want 5 kept (config's 0 means unset, not 'force unlimited')", got)
	}
}
