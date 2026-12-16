package api

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/flow"
	"github.com/opencode-ai/opencode/internal/llm/agent/runsecrets"
)

// This file covers the pod side of c2-agent change cd-6188-pool-run-secrets:
// POST /flow `runSecrets` (tasks 1.1, 1.10, 1.11) and the health flag (1.4).

// recordingSecrets is the MCP registry slice the flow runner drives, with the
// registry's owner rule: a clear acts only while its run owns the map.
type recordingSecrets struct {
	mu      sync.Mutex
	current map[string]string
	owner   string
	calls   []string // "set:<runID>:<n keys>" / "clear:<runID>" in order
}

func (r *recordingSecrets) SetDiscoveryAuth(map[string]string) {}

func (r *recordingSecrets) SetDiscoverySecrets(runID string, m map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "set:"+runID+":"+strings.Repeat("k", len(m)))
	r.current = m
	r.owner = runID
}

func (r *recordingSecrets) ClearDiscoverySecrets(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "clear:"+runID)
	if r.owner != runID {
		return
	}
	r.current = nil
	r.owner = ""
}

func (r *recordingSecrets) state() (map[string]string, string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current, r.owner, append([]string(nil), r.calls...)
}

const secretK1 = "secret-K1-value"

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestFlowStartRunSecretsRideOnTheRunContextAndRegistry(t *testing.T) {
	svc := newPoolStubFlowService(false, flow.FlowState{StepID: "s1", Status: flow.FlowStatusCompleted})
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
	reg := &recordingSecrets{}
	s.flowRunner.mcpDiscovery = reg

	started := startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
	runA, _ := started["runID"].(string)
	waitFor(t, 2*time.Second, "run A to terminate", func() bool { return s.flowRunner.Snapshot() == nil })

	if got := runsecrets.FromContext(svc.capturedCtx(t, 0)); got["KEY"] != secretK1 {
		t.Errorf("run A ctx secrets = %v, want KEY", got)
	}
	cur, owner, calls := reg.state()
	if cur != nil || owner != "" {
		t.Errorf("after run A's terminal clear the registry holds %v owned by %q", cur, owner)
	}
	if len(calls) != 2 || calls[0] != "set:"+runA+":k" || calls[1] != "clear:"+runA {
		t.Errorf("registry calls = %v, want set then clear for run A", calls)
	}

	// Run B carries none: it sees none, and the registry is positively
	// replaced with nil.
	startFlow(t, srv.Client(), srv.URL, `{"flowID":"B"}`)
	waitFor(t, 2*time.Second, "run B to terminate", func() bool { return s.flowRunner.Snapshot() == nil })
	if got := runsecrets.FromContext(svc.capturedCtx(t, 1)); got != nil {
		t.Errorf("run B inherited secrets: %v", got)
	}
	_, _, calls = reg.state()
	if last := calls[len(calls)-1]; !strings.HasPrefix(last, "set:") || !strings.HasSuffix(last, ":") {
		t.Errorf("run B's start did not replace the map with nil: %v", calls)
	}
}

