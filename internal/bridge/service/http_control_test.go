package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postControl(t *testing.T, svc *Service, body string) (int, string, string) {
	t.Helper()
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	resp, err := http.Post(server.URL+"/router/control", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(raw)), resp.Header.Get("Content-Type")
}

const controlPeer = `{"channel":"external","identity":"relay","peerId":"job-1"}`

func TestRouterControl_StopTurn(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, scriptedHold(started))

	t.Run("nothing running", func(t *testing.T) {
		code, body, ctype := postControl(t, f.svc, `{"kind":"stop_turn","peer":`+controlPeer+`,"requestId":"r-1"}`)
		if code != http.StatusOK || body != `{"outcome":"nothing_running","droppedMessageIds":[]}` {
			t.Fatalf("answer = %d %s", code, body)
		}
		if !strings.HasPrefix(ctype, "application/json") {
			t.Errorf("Content-Type = %q", ctype)
		}
	})

	t.Run("a run stopped", func(t *testing.T) {
		f.push("a long question")
		recvStart(t, started)
		code, body, _ := postControl(t, f.svc, `{"kind":"stop_turn","peer":`+controlPeer+`,"requestId":"r-2"}`)
		if code != http.StatusOK {
			t.Fatalf("status = %d, body %s", code, body)
		}
		var got struct {
			Outcome           string   `json:"outcome"`
			DroppedMessageIDs []string `json:"droppedMessageIds"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil || got.Outcome != "stopped" || got.DroppedMessageIDs == nil {
			t.Fatalf("answer = %s (%v)", body, err)
		}
		var matches int
		for _, frame := range f.relay.log() {
			if frame.kind == "stopped" && frame.requestID == "r-2" && frame.outcome == "stopped" {
				matches++
			}
		}
		if matches != 1 {
			t.Fatalf("expected one stopped frame for r-2, got %+v", f.relay.log())
		}
	})
}

func TestRouterControl_Refusals(t *testing.T) {
	f := newStopFixture(t, scriptedHold(make(chan struct{}, 1)))
	tests := []struct {
		name     string
		body     string
		pool     bool
		wantCode int
		wantBody string
	}{
		{"unbound peer", `{"kind":"stop_turn","peer":{"channel":"external","identity":"relay","peerId":"nobody"},"requestId":"r"}`, false, http.StatusNotFound, `{"error":"no_binding"}`},
		{"session not owned by this pool pod", `{"kind":"stop_turn","peer":` + controlPeer + `,"requestId":"r"}`, true, http.StatusNotFound, `{"error":"no_binding"}`},
		{"unknown kind", `{"kind":"reboot","peer":` + controlPeer + `,"requestId":"r"}`, false, http.StatusBadRequest, `{"error":"unknown_kind"}`},
		{"unknown kind needs no peer", `{"kind":"reboot"}`, false, http.StatusBadRequest, `{"error":"unknown_kind"}`},
		{"no kind", `{"peer":` + controlPeer + `,"requestId":"r"}`, false, http.StatusBadRequest, `{"error":"bad_request"}`},
		{"malformed JSON", `{not json`, false, http.StatusBadRequest, `{"error":"bad_request"}`},
		{"empty body", ``, false, http.StatusBadRequest, `{"error":"bad_request"}`},
		{"no peer", `{"kind":"stop_turn","requestId":"r"}`, false, http.StatusBadRequest, `{"error":"bad_request"}`},
		{"peer without peerId", `{"kind":"stop_turn","peer":{"channel":"external","identity":"relay"},"requestId":"r"}`, false, http.StatusBadRequest, `{"error":"bad_request"}`},
		{"no request id", `{"kind":"stop_turn","peer":` + controlPeer + `}`, false, http.StatusBadRequest, `{"error":"bad_request"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f.svc.poolMode = tc.pool
			t.Cleanup(func() { f.svc.poolMode = false })
			code, body, ctype := postControl(t, f.svc, tc.body)
			if code != tc.wantCode || body != tc.wantBody {
				t.Fatalf("answer = %d %s, want %d %s", code, body, tc.wantCode, tc.wantBody)
			}
			if !strings.HasPrefix(ctype, "application/json") {
				t.Errorf("Content-Type = %q", ctype)
			}
		})
	}
	if f.relay.count("stopped") != 0 {
		t.Fatal("a refused stop sent a stopped frame")
	}
}

// Only POST is routed; the old text path is untouched.
func TestRouterControl_OnlyPost(t *testing.T) {
	f := newStopFixture(t, scriptedHold(make(chan struct{}, 1)))
	mux := http.NewServeMux()
	f.svc.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	resp, err := http.Get(server.URL + "/router/control")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /router/control = %d, want 405", resp.StatusCode)
	}
}
