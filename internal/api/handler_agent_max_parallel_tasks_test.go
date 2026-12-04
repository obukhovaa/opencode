package api

import (
	"testing"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
)

// GET /agent (and POST /agent/select) must surface the registry's resolved
// MaxParallelTasks so a client can verify its configured cap actually took
// effect, without re-reading .opencode.json — see toAPIAgent.
func TestToAPIAgent_SurfacesMaxParallelTasks(t *testing.T) {
	cases := []struct {
		name string
		in   agentregistry.AgentInfo
		want int
	}{
		{"unset is omitted (zero value)", agentregistry.AgentInfo{ID: "coder"}, 0},
		{"resolved value passes through", agentregistry.AgentInfo{ID: "coder", MaxParallelTasks: 4}, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := toAPIAgent(tc.in, "agent", false)
			if got.MaxParallelTasks != tc.want {
				t.Errorf("MaxParallelTasks = %d, want %d", got.MaxParallelTasks, tc.want)
			}
			if got.ID != tc.in.ID || got.Mode != "agent" {
				t.Errorf("unrelated fields dropped: %+v", got)
			}
		})
	}
}
