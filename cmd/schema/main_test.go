package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/redact"
)

// schemaPath is the committed artifact this generator produces. Tests read
// the committed file rather than regenerating so they assert what users
// actually get from their IDE.
const schemaPath = "../../opencode-schema.json"

func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(schemaPath))
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", schemaPath, err)
	}
	return doc
}

// enumAt walks properties.<seg>.properties.<seg>... and returns the enum
// declared at the leaf. "*" descends through a map-valued node's
// additionalProperties; "items" descends into an array's element schema.
func enumAt(t *testing.T, doc map[string]any, path ...string) []string {
	t.Helper()
	node := doc
	for i, seg := range path {
		// "*" descends through a map-valued node (agents, providers, lsp …)
		// into the schema of its values, which live under
		// additionalProperties rather than properties.
		if seg == "*" {
			child, ok := node["additionalProperties"].(map[string]any)
			if !ok {
				t.Fatalf("no additionalProperties at %v", path[:i])
			}
			node = child
			continue
		}
		// "items" descends into an array's element schema, where an enum on
		// the element (not the array) lives.
		if seg == "items" {
			child, ok := node["items"].(map[string]any)
			if !ok {
				t.Fatalf("no items at %v", path[:i])
			}
			node = child
			continue
		}
		props, ok := node["properties"].(map[string]any)
		if !ok {
			t.Fatalf("no properties at %v", path[:i])
		}
		child, ok := props[seg].(map[string]any)
		if !ok {
			t.Fatalf("no property %q at %v", seg, path[:i])
		}
		node = child
	}
	if branches, ok := node["anyOf"].([]any); ok {
		node = branches[0].(map[string]any) // original literal constraints
	}
	rawEnum, ok := node["enum"].([]any)
	if !ok {
		t.Fatalf("no enum at %v", path)
	}
	out := make([]string, 0, len(rawEnum))
	for _, v := range rawEnum {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("non-string enum entry %#v at %v", v, path)
		}
		out = append(out, s)
	}
	return out
}

