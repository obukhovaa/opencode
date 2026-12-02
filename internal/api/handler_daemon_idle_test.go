package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opencode-ai/opencode/internal/daemonmode"
)

func TestDaemonDrainAdmission(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	const token = "12345678-1234-4234-8234-1234567890ab"
	s := &Server{}
	request := func(method string) int {
		r := httptest.NewRequest(method, "/daemon/drain", bytes.NewBufferString(`{"token":"`+token+`"}`))
		w := httptest.NewRecorder()
		s.handleDaemonDrain(w, r)
		return w.Code
	}
	if !daemonmode.Process.Start() {
		t.Fatal("gate not initially open")
	}
	if code := request(http.MethodPost); code != 409 {
		t.Fatalf("reserve with active work = %d", code)
	}
	daemonmode.Process.Done()
	if code := request(http.MethodPost); code != 200 {
		t.Fatalf("reserve = %d", code)
	}
	t.Cleanup(func() { daemonmode.Process.Release(token) })
	if daemonmode.Process.Start() {
		t.Fatal("admitted work after drain")
	}
	if code := request(http.MethodDelete); code != 200 {
		t.Fatalf("release = %d", code)
	}
	if !daemonmode.Process.Idle() {
		t.Fatal("release failed")
	}
}