// Each terminal outcome of the run clears the secrets (task 1.10).
func TestFlowStartRunSecretsClearedOnEveryTerminalPath(t *testing.T) {
	cases := []struct {
		name  string
		steps []flow.FlowState
		hold  bool
		abort bool
	}{
		{name: "completed", steps: []flow.FlowState{{StepID: "s1", Status: flow.FlowStatusCompleted}}},
		{name: "failed", steps: []flow.FlowState{{StepID: "s1", Status: flow.FlowStatusFailed, Output: "boom"}}},
		{name: "postponed", steps: []flow.FlowState{{StepID: "s1", Status: flow.FlowStatusPostponed}}},
		{name: "aborted with DELETE /flow", steps: []flow.FlowState{{StepID: "s1", Status: flow.FlowStatusRunning}}, hold: true, abort: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newPoolStubFlowService(tc.hold, tc.steps...)
			s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace, idleResetGrace: time.Hour})
			reg := &recordingSecrets{}
			s.flowRunner.mcpDiscovery = reg

			started := startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
			runA, _ := started["runID"].(string)
			if tc.abort {
				waitFor(t, 2*time.Second, "run to be running", func() bool {
					snap := s.flowRunner.Snapshot()
					return snap != nil && snap.Status == flowRunRunning
				})
				req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/flow", nil)
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatalf("DELETE /flow: %v", err)
				}
				resp.Body.Close()
			}
			waitFor(t, 2*time.Second, "secrets to clear", func() bool {
				cur, _, _ := reg.state()
				return cur == nil
			})
			_, _, calls := reg.state()
			if calls[len(calls)-1] != "clear:"+runA {
				t.Errorf("calls = %v, want a clear for run A last", calls)
			}
			select {
			case <-svc.capturedCtx(t, 0).Done():
			case <-time.After(2 * time.Second):
				t.Error("run ctx (which carries the secrets) not cancelled at terminal")
			}
		})
	}
}

// A late terminal clear of run A, after run B's POST /flow, leaves B's
// secrets alone (task 1.10), with and without B's own runSecrets.
func TestRunSecretsLateClearOfPreviousRunIsANoOp(t *testing.T) {
	for _, bBody := range []string{`{"flowID":"B","runSecrets":{"KEY":"secret-K2-value"}}`, `{"flowID":"B"}`} {
		t.Run(bBody, func(t *testing.T) {
			svc := newPoolStubFlowService(true, flow.FlowState{StepID: "s1", Status: flow.FlowStatusRunning})
			s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
			reg := &recordingSecrets{}
			s.flowRunner.mcpDiscovery = reg

			startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
			s.flowRunner.mu.Lock()
			stateA := s.flowRunner.currentRun
			// Make A terminal without running its clear, as when its
			// goroutine is descheduled after finish() releases fr.mu.
			stateA.Status = flowRunCompleted
			s.flowRunner.mu.Unlock()

			resp := postJSON(t, srv.Client(), srv.URL+"/flow", bBody)
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("run B = %d %s", resp.StatusCode, readAll(t, resp))
			}
			resp.Body.Close()
			curB, ownerB, _ := reg.state()

			s.flowRunner.clearRunScopedIdentity(stateA)
			cur, owner, _ := reg.state()
			if owner != ownerB || len(cur) != len(curB) || cur["KEY"] != curB["KEY"] {
				t.Errorf("A's late clear changed B's secrets: %v/%q, want %v/%q", cur, owner, curB, ownerB)
			}
			stateA.cancel()
		})
	}
}

