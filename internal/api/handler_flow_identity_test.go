package api

import (
	"context"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/flow"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
)

type syntheticPanicService struct {
	*poolStubFlowService
	unwound chan struct{}
}

func (s *syntheticPanicService) RunWithOptions(context.Context, string, string, map[string]any, flow.RunOptions) (<-chan agentpkg.AgentEvent, <-chan *flow.FlowState, error) {
	defer close(s.unwound)
	panic("synthetic run error")
}

func TestFlowPanicClearsSecrets(t *testing.T) {
	svc := &syntheticPanicService{newPoolStubFlowService(false), make(chan struct{})}
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace, idleResetGrace: time.Hour})
	reg := &recordingSecrets{}
	s.flowRunner.mcpDiscovery = reg
	startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"synthetic-A"}}`)
	select {
	case <-svc.unwound:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not reach service")
	}
	waitFor(t, 2*time.Second, "failed run to clear discovery state", func() bool {
		current, _, _ := reg.state()
		return len(current) == 0 && !s.flowRunner.InFlight()
	})
	if snap := s.flowRunner.Snapshot(); snap == nil || snap.Status != flowRunFailed || snap.Error != "flow runner panic" {
		t.Fatal("expected a failed snapshot without the panic value")
	}
}

type atomicDiscoveryRecorder struct {
	recordingSecrets
	published, cleared int
}

func (r *atomicDiscoveryRecorder) SetDiscoveryIdentity(id string, secrets, overrides map[string]string) {
	if id == "one" && secrets["KEY"] == "synthetic-A" && overrides["svc"] == "Bearer synthetic-token" {
		r.published++
	}
}

func (r *atomicDiscoveryRecorder) ClearDiscoveryIdentity(id string) {
	if id == "one" {
		r.cleared++
	}
}

func TestFlowPublishesAndClearsDiscoveryTogether(t *testing.T) {
	rec := &atomicDiscoveryRecorder{}
	state := &flowRunState{RunID: "one", setDiscoveryAuth: true, setRunSecrets: true}
	fr := &flowRunner{currentRun: state, mcpDiscovery: rec}
	fr.applyRunScopedIdentity(state, flowStartOptions{mcpAuthServer: "SVC", mcpAuth: "synthetic-token", runSecrets: map[string]string{"KEY": "synthetic-A"}})
	fr.clearRunScopedIdentity(state)
	if rec.published != 1 || rec.cleared != 1 || len(rec.calls) != 0 {
		t.Fatalf("want one combined update and clear, got %d and %d (%d split calls)", rec.published, rec.cleared, len(rec.calls))
	}
}
