package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/app"
)

type controlRouteStub struct{}

func (controlRouteStub) RegisterRoutes(mux *http.ServeMux) {
	for _, path := range []string{"/router/inbound", "/router/control"} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	}
}

// The bridge's typed control route sits behind the same basic auth as
// /router/inbound: the server password is required, any username is accepted.
func TestBridgeControlRouteRequiresThePassword(t *testing.T) {
	t.Setenv("OPENCODE_SERVER_PASSWORD", "secret")
	s := NewServer(&app.App{}, ServerOptions{Bridge: controlRouteStub{}})
	for _, path := range []string{"/router/inbound", "/router/control"} {
		t.Run(path, func(t *testing.T) {
			do := func(user, pass string, withAuth bool) int {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
				if withAuth {
					req.SetBasicAuth(user, pass)
				}
				w := httptest.NewRecorder()
				s.httpSrv.Handler.ServeHTTP(w, req)
				return w.Code
			}
			if got := do("", "", false); got != http.StatusUnauthorized {
				t.Errorf("no credentials = %d, want 401", got)
			}
			if got := do("orchestrator", "wrong", true); got != http.StatusUnauthorized {
				t.Errorf("wrong password = %d, want 401", got)
			}
			if got := do("orchestrator", "secret", true); got != http.StatusOK {
				t.Errorf("right password = %d, want 200", got)
			}
		})
	}
}