// Invalid runSecrets get 422 invalid_run_secrets naming the key or field,
// never a value, and change nothing (tasks 1.1, 1.11).
func TestFlowStartRefusesInvalidRunSecrets(t *testing.T) {
	big := strings.Repeat("v", runsecrets.MaxValueBytes+1)
	cases := []struct {
		name, secrets, wantKey string
	}{
		{"bad name", `{"tls.crt":"` + secretK1 + `"}`, "tls.crt"},
		{"short value", `{"TENANT":"42"}`, "TENANT"},
		{"empty value", `{"EMPTY":""}`, "EMPTY"},
		{"oversized value", `{"BIG":"` + big + `"}`, "BIG"},
		{"non-string value", `{"NUM":12345678}`, "NUM"},
		{"wrong type", `"` + secretK1 + `"`, ""},
		{"oversized map", `{"A":"` + strings.Repeat("a", 8000) + `","B":"` + strings.Repeat("b", 8000) + `","C":"` + strings.Repeat("c", 1000) + `"}`, ""},
	}
	for _, idle := range []bool{true, false} {
		for _, tc := range cases {
			name := tc.name + " with an active run"
			if idle {
				name = tc.name + " on an idle pod"
			}
			t.Run(name, func(t *testing.T) {
				svc := newPoolStubFlowService(true, flow.FlowState{StepID: "s1", Status: flow.FlowStatusRunning})
				s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
				reg := &recordingSecrets{}
				s.flowRunner.mcpDiscovery = reg
				var runA string
				if !idle {
					started := startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
					runA, _ = started["runID"].(string)
				}
				_, _, before := reg.state()

				resp := postJSON(t, srv.Client(), srv.URL+"/flow", `{"flowID":"B","runSecrets":`+tc.secrets+`}`)
				body := readAll(t, resp)
				if resp.StatusCode != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422 (%s)", resp.StatusCode, body)
				}
				if !strings.Contains(body, "invalid_run_secrets") || !strings.Contains(body, "runSecrets") {
					t.Errorf("body %s lacks the code or the field", body)
				}
				if tc.wantKey != "" && !strings.Contains(body, tc.wantKey) {
					t.Errorf("body %s does not name key %q", body, tc.wantKey)
				}
				for _, v := range []string{secretK1, big, "12345678", strings.Repeat("a", 64)} {
					if strings.Contains(body, v) {
						t.Errorf("422 body quotes a value: %s", body)
					}
				}
				cur, owner, after := reg.state()
				if len(after) != len(before) {
					t.Errorf("a refused start touched the registry: %v -> %v", before, after)
				}
				if !idle {
					if owner != runA || cur["KEY"] != secretK1 {
						t.Errorf("A's secrets changed: %v owned by %q", cur, owner)
					}
					if got := s.flowRunner.CurrentRunID(); got != runA {
						t.Errorf("current run = %q, want A %q", got, runA)
					}
				} else if s.flowRunner.Snapshot() != nil {
					t.Error("a refused start began a run")
				}
				if !idle {
					s.flowRunner.Abort()
				}
			})
		}
	}
}

func TestFlowStartAcceptsRunSecretsAtTheLimits(t *testing.T) {
	// One value of exactly 8 KiB, and a map whose encoding is exactly 16 KiB.
	m := map[string]string{"A": strings.Repeat("a", runsecrets.MaxValueBytes)}
	// {"A":"<8192>","B":"<n>"} = 2+1+3+8192+1 + 1 + 1+1+3+n+1+1 ... compute:
	// len(`{"A":"`)=6, then 8192, then `","B":"`=7, then n, then `"}`=2.
	n := runsecrets.MaxEncodedBytes - 6 - runsecrets.MaxValueBytes - 7 - 2
	m["B"] = strings.Repeat("b", n)
	body := `{"flowID":"A","runSecrets":{"A":"` + m["A"] + `","B":"` + m["B"] + `"}}`

	svc := newPoolStubFlowService(false, flow.FlowState{StepID: "s1", Status: flow.FlowStatusCompleted})
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
	s.flowRunner.mcpDiscovery = &recordingSecrets{}
	resp := postJSON(t, srv.Client(), srv.URL+"/flow", body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d (%s), want 202", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	waitFor(t, 2*time.Second, "run", func() bool { return s.flowRunner.Snapshot() == nil })
	if got := runsecrets.FromContext(svc.capturedCtx(t, 0)); len(got["A"]) != runsecrets.MaxValueBytes || len(got["B"]) != n {
		t.Errorf("run ctx secrets lengths = %d/%d", len(got["A"]), len(got["B"]))
	}
}

// A body that fails decoding after runSecrets is answered without quoting
// the value (task 1.11); so are the busy and validation refusals.
func TestFlowStartErrorRepliesNeverQuoteRunSecrets(t *testing.T) {
	svc := newPoolStubFlowService(true, flow.FlowState{StepID: "s1", Status: flow.FlowStatusRunning})
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
	reg := &recordingSecrets{}
	s.flowRunner.mcpDiscovery = reg

	for name, body := range map[string]string{
		"decode error after runSecrets": `{"runSecrets":{"KEY":"` + secretK1 + `"},"flowID": 42 }`,
		"syntax error after runSecrets": `{"runSecrets":{"KEY":"` + secretK1 + `"},"flowID":"A"` + secretK1,
		"missing flowID":                `{"runSecrets":{"KEY":"` + secretK1 + `"}}`,
	} {
		resp := postJSON(t, srv.Client(), srv.URL+"/flow", body)
		got := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", name, resp.StatusCode, got)
		}
		if strings.Contains(got, secretK1) || strings.Contains(got, "secret-K1") {
			t.Errorf("%s: reply quotes the value: %s", name, got)
		}
	}

	// Busy: run A holds the pod; B's 409 leaves A's map, owner and the
	// registry untouched.
	started := startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
	runA, _ := started["runID"].(string)
	_, _, before := reg.state()
	resp := postJSON(t, srv.Client(), srv.URL+"/flow", `{"flowID":"B","runSecrets":{"KEY":"secret-K2-value"}}`)
	got := readAll(t, resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("busy: status = %d, want 409", resp.StatusCode)
	}
	if strings.Contains(got, "secret-K2-value") || strings.Contains(got, secretK1) {
		t.Errorf("409 quotes a value: %s", got)
	}
	cur, owner, after := reg.state()
	if len(after) != len(before) || owner != runA || cur["KEY"] != secretK1 {
		t.Errorf("a 409 changed the registry: %v -> %v (%v owned by %q)", before, after, cur, owner)
	}
	s.flowRunner.Abort()
}

