package cmd

import (
	"os"
	"testing"
)

func TestMattermostActionURLBase(t *testing.T) {
	tests := []struct {
		name      string
		action    string
		registrar string
		want      string
	}{
		{
			name:      "dedicated public base overrides registrar",
			action:    " \thttps://actions.example.com///\n",
			registrar: "http://orchestrator.internal:8080",
			want:      "https://actions.example.com///",
		},
		{
			name:      "unset public base uses registrar fallback",
			registrar: " http://orchestrator.internal:8080/ ",
			want:      "http://orchestrator.internal:8080/",
		},
		{
			name:      "blank public base uses registrar fallback",
			action:    " \t\n ",
			registrar: "http://orchestrator.internal:8080",
			want:      "http://orchestrator.internal:8080",
		},
		{
			name:      "no effective base remains empty",
			action:    " ",
			registrar: "\t",
			want:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OPENCODE_BRIDGE_ACTION_URL_BASE", tt.action)
			t.Setenv("OPENCODE_BRIDGE_REGISTRAR_URL", tt.registrar)

			if got := mattermostActionURLBase(); got != tt.want {
				t.Errorf("mattermostActionURLBase() = %q, want %q", got, tt.want)
			}
			if got := os.Getenv("OPENCODE_BRIDGE_REGISTRAR_URL"); got != tt.registrar {
				t.Errorf("registrar environment changed to %q, want original value", got)
			}
		})
	}
}