// TestSchemaEnumsMatchRuntimeValidators is the gate that `make schema-check`
// cannot be: regenerating catches only an artifact that lags its generator,
// and both can be stale together against internal/config. That is exactly
// what shipped once — NormalizeToolUpdateVerbosity gained the "verbose" and
// "debug" aliases while cmd/schema/main.go kept enum ["compact","full"], so
// regeneration was a no-op and a valid .opencode.json was flagged invalid by
// every IDE.
//
// For each enum-bearing field whose runtime acceptance is decided by a Go
// validator, the schema's enum MUST equal the set of values that validator
// accepts. Both directions are checked:
//
//   - enum ⊆ accepted: the schema must not advertise a value the loader
//     rejects (users write it, it silently does nothing).
//   - accepted ⊆ enum: the loader must not accept a value the schema
//     rejects (users get a false-positive error on a working config).
//
// The second direction is probed over the enum plus a corpus of aliases a
// person might plausibly reach for. A brand-new alias outside that corpus
// would still slip through, so extend `probe` when adding one.
func TestSchemaEnumsMatchRuntimeValidators(t *testing.T) {
	doc := loadSchema(t)

	cases := []struct {
		name string
		path []string
		// accepts reports whether the runtime loader takes this value.
		accepts func(string) bool
		// probe holds non-enum values to test the accepts ⊆ enum
		// direction. Words someone might reasonably write.
		probe []string
	}{
		{
			name:    "mcpComposition.mode",
			path:    []string{"mcpComposition", "mode"},
			accepts: config.ValidMCPCompositionMode,
			probe:   []string{"automatic", "strict", "Auto", "auto ", ""},
		},
		{
			name:    "agents.dynamicFlow.flowComplexity",
			path:    []string{"agents", "*", "dynamicFlow", "flowComplexity"},
			accepts: func(v string) bool { _, ok := config.DynamicFlowLimits(v); return ok },
			probe:   []string{"xs", "s", "medium", "XXXL", "auto", " M", "M ", ""},
		},
		{
			name: "router.toolUpdateVerbosity",
			path: []string{"router", "toolUpdateVerbosity"},
			accepts: func(v string) bool {
				_, ok := bridge.NormalizeToolUpdateVerbosity(v)
				return ok
			},
			probe: []string{
				"verbose", "debug", "quiet", "silent", "off", "on",
				"all", "none", "minimal", "detailed", "compact", "full",
				"chatty", "trace", "info", "brief", "terse",
			},
		},
		{
			name: "structOutputSchemaDelivery",
			path: []string{"structOutputSchemaDelivery"},
			accepts: func(v string) bool {
				// The empty string is "unset / inherit", not a value a user
				// writes, so it is deliberately not part of the accepted set:
				// the enum should flag an explicitly empty string.
				if v == "" {
					return false
				}
				_, ok := tools.ParseSchemaDelivery(v)
				return ok
			},
			probe: []string{
				"message", "tool", "Message", "Tool", "MESSAGE",
				"messages", "tools", "inline", "prompt", "system",
				"auto", "default", "none", "off", "on",
				// Whitespace variants: the parser must not trim, or the
				// runtime would accept a value the published enum rejects.
				" message", "message ", " message ", "\tmessage", "tool ",
			},
		},
		{
			name: "agents.*.structOutputSchemaDelivery",
			path: []string{"agents", "*", "structOutputSchemaDelivery"},
			accepts: func(v string) bool {
				if v == "" {
					return false
				}
				_, ok := tools.ParseSchemaDelivery(v)
				return ok
			},
			probe: []string{
				"message", "tool", "Message", "Tool", "MESSAGE",
				"messages", "tools", "inline", "prompt", "system",
				"auto", "default", "none", "off", "on",
				// Whitespace variants: the parser must not trim, or the
				// runtime would accept a value the published enum rejects.
				" message", "message ", " message ", "\tmessage", "tool ",
			},
		},
		{
			name: "agents.*.reasoningEffort",
			path: []string{"agents", "*", "reasoningEffort"},
			accepts: func(v string) bool {
				// The loader compares case-insensitively; the schema publishes
				// the canonical lowercase spellings, so case variants are out
				// of scope here.
				return v == strings.ToLower(v) && models.IsReasoningEffort(v)
			},
			probe: []string{
				"low", "medium", "high", "xhigh", "max",
				"x-high", "extra-high", "extrahigh", "maximum", "minimal",
				"none", "off", "auto", "default", "adaptive", "ultra",
				" high", "high ",
			},
		},
		{
			name:    "customModels.wire",
			path:    []string{"customModels", "items", "wire"},
			accepts: config.IsCustomModelWire,
			probe: []string{
				"anthropic-messages", "openai-chat", "anthropic", "openai",
				"messages", "chat", "chat-completions", "openai-chat-completions",
				"converse", "responses", "Anthropic-Messages", "OPENAI-CHAT",
				" openai-chat", "openai-chat ", "",
			},
		},
		{
			name: "customModels.defaultReasoningEffort",
			path: []string{"customModels", "items", "defaultReasoningEffort"},
			accepts: func(v string) bool {
				// Same rule as agents.*.reasoningEffort: compared
				// case-insensitively, published lowercase.
				return v == strings.ToLower(v) && models.IsReasoningEffort(v)
			},
			probe: []string{"low", "medium", "high", "xhigh", "max", "none", "minimal", "maximum", " high"},
		},
		{
			name: "telemetry.redaction.mode",
			path: []string{"telemetry", "redaction", "mode"},
			accepts: func(v string) bool {
				// Empty means "unset / use the default", not something a user
				// writes, so the enum should flag an explicitly empty string.
				if v == "" {
					return false
				}
				return redact.ValidMode(redact.Mode(v))
			},
			probe: []string{
				"fingerprint", "strict", "remove", "Fingerprint", "STRICT",
				"hash", "mask", "drop", "delete", "erase", "redact", "obfuscate",
				"full", "partial", "none", "off", "on", "default",
				" strict", "strict ", "\tremove",
			},
		},
		{
			name: "telemetry.redaction.disableBuiltins",
			path: []string{"telemetry", "redaction", "disableBuiltins", "items"},
			accepts: func(v string) bool {
				for _, n := range redact.BuiltinNames() {
					if n == v {
						return true
					}
				}
				return false
			},
			probe: []string{
				"gitlab", "gitlab_pat", "GitLab-PAT", "aws", "aws-secret-access-key",
				"slack", "openai-key", "sk", "generic", "pii", "all", "*",
				" gitlab-pat", "gitlab-pat ",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enum := enumAt(t, doc, tc.path...)
			inEnum := make(map[string]bool, len(enum))
			for _, v := range enum {
				inEnum[v] = true
			}

			// enum ⊆ accepted
			for _, v := range enum {
				if !tc.accepts(v) {
					t.Errorf("schema enum advertises %q but the runtime validator rejects it; "+
						"a user writing it gets no validation error and no effect", v)
				}
			}

			// accepted ⊆ enum
			var missing []string
			for _, v := range tc.probe {
				if tc.accepts(v) && !inEnum[v] {
					missing = append(missing, v)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				t.Errorf("the runtime validator accepts %q but the schema enum %q omits them; "+
					"IDEs will flag a valid .opencode.json. Add them in cmd/schema/main.go "+
					"and run 'make schema'", missing, enum)
			}
		})
	}
}

// TestSchemaIsUpToDate is the in-test twin of `make schema-check`, so a
// plain `go test ./...` catches artifact drift even when CI is not the one
// running. It compares the committed file against a fresh generation.
func TestSchemaIsUpToDate(t *testing.T) {
	committed, err := os.ReadFile(filepath.Clean(schemaPath))
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}
	generated, err := json.MarshalIndent(generateSchema(), "", "  ")
	if err != nil {
		t.Fatalf("marshal generated schema: %v", err)
	}
	generated = append(generated, '\n')
	if string(committed) != string(generated) {
		t.Errorf("opencode-schema.json is out of date with cmd/schema/main.go. "+
			"Run 'make schema' and commit the result. (committed %d bytes, generated %d)",
			len(committed), len(generated))
	}
}