// Health advertises the capability; neither health, GET /flow/status nor
// the request log holds a value (tasks 1.4, 1.10).
func TestRunSecretsHealthFlagAndNoValueInStatusHealthOrLog(t *testing.T) {
	var captured syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&captured, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	svc := newPoolStubFlowService(true, flow.FlowState{StepID: "s1", Status: flow.FlowStatusRunning})
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace})
	s.flowRunner.mcpDiscovery = &recordingSecrets{}

	if ph := s.buildPoolHealth(); !ph.RunSecrets {
		t.Error("pool health does not report runSecrets: true")
	}
	startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)

	health, err := srv.Client().Get(srv.URL + "/global/health")
	if err != nil {
		t.Fatalf("GET /global/health: %v", err)
	}
	hb := readAll(t, health)
	status, err := srv.Client().Get(srv.URL + "/flow/status")
	if err != nil {
		t.Fatalf("GET /flow/status: %v", err)
	}
	sb := readAll(t, status)
	s.flowRunner.Abort()
	waitFor(t, 2*time.Second, "abort", func() bool {
		snap := s.flowRunner.Snapshot()
		return snap == nil || isTerminalStatus(snap.Status)
	})
	for name, out := range map[string]string{"health": hb, "status": sb, "log": captured.String()} {
		if strings.Contains(out, secretK1) {
			t.Errorf("%s holds the run secret: %s", name, out)
		}
	}
	if !strings.Contains(hb, `"runSecrets":true`) {
		t.Errorf("health body lacks runSecrets:true: %s", hb)
	}
}

// Recycle clears the last run's secrets if its terminal clear has not run.
func TestRecycleClearsTheLastRunsSecrets(t *testing.T) {
	svc := newPoolStubFlowService(true, flow.FlowState{StepID: "s1", Status: flow.FlowStatusRunning})
	s, srv := newPoolTestServer(t, poolTestOpts{svc: svc, bound: testWorkspace, drainGrace: time.Hour})
	reg := &recordingSecrets{}
	s.flowRunner.mcpDiscovery = reg

	startFlow(t, srv.Client(), srv.URL, `{"flowID":"A","runSecrets":{"KEY":"`+secretK1+`"}}`)
	s.flowRunner.mu.Lock()
	stateA := s.flowRunner.currentRun
	stateA.Status = flowRunCompleted // terminal, clear not yet run
	s.flowRunner.mu.Unlock()

	resp := postJSON(t, srv.Client(), srv.URL+"/flow/recycle", `{}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("recycle = %d (%s)", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	if cur, _, _ := reg.state(); cur != nil {
		t.Errorf("recycle left the secrets: %v", cur)
	}
	stateA.cancel()
}
