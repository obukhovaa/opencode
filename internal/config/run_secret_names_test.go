package config

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// Not parallel: it swaps the default slog logger and sets the environment.
func TestRunSecretNameWarnings(t *testing.T) {
	const secret = "C3_API_KEY"
	listedEnv := "OTHER_KEY, C3_API_KEY\nTHIRD_KEY"
	emptyEnv := ""
	tests := []struct {
		name  string
		env   *string // nil leaves AGENT_MCP_HEADER_ENV unset
		json  string
		paths []string
	}{
		{
			env:   &listedEnv,
			name:  "name in MCP header does not warn",
			json:  `{"mcpServers":{"c3":{"type":"http","url":"https://c3.example","headers":{"X-Api-Key":"$C3_API_KEY","Authorization":"Bearer $C3_API_KEY"}}}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "name in another field warns once with its path",
			json:  `{"agents":{"build":{"prompt":"use key $C3_API_KEY here"}}}`,
			paths: []string{"agents.build.prompt"},
		},
		{
			env:   &listedEnv,
			name:  "name in an MCP server field other than headers warns",
			json:  `{"mcpServers":{"foo":{"url":"https://x.example/?k=$C3_API_KEY","headers":{"X":"$C3_API_KEY"}}}}`,
			paths: []string{"mcpServers.foo.url"},
		},
		{
			env:   &listedEnv,
			name:  "two occurrences warn twice",
			json:  `{"agents":{"build":{"prompt":"$C3_API_KEY plus $C3_API_KEY"}},"mcpServers":{"foo":{"env":{"K":"$C3_API_KEY"}}}}`,
			paths: []string{"agents.build.prompt", "agents.build.prompt", "mcpServers.foo.env.K"},
		},
		{
			env:   &listedEnv,
			name:  "nested arrays and maps",
			json:  `{"mcpServers":{"foo":{"args":["--key","$C3_API_KEY",{"inner":["x","$C3_API_KEY"]}]}}}`,
			paths: []string{"mcpServers.foo.args[1]", "mcpServers.foo.args[2].inner[1]"},
		},
		{
			env:   &listedEnv,
			name:  "headers below another key are not MCP headers",
			json:  `{"webFetch":{"headers":{"X":"$C3_API_KEY"}}}`,
			paths: []string{"webFetch.headers.X"},
		},
		{
			env:   &listedEnv,
			name:  "braced, escaped and non-name dollars do not warn",
			json:  `{"agents":{"build":{"prompt":"$${C3_API_KEY} costs $5 or $"}}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "unlisted $HOME and a longer name do not warn",
			json:  `{"mcpServers":{"fs":{"command":"run","args":["$HOME/data","$C3_API_KEYX"]}},"hooks":{"x":"cd $CLAUDE_PROJECT_DIR"}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "listed name in hooks warns",
			json:  `{"hooks":{"PreToolUse":[{"command":"curl -H $C3_API_KEY"}]}}`,
			paths: []string{"hooks.PreToolUse[0].command"},
		},
		{
			name:  "unset AGENT_MCP_HEADER_ENV checks nothing",
			json:  `{"agents":{"build":{"prompt":"use key $C3_API_KEY here"}}}`,
			paths: nil,
		},
		{
			env:   &emptyEnv,
			name:  "empty AGENT_MCP_HEADER_ENV checks nothing",
			json:  `{"agents":{"build":{"prompt":"use key $C3_API_KEY here"}}}`,
			paths: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			if tt.env != nil {
				t.Setenv(mcpHeaderEnvVar, *tt.env)
			} else {
				t.Setenv(mcpHeaderEnvVar, "")
				os.Unsetenv(mcpHeaderEnvVar)
			}
			resetSecretNameWarnings()
			out := map[string]any{}
			if err := (envJSONDecoder{}).Decode([]byte(tt.json), out); err != nil {
				t.Fatalf("decode: %v", err)
			}
			flushSecretNameWarnings()

			var lines []string
			for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if l != "" {
					lines = append(lines, l)
				}
			}
			if len(lines) != len(tt.paths) {
				t.Fatalf("got %d warnings, want %d:\n%s", len(lines), len(tt.paths), buf.String())
			}
			for i, l := range lines {
				if !strings.Contains(l, "level=WARN") {
					t.Errorf("line %d is not a warning: %s", i, l)
				}
				if !strings.Contains(l, "path="+tt.paths[i]+" ") && !strings.HasSuffix(l, "path="+tt.paths[i]) {
					t.Errorf("line %d: want path %q: %s", i, tt.paths[i], l)
				}
				for _, leak := range []string{secret, "use key", "https://", "--key", " plus "} {
					if strings.Contains(l, leak) {
						t.Errorf("line %d leaks %q: %s", i, leak, l)
					}
				}
			}
		})
	}
}

// The scoped decoder (LoadTools) reads only a few sections and must not queue
// warnings that Load would later flush.
func TestRunSecretNameWarnings_ScopedDecoderSkips(t *testing.T) {
	t.Setenv(mcpHeaderEnvVar, "X_KEY")
	resetSecretNameWarnings()
	d := envJSONDecoder{fields: map[string]bool{"toolenv": true}}
	if err := d.Decode([]byte(`{"toolEnv":{"deny":["$X_KEY"]}}`), map[string]any{}); err != nil {
		t.Fatalf("decode: %v", err)
	}
	secretNameWarningsMu.Lock()
	n := len(secretNameWarnings)
	secretNameWarningsMu.Unlock()
	if n != 0 {
		t.Fatalf("scoped decode queued %d warnings, want 0", n)
	}
}