// References must work in enum leaves, nested array enums, and weakly typed
// scalar fields; the literal branch must continue to publish its constraints.
func TestSchemaEnvironmentReferences(t *testing.T) {
	doc := loadSchema(t)
	props := doc["properties"].(map[string]any)
	agentModel := props["agents"].(map[string]any)["additionalProperties"].(map[string]any)["properties"].(map[string]any)["model"].(map[string]any)
	nodes := []map[string]any{
		props["maxTurns"].(map[string]any),
		props["autoCompact"].(map[string]any),
		agentModel,
	}
	for _, node := range nodes {
		branches, ok := node["anyOf"].([]any)
		// The agent model has a third branch: config-defined model ids.
		if !ok || len(branches) < 2 {
			t.Fatal("missing interpolation alternative")
		}
		literal := branches[0].(map[string]any)
		if literal["type"] == nil {
			t.Fatal("literal validation was removed")
		}
		reference := branches[1].(map[string]any)
		pattern, err := regexp.Compile(reference["pattern"].(string))
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{"${CONFIG_VALUE}", "prefix/${CONFIG_VALUE:-fallback}"} {
			if !pattern.MatchString(value) {
				t.Fatalf("reference rejected: %q", value)
			}
		}
		for _, value := range []string{"bad", "${1BAD}", "$VALUE", "${VALUE"} {
			if pattern.MatchString(value) {
				t.Fatalf("literal accepted as a reference: %q", value)
			}
		}
	}
	// Agent model ids that match the custom pattern validate through the
	// third branch, which must agree with the runtime id check.
	branches := agentModel["anyOf"].([]any)
	if len(branches) != 3 {
		t.Fatalf("agent model has %d anyOf branches, want 3 (enum, reference, custom id)", len(branches))
	}
	custom := regexp.MustCompile(branches[2].(map[string]any)["pattern"].(string))
	for _, id := range []string{"bedrock.acme-large", "bedrock.us-acme.v1_2", "bedrock.kimi-k3.1"} {
		if !custom.MatchString(id) || !models.CustomModelIDRegexp.MatchString(id) {
			t.Fatalf("custom model id rejected: %s", id)
		}
	}
	for _, id := range []string{"bedrock.", "Bedrock.acme", "vertexai.acme", "bedrock.Acme", "bedrock.-acme", "acme"} {
		if custom.MatchString(id) || models.CustomModelIDRegexp.MatchString(id) {
			t.Fatalf("custom model id accepted: %s", id)
		}
	}
	ids := enumAt(t, doc, "agents", "*", "model")
	for _, id := range []string{
		"kimi.kimi-k3.1-pro", "kimi.kimi-k3.1-pro-highspeed",
		"bedrock.kimi-k3.1", "bedrock.us-kimi-k3.1",
		"bedrock.gpt-6.1-sol", "bedrock.us-gpt-6.1-sol",
		"bedrock.gpt-6.1-terra", "bedrock.us-gpt-6.1-terra",
	} {
		if !slices.Contains(ids, id) {
			t.Fatalf("new model absent from schema: %s", id)
		}
	}
}

// The operator's opt-in must remain both expressible and disabled by default.
func TestTelemetryMediaSchema(t *testing.T) {
	doc := loadSchema(t)
	telemetry := doc["properties"].(map[string]any)["telemetry"].(map[string]any)["properties"].(map[string]any)
	media := telemetry["media"].(map[string]any)
	if media["additionalProperties"] != false {
		t.Fatal("media must reject misspelled fields")
	}
	props := media["properties"].(map[string]any)
	if props["enabled"].(map[string]any)["default"] != false {
		t.Fatal("media must default off")
	}
	if props["agents"].(map[string]any)["items"].(map[string]any)["type"] != "string" {
		t.Fatal("agent patterns must be strings")
	}
	if props["uploadTimeoutSeconds"].(map[string]any)["anyOf"].([]any)[0].(map[string]any)["type"] != "integer" {
		t.Fatal("timeout must use integral seconds")
	}
}
