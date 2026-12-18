package config

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/logging"
)

// Not parallel: it swaps the default slog logger and sets the environment.
func TestRunSecretNameWarnings(t *testing.T) {
	const secret = "SAMPLE_API_KEY"
	listedEnv := "OTHER_KEY, SAMPLE_API_KEY\nTHIRD_KEY"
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
			json:  `{"mcpServers":{"sample":{"type":"http","url":"https://sample.example","headers":{"X-Api-Key":"$SAMPLE_API_KEY","Authorization":"Bearer $SAMPLE_API_KEY"}}}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "name in another field warns once with its path",
			json:  `{"agents":{"build":{"prompt":"use key $SAMPLE_API_KEY here"}}}`,
			paths: []string{"agents.build.prompt"},
		},
		{
			env:   &listedEnv,
			name:  "name in an MCP server field other than headers warns",
			json:  `{"mcpServers":{"foo":{"url":"https://x.example/?k=$SAMPLE_API_KEY","headers":{"X":"$SAMPLE_API_KEY"}}}}`,
			paths: []string{"mcpServers.foo.url"},
		},
		{
			env:   &listedEnv,
			name:  "two occurrences warn twice",
			json:  `{"agents":{"build":{"prompt":"$SAMPLE_API_KEY plus $SAMPLE_API_KEY"}},"mcpServers":{"foo":{"env":{"K":"$SAMPLE_API_KEY"}}}}`,
			paths: []string{"agents.build.prompt", "agents.build.prompt", "mcpServers.foo.env.K"},
		},
		{
			env:   &listedEnv,
			name:  "nested arrays and maps",
			json:  `{"mcpServers":{"foo":{"args":["--key","$SAMPLE_API_KEY",{"inner":["x","$SAMPLE_API_KEY"]}]}}}`,
			paths: []string{"mcpServers.foo.args[1]", "mcpServers.foo.args[2].inner[1]"},
		},
		{
			env:   &listedEnv,
			name:  "headers below another key are not MCP headers",
			json:  `{"webFetch":{"headers":{"X":"$SAMPLE_API_KEY"}}}`,
			paths: []string{"webFetch.headers.X"},
		},
		{
			env:   &listedEnv,
			name:  "braced, escaped and non-name dollars do not warn",
			json:  `{"agents":{"build":{"prompt":"$${SAMPLE_API_KEY} costs $5 or $"}}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "unlisted $HOME and a longer name do not warn",
			json:  `{"mcpServers":{"fs":{"command":"run","args":["$HOME/data","$SAMPLE_API_KEYX"]}},"hooks":{"x":"cd $CLAUDE_PROJECT_DIR"}}`,
			paths: nil,
		},
		{
			env:   &listedEnv,
			name:  "listed name in hooks warns",
			json:  `{"hooks":{"PreToolUse":[{"command":"curl -H $SAMPLE_API_KEY"}]}}`,
			paths: []string{"hooks.PreToolUse[0].command"},
		},
		{
			name:  "unset AGENT_MCP_HEADER_ENV checks nothing",
			json:  `{"agents":{"build":{"prompt":"use key $SAMPLE_API_KEY here"}}}`,
			paths: nil,
		},
		{
			env:   &emptyEnv,
			name:  "empty AGENT_MCP_HEADER_ENV checks nothing",
			json:  `{"agents":{"build":{"prompt":"use key $SAMPLE_API_KEY here"}}}`,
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
			if err := (envJSONDecoder{collectSecretNames: true}).Decode([]byte(tt.json), out); err != nil {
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

// Load end to end: with AGENT_MCP_HEADER_ENV set, a listed name outside MCP
// headers is logged with its key path only; the header use is not. Not
// parallel: it sets the environment and resets the global config.
func TestRunSecretNameWarnings_Load(t *testing.T) {
	t.Setenv("OPENCODE_DEV_DEBUG", "")
	t.Setenv(mcpHeaderEnvVar, "SAMPLE_API_KEY")
	dir := writeConfig(t, `{
		"mcpServers": {
			"sample": {
				"type": "http",
				"url": "https://sample.example/mcp?k=$SAMPLE_API_KEY",
				"headers": {"Authorization": "Bearer $SAMPLE_API_KEY"}
			}
		}
	}`)

	const msg = "a name listed in AGENT_MCP_HEADER_ENV is used outside MCP server headers, where it is never resolved and stays a literal string"
	before := len(logging.List())
	if _, err := loadIsolated(t, dir); err != nil {
		t.Fatalf("Load: %v", err)
	}

	var got []logging.LogMessage
	for _, m := range logging.List()[before:] {
		if m.Message == msg {
			got = append(got, m)
		}
	}
	if len(got) != 1 {
		t.Fatalf("got %d secret-name warnings, want 1: %+v", len(got), got)
	}
	if got[0].Level != "warn" {
		t.Errorf("level = %q, want warn", got[0].Level)
	}
	var path string
	for _, a := range got[0].Attributes {
		if a.Key == "path" {
			path = a.Value
		}
		for _, leak := range []string{"SAMPLE_API_KEY", "https://", "Bearer"} {
			if strings.Contains(a.Value, leak) {
				t.Errorf("attribute %s leaks %q: %q", a.Key, leak, a.Value)
			}
		}
	}
	if path != "mcpServers.sample.url" {
		t.Errorf("path = %q, want mcpServers.sample.url", path)
	}
}

// Writeback (UpdateCfgFile -> editConfigFile) decodes the config file too and
// must never record secret-name references.
func TestRunSecretNameWarnings_WritebackSkips(t *testing.T) {
	t.Setenv(mcpHeaderEnvVar, "SAMPLE_API_KEY")
	resetSecretNameWarnings()
	data := []byte(`{"agents":{"build":{"prompt":"use $SAMPLE_API_KEY"}}}`)
	if _, _, err := editConfigFile(data, func(*Config) {}); err != nil {
		t.Fatalf("editConfigFile: %v", err)
	}
	secretNameWarningsMu.Lock()
	n := len(secretNameWarnings)
	secretNameWarningsMu.Unlock()
	if n != 0 {
		t.Fatalf("writeback queued %d warnings, want 0", n)
	}
}
