package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/redact"
)

// JSONSchemaType represents a JSON Schema type
type JSONSchemaType struct {
	Type                 string           `json:"type,omitempty"`
	Description          string           `json:"description,omitempty"`
	Properties           map[string]any   `json:"properties,omitempty"`
	Required             []string         `json:"required,omitempty"`
	AdditionalProperties any              `json:"additionalProperties,omitempty"`
	Enum                 []any            `json:"enum,omitempty"`
	Items                map[string]any   `json:"items,omitempty"`
	OneOf                []map[string]any `json:"oneOf,omitempty"`
	AnyOf                []map[string]any `json:"anyOf,omitempty"`
	Default              any              `json:"default,omitempty"`
}

// redactionModes and redactionBuiltins read the published enums straight off
// the redact package, so the schema cannot drift from what the loader accepts.
func redactionModes() []string {
	out := make([]string, 0, len(redact.Modes))
	for _, m := range redact.Modes {
		out = append(out, string(m))
	}
	return out
}

func redactionBuiltins() []string { return redact.BuiltinNames() }

func main() {
	schema := generateSchema()

	// Pretty print the schema
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(schema); err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding schema: %v\n", err)
		os.Exit(1)
	}
}

func generateSchema() map[string]any {
	schema := map[string]any{
		"$schema":     "http://json-schema.org/draft-07/schema#",
		"title":       "OpenCode Configuration",
		"description": "Configuration schema for the OpenCode application. String values support ${VAR} and ${VAR:-default} environment expansion; use $${VAR} for a literal reference.",
		"type":        "object",
		"properties":  map[string]any{},
	}

	// Add Data configuration
	schema["properties"].(map[string]any)["data"] = map[string]any{
		"type":        "object",
		"description": "Storage configuration",
		"properties": map[string]any{
			"directory": map[string]any{
				"type":        "string",
				"description": "Directory where application data is stored",
				"default":     ".opencode",
			},
		},
		"required": []string{"directory"},
	}

	// Add working directory
	schema["properties"].(map[string]any)["wd"] = map[string]any{
		"type":        "string",
		"description": "Working directory for the application",
	}

	// Add debug flags
	schema["properties"].(map[string]any)["debug"] = map[string]any{
		"type":        "boolean",
		"description": "Enable debug mode",
		"default":     false,
	}

	schema["properties"].(map[string]any)["debugLSP"] = map[string]any{
		"type":        "boolean",
		"description": "Enable LSP debug mode",
		"default":     false,
	}

	schema["properties"].(map[string]any)["contextPaths"] = map[string]any{
		"type":        "array",
		"description": "Context paths for the application",
		"items": map[string]any{
			"type": "string",
		},
		"default": []string{
			".github/copilot-instructions.md",
			".cursorrules",
			".cursor/rules/",
			"CLAUDE.md",
			"CLAUDE.local.md",
			"opencode.md",
			"opencode.local.md",
			"OpenCode.md",
			"OpenCode.local.md",
			"OPENCODE.md",
			"OPENCODE.local.md",
			"AGENTS.md",
			"AGENTS.local.md",
		},
	}

	schema["properties"].(map[string]any)["agentPaths"] = map[string]any{
		"type":        "array",
		"description": "Custom directories to scan for markdown agent definitions (*.md) at startup. Supports ~ for the home directory and relative paths (resolved against the working directory). Custom-path agents have the lowest precedence among discovery sources.",
		"items": map[string]any{
			"type": "string",
		},
	}

	schema["properties"].(map[string]any)["contextDiscovery"] = map[string]any{
		"type":        "object",
		"description": "Nested context file discovery (progressive context disclosure): a bounded walk below the working directory finds context files in subdirectories, lists them in a compact system-prompt manifest, and injects each file's body into the first tool result that touches its directory. See docs/context.md.",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Enable the discovery walk and manifest injection. Individual agents/steps can opt out with context.nested: false.",
				"default":     true,
			},
			"maxFiles": map[string]any{
				"type":        "integer",
				"description": "Maximum number of nested context files collected by the discovery walk (walk order decides which files make the cut).",
				"minimum":     1,
				"default":     100,
			},
			"maxDepth": map[string]any{
				"type":        "integer",
				"description": "Maximum directory depth below the working directory the discovery walk descends into.",
				"minimum":     1,
				"default":     8,
			},
			"maxFileBytes": map[string]any{
				"type":        "integer",
				"description": "Maximum size of a single nested context file eligible for body injection; larger files are skipped.",
				"minimum":     1,
				"default":     32768,
			},
			"maxSessionBytes": map[string]any{
				"type":        "integer",
				"description": "Total byte budget of nested context bodies injected into a single session; further injections are skipped once exhausted.",
				"minimum":     1,
				"default":     131072,
			},
		},
	}

	schema["properties"].(map[string]any)["customModels"] = customModelsSchema()

	schema["properties"].(map[string]any)["flowPaths"] = map[string]any{
		"type":        "array",
		"description": "Custom directories to scan for flow YAML definitions (*.yaml / *.yml) at startup. Supports ~ for the home directory and relative paths (resolved against the working directory). Flows discovered here get a namespaced ID <parent-dir-basename>/<file-basename> and can never shadow a built-in (slash-free) flow ID.",
		"items": map[string]any{
			"type": "string",
		},
	}

	schema["properties"].(map[string]any)["tui"] = map[string]any{
		"type":        "object",
		"description": "Terminal User Interface configuration",
		"properties": map[string]any{
			"theme": map[string]any{
				"type":        "string",
				"description": "TUI theme name",
				"default":     "opencode",
				"enum": []string{
					"opencode",
					"catppuccin",
					"dracula",
					"flexoki",
					"gruvbox",
					"monokai",
					"onedark",
					"tokyonight",
					"tron",
				},
			},
			"vimMode": map[string]any{
				"type":        "boolean",
				"description": "Enable vim-style keybindings for the chat text input",
				"default":     false,
			},
		},
	}

	// Add MCP servers
	schema["properties"].(map[string]any)["mcpServers"] = map[string]any{
		"type":        "object",
		"description": "Model Control Protocol server configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "MCP server configuration",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "Command to execute for the MCP server",
				},
				"env": map[string]any{
					"type":        "array",
					"description": "Environment variables for the MCP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"args": map[string]any{
					"type":        "array",
					"description": "Command arguments for the MCP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"type": map[string]any{
					"type":        "string",
					"description": "Type of MCP server",
					"enum":        []string{"stdio", "sse"},
					"default":     "stdio",
				},
				"url": map[string]any{
					"type":        "string",
					"description": "URL for SSE type MCP servers",
				},
				"headers": map[string]any{
					"type":        "object",
					"description": "HTTP headers for SSE type MCP servers",
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
				"peerHeader": map[string]any{
					"type":        "string",
					"description": "Name of an HTTP header carrying the chat-bridge peer id of the calling turn (sse and http servers). Replaces any static header of that name; omitted on calls not made from a bridge turn",
				},
				"peerAuthorHeader": map[string]any{
					"type":        "string",
					"description": "Name of an HTTP header carrying the platform user id of the person who wrote the inbound message of the calling turn (sse and http servers), e.g. a Slack user id. A static header of that name is always dropped; omitted on calls not made from a bridge turn. Authorization and the server's peerHeader are rejected",
				},
				"flowArgHeaders": map[string]any{
					"type":        "object",
					"description": "Map of HTTP header name to the name of a top-level job arg (sse and http servers). The arg's value is sent in that header on tool calls made under the job; a missing, empty, non-scalar or control-character value omits the header, and a static header of the same name is always dropped. Every arg named here is redacted from persisted flow state, telemetry, logs and rendered prompts. Authorization and the server's peerHeader are rejected",
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the MCP server is disabled",
					"default":     false,
				},
				"callToolTimeoutSeconds": map[string]any{
					"type":        "integer",
					"description": "Per-tool-call timeout override in seconds. Zero or omitted falls back to the built-in default (5 minutes).",
					"minimum":     0,
				},
				"callToolMaxOutputBytes": map[string]any{
					"type":        "integer",
					"description": "Cap on a single tool call's output kept in the model context, in bytes. Output beyond the cap is spilled to a temp file and replaced with a head+tail preview pointing at it. Zero or omitted uses the built-in default (50KB); a positive value raises or lowers it; a negative value disables the cap (unbounded).",
				},
				"clientIdleTimeoutSeconds": map[string]any{
					"type":        "integer",
					"description": "Seconds a connected client (for stdio: the running server process) is kept for reuse after its last call before it is closed. Zero or omitted uses the built-in default (600); a negative value disables reuse, so every call starts its own client.",
				},
			},
			"required": []string{"command"},
		},
	}

	// Add providers
	providerSchema := map[string]any{
		"type":        "object",
		"description": "LLM provider configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "Provider configuration",
			"properties": map[string]any{
				"apiKey": map[string]any{
					"type":        "string",
					"description": "API key for the provider",
				},
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the provider is disabled",
					"default":     false,
				},
				"baseURL": map[string]any{
					"type":        "string",
					"description": "Base URL for the provider instead of default one",
				},
				"headers": map[string]any{
					"type":        "object",
					"description": "Extra headers to attach to request",
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
				"metadata": map[string]any{
					"type":        "object",
					"description": "Metadata key-value pairs attached to every LLM API request body. Keys are built-in identifiers (sessionId, userId, tags) that OpenCode resolves at runtime. Values are the field names used in the metadata object sent to the API.",
					"properties": map[string]any{
						"sessionId": map[string]any{
							"type":        "string",
							"description": "Field name for the session ID in the metadata object. The value is resolved from the current session context.",
						},
						"userId": map[string]any{
							"type":        "string",
							"description": "Field name for the user ID in the metadata object. The value is read from OPENCODE_USER_ID env var, telemetry.userId config, or auto-generated as UUID at startup.",
						},
						"tags": map[string]any{
							"type":        "string",
							"description": "Field name for the tags array in the metadata object. Tags are resolved from telemetry.tags config and can be extended dynamically at runtime.",
						},
					},
					"additionalProperties": false,
				},
			},
		},
	}

	// Add known providers
	knownProviders := []string{
		string(models.ProviderAnthropic),
		string(models.ProviderOpenAI),
		string(models.ProviderGemini),
		string(models.ProviderBedrock),
		string(models.ProviderVertexAI),
		string(models.ProviderYandexCloud),
		string(models.ProviderKimi),
	}

	providerSchema["additionalProperties"].(map[string]any)["properties"].(map[string]any)["provider"] = map[string]any{
		"type":        "string",
		"description": "Provider type",
		"enum":        knownProviders,
	}

	schema["properties"].(map[string]any)["providers"] = providerSchema

	// Add agents
	agentSchema := map[string]any{
		"type":        "object",
		"description": "Agent configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "Agent configuration",
			"properties": map[string]any{
				"model": map[string]any{
					"type":        "string",
					"description": "Model ID for the agent",
				},
				"maxTokens": map[string]any{
					"type":        "integer",
					"description": "Maximum tokens for the agent",
					"minimum":     1,
				},
				"reasoningEffort": map[string]any{
					"type":        "string",
					"description": "Reasoning effort for models that support it (OpenAI, Anthropic). 'xhigh' and 'max' are only available for models with extra-high / maximum thinking support; elsewhere they fall back to 'high'.",
					"enum":        []string{"low", "medium", "high", "xhigh", "max"},
				},
				"mode": map[string]any{
					"type":        "string",
					"description": "Agent mode: 'agent' for primary agents, 'subagent' for agents invoked by task tool",
					"enum":        []string{"agent", "subagent"},
				},
				"name": map[string]any{
					"type":        "string",
					"description": "Display name for the agent",
				},
				"description": map[string]any{
					"type":        "string",
					"description": "Description of the agent's purpose",
				},
				"prompt": map[string]any{
					"type":        "string",
					"description": "Custom system prompt for the agent",
				},
				"langfusePromptPath": map[string]any{
					"type":        "string",
					"description": "Path of a prompt in Langfuse Prompt Management to use as this agent's system prompt, instead of an inline 'prompt'. Slashes render as folders in the Langfuse UI. Mutually exclusive with 'prompt'. Requires telemetry.langfuse.prompts.enabled.",
				},
				"langfusePromptLabel": map[string]any{
					"type":        "string",
					"description": "Langfuse label to resolve for langfusePromptPath (e.g. 'staging'). Defaults to telemetry.langfuse.prompts.label, itself defaulting to 'production'. Only valid alongside langfusePromptPath.",
				},
				"color": map[string]any{
					"type":        "string",
					"description": "Badge color for subagent display (e.g., 'blue', 'orange', 'primary', 'warning')",
				},
				"hidden": map[string]any{
					"type":        "boolean",
					"description": "Whether the agent is hidden from TUI agent switching",
					"default":     false,
				},
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the agent is disabled and excluded from the registry entirely",
					"default":     false,
				},
				"permission": map[string]any{
					"type":        "object",
					"description": "Agent-specific permission overrides. Keys are tool names (e.g., 'bash', 'edit', 'skill'), values are either a simple action string or an object with glob-pattern keys",
					"additionalProperties": map[string]any{
						"anyOf": []map[string]any{
							{
								"type":        "string",
								"description": "Simple permission action",
								"enum":        []string{"allow", "deny", "ask"},
							},
							{
								"type":        "object",
								"description": "Granular permission patterns (glob-pattern keys to action values)",
								"additionalProperties": map[string]any{
									"type": "string",
									"enum": []string{"allow", "deny", "ask"},
								},
							},
						},
					},
				},
				"maxTurns": map[string]any{
					"type":        "integer",
					"description": "Maximum number of tool-use turns per request for this agent. Default is 100.",
					"minimum":     1,
				},
				"structOutputSchemaDelivery": map[string]any{
					"type":        "string",
					"description": "Where this agent's struct_output JSON Schema is placed in the request. 'message' (default) keeps the struct_output tool definition invariant and ships the schema in the message tail, so consecutive flow steps of one agent share a cached prompt prefix. 'tool' splays the schema into the tool's parameters (pre-GENAI-325 behavior). Overrides the top-level setting.",
					"enum":        []string{"message", "tool"},
				},
				"tools": map[string]any{
					"type":        "object",
					"description": "Tool deny-list: keys are tool names or wildcard patterns, values enable/disable them. Unmentioned tools stay ENABLED, so a tool added later is granted automatically. Mutually exclusive with 'allowTools'.",
					"additionalProperties": map[string]any{
						"type":        "boolean",
						"description": "Whether the tool is enabled for this agent",
					},
				},
				"allowTools": map[string]any{
					"type":        "array",
					"description": "Tool allow-list: the agent gets exactly these tools and nothing else, so a tool added to the harness later is not granted until it is listed. Entries are exact tool names or wildcard patterns using the same case-sensitive matching as 'tools' keys (e.g. \"gitlab_*\"); a single \"*\" entry allows everything. Engine-injected tools are not implicit — list 'struct_output' if the agent has an output schema and 'toolsearch' if it sets deferredTools. A bare \"*\" does not opt in to default-deny tools (croncreate/crondelete/cronlist/heartbeat); name those explicitly. Mutually exclusive with 'tools'.",
					"items": map[string]any{
						"type": "string",
					},
				},
				"deferredTools": map[string]any{
					"type":        "object",
					"description": "Tool name patterns (exact or wildcard, case-insensitive) whose schemas are deferred: excluded from the request payload until discovered via the toolsearch tool (or Anthropic server-side tool search on models that support it). Only enabled tools can be deferred; 'toolsearch' and 'struct_output' are never deferrable. Keys use the same wildcard matching as 'tools' (e.g. {\"jira_*\": true}).",
					"additionalProperties": map[string]any{
						"type":        "boolean",
						"description": "Whether tools matching this pattern are deferred",
					},
				},
				"parallelToolUse": map[string]any{
					"type":        "boolean",
					"description": "Whether to enable parallel tool execution for this agent. When true (default), independent tool calls run concurrently. Set to false to force sequential execution.",
					"default":     true,
				},
				"skills": map[string]any{
					"type":        "array",
					"description": "List of skill names to preload into the agent's system prompt at startup. Skills are injected as <skill_content> blocks. Only skills not explicitly denied by permissions are injected. Variable substitution and shell markup are not expanded for preloaded skills.",
					"items": map[string]any{
						"type": "string",
					},
				},
				"taskBudget": map[string]any{
					"type":        "integer",
					"description": "Advisory token budget for the full agentic loop (minimum 20000). Only supported by models with SupportsTaskBudget. The budget is carried across compaction via the remaining field.",
					"minimum":     20000,
				},
				"compactionThreshold": map[string]any{
					"type":             "number",
					"description":      "Fraction of the model's context window, in (0, 1], at which this agent's sessions auto-compact (default 0.95). A flow step's compact.threshold overrides it; the top-level autoCompact flag still decides whether compaction runs at all. Out-of-range values are ignored with a warning.",
					"exclusiveMinimum": 0,
					"maximum":          1,
				},
				"summarizerMaxInputTokens": map[string]any{
					"type":        "integer",
					"description": "Cap, in estimated tokens, on the history this agent's compaction sends the summarizer (the transcript since the previous summary; the oldest messages are dropped first). The budget is min(0.9 x summarizer context window, this value). Precedence: the agent's frontmatter value, then agents.<id>, then agents.summarizer, so set on the summarizer agent it applies to every agent without its own value. Unset means only the summarizer's own context window limits it.",
					"minimum":     1,
				},
				"answerBeforeQuestion": map[string]any{
					"type":        "boolean",
					"description": "Hold back a 'question' call without a 'message' whenever another tool call since the user's message has no visible answer after it. The call is not shown; the model gets a non-error result telling it to call 'question' again with its answer in 'message', which the user sees above the question. At most 3 hold-backs since the user last saw an answer, then the call is dropped and a warning logged; another call without 'message' after a drop ends the turn. Skipped where questions are auto-answered. Flow steps inherit it from their agent.",
					"default":     false,
				},
				"toolCallTimeoutSeconds": map[string]any{
					"type":        "integer",
					"description": "Bound, in seconds, on one tool call in this agent's loop. Past it the call is cancelled and abandoned and the model receives an error result. task, question and bash are exempt; an MCP tool gets at least its server's callToolTimeoutSeconds plus 60 s. 0 disables the bound. Unset inherits the top-level toolCallTimeoutSeconds.",
					"minimum":     0,
				},
				"dynamicFlow": map[string]any{
					"type": "object", "description": "Opt-in persistent dynamic flows for primary agents.",
					"additionalProperties": false,
					"properties": map[string]any{
						"enabled":        map[string]any{"type": "boolean", "default": false, "description": "Enable dynamic planning and the flow tool."},
						"flowComplexity": map[string]any{"type": "string", "enum": []string{"XS", "S", "M", "L", "XL", "XXL"}, "description": "Fixed resource ceiling. Omit to let the builder choose."},
						"namedFlows":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "uniqueItems": true, "description": "Exact IDs of named flows this primary agent may list, run or resume. Omit for unrestricted named flows; an empty list denies all named flows. Generated flows and standalone CLI/API execution are unchanged."},
					},
				},
				"selfCompact": map[string]any{
					"type":        "object",
					"description": "Lets this primary agent compact its own session through the compact_session tool: the agent calls it when it has finished a task, and the session is summarized right after that turn ends (or, if that did not happen, before the next turn's first model call). The tool's keep notes are carried into the summary verbatim. Independent of autoCompact; the auto-compaction threshold stays in place as the safety net. Also settable in agent markdown frontmatter.",
					"properties": map[string]any{
						"enabled": map[string]any{
							"type":        "boolean",
							"description": "Register the compact_session tool for this agent. The agent's tools/allowTools can still exclude it.",
							"default":     false,
						},
						"minTokens": map[string]any{
							"type":        "integer",
							"description": "Floor on the session's context size, in tokens, counted as auto-compaction counts it. A call below it returns \"skipped\" and compacts nothing. 0 or unset means no floor; negative values are ignored with a warning.",
							"minimum":     0,
						},
					},
				},
				"maxParallelTasks": map[string]any{
					"type":        "integer",
					"description": "Hard cap on task-tool subagents (sync and async) running concurrently anywhere in a session rooted at this agent, enforced across turns, not just within one. 0 (default) is unlimited. Only the session's root run can put a cap in place; a subagent's own value is ignored once its root has one, so nesting cannot multiply the limit. A dynamic/named flow's own parallel-subagent limit always wins over this setting. Negative values are ignored with a warning.",
					"minimum":     0,
				},
				"context": map[string]any{
					"type":        "object",
					"description": "Scoped context files for this agent's system prompt. Declared paths replace (default) or append to the global contextPaths. Path entries support the ${agent}, ${flow.id}, ${flow.step}, and ${env.VAR} template tokens and must resolve inside the working directory. See docs/context.md.",
					"properties": map[string]any{
						"paths": map[string]any{
							"type":        "array",
							"description": "Context file paths relative to the working directory. A trailing slash recurses into the directory.",
							"items": map[string]any{
								"type": "string",
							},
						},
						"mode": map[string]any{
							"type":        "string",
							"description": "How the declared paths combine with lower-precedence layers: 'replace' discards them, 'append' concatenates after them. An unrecognized value falls back to append with a warning.",
							"enum":        []string{"replace", "append"},
							"default":     "replace",
						},
						"nested": map[string]any{
							"type":        "boolean",
							"description": "Opt out of nested-context manifest and body injection for this agent when false.",
							"default":     true,
						},
					},
				},
			},
			"required": []string{"model"},
			// tools and allowTools are two gating models, not a refinement of
			// one another, so a config naming both is rejected here as well as
			// at load time — the editor catches it before the boot does.
			"not": map[string]any{
				"required": []string{"tools", "allowTools"},
			},
		},
	}

	// Add model enum
	modelEnum := []string{}
	for modelID, info := range models.SupportedModels {
		if info.Provider != models.ProviderLocal {
			modelEnum = append(modelEnum, string(modelID))
		}
	}
	sort.Slice(modelEnum, func(i, j int) bool {
		mi := models.SupportedModels[models.ModelID(modelEnum[i])]
		mj := models.SupportedModels[models.ModelID(modelEnum[j])]
		if mi.Provider != mj.Provider {
			return mi.Provider < mj.Provider
		}
		return mi.Name < mj.Name
	})
	agentSchema["additionalProperties"].(map[string]any)["properties"].(map[string]any)["model"].(map[string]any)["enum"] = modelEnum

	// Add specific agent properties
	agentProperties := map[string]any{}
	knownAgents := []string{
		string(config.AgentCoder),
		string(config.AgentExplorer),
		string(config.AgentDescriptor),
		string(config.AgentSummarizer),
		string(config.AgentWorkhorse),
		string(config.AgentHivemind),
	}

	for _, agentName := range knownAgents {
		agentProperties[agentName] = map[string]any{
			"$ref": "#/definitions/agent",
		}
	}

	// Create a combined schema that allows both specific agents and additional ones
	combinedAgentSchema := map[string]any{
		"type":                 "object",
		"description":          "Agent configurations",
		"properties":           agentProperties,
		"additionalProperties": agentSchema["additionalProperties"],
	}

	schema["properties"].(map[string]any)["agents"] = combinedAgentSchema
	schema["definitions"] = map[string]any{
		"agent": agentSchema["additionalProperties"],
	}

	// Add LSP configuration
	schema["properties"].(map[string]any)["lsp"] = map[string]any{
		"type":        "object",
		"description": "Language Server Protocol configurations. Built-in servers are auto-detected; use this to override, disable, or add custom servers.",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "LSP configuration for a language server",
			"properties": map[string]any{
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the LSP server is disabled",
					"default":     false,
				},
				"command": map[string]any{
					"type":        "string",
					"description": "Command to execute for the LSP server",
				},
				"args": map[string]any{
					"type":        "array",
					"description": "Command arguments for the LSP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"extensions": map[string]any{
					"type":        "array",
					"description": "File extensions this LSP server should handle (e.g., [\".go\", \".mod\"])",
					"items": map[string]any{
						"type": "string",
					},
				},
				"env": map[string]any{
					"type":        "object",
					"description": "Environment variables to set when starting the LSP server",
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
				"initialization": map[string]any{
					"type":        "object",
					"description": "Initialization options sent to the LSP server during the initialize request. Options vary by server.",
				},
			},
		},
	}

	// Add disableLSPDownload flag
	schema["properties"].(map[string]any)["disableLSPDownload"] = map[string]any{
		"type":        "boolean",
		"description": "Disable automatic downloading and installation of LSP servers. Can also be set via OPENCODE_DISABLE_LSP_DOWNLOAD environment variable.",
		"default":     false,
	}

	// Add tool environment deny list
	schema["properties"].(map[string]any)["toolEnv"] = map[string]any{
		"type":        "object",
		"description": "Environment variables that the processes opencode starts (bash, background bash, monitor, CLI tools, hooks, stdio MCP and LSP servers) must not inherit. OPENCODE_SERVER_PASSWORD, OPENCODE_BRIDGE_REGISTRAR_PASSWORD and OPENCODE_MYSQL_DSN are always denied. opencode itself still reads denied variables.",
		"properties": map[string]any{
			"deny": map[string]any{
				"type":        "array",
				"description": "Extra variable names to remove, matched case-sensitively; an entry with *, ? or [ is a shell-style glob over the whole name (e.g. \"AWS_SECRET_*\"). Unioned with the built-ins and the comma-separated OPENCODE_TOOL_ENV_DENY environment variable; nothing can remove a built-in. A value written into one child's own config (an MCP or LSP server's env, a literal in a CLI tool's env.set) is still passed to that child.",
				"items": map[string]any{
					"type": "string",
				},
			},
		},
	}

	// Add shell configuration
	schema["properties"].(map[string]any)["shell"] = map[string]any{
		"type":        "object",
		"description": "Shell configuration for the bash tool",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the shell executable",
			},
			"args": map[string]any{
				"type":        "array",
				"description": "Arguments to pass to the shell",
				"items": map[string]any{
					"type": "string",
				},
				"default": []string{"-l"},
			},
			"interactive": map[string]any{
				"type":        "array",
				"description": "Additional programs that need a real terminal. A TUI shell-mode (`!`) command leading with one of these is handed the terminal instead of having its output captured, so it can prompt for a password or run full-screen. Extends the built-in list (sudo, ssh, vim, less, psql, ...); matched case-insensitively against the leading program name. Prefix any command with `!!` to force the same handoff without configuring it.",
				"items": map[string]any{
					"type": "string",
				},
			},
		},
	}

	// Add autoCompact flag
	schema["properties"].(map[string]any)["autoCompact"] = map[string]any{
		"type":        "boolean",
		"description": "Enable automatic compaction of session history",
		"default":     true,
	}

	// Add session provider configuration
	schema["properties"].(map[string]any)["sessionProvider"] = map[string]any{
		"type":        "object",
		"description": "Session storage provider configuration",
		"properties": map[string]any{
			"type": map[string]any{
				"type":        "string",
				"description": "Type of session storage provider",
				"enum":        []string{"sqlite", "mysql"},
				"default":     "sqlite",
			},
			"mysql": map[string]any{
				"type":        "object",
				"description": "MySQL-specific configuration",
				"properties": map[string]any{
					"dsn": map[string]any{
						"type":        "string",
						"description": "MySQL Data Source Name (DSN) connection string",
					},
					"host": map[string]any{
						"type":        "string",
						"description": "MySQL server host",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "MySQL server port",
						"default":     3306,
					},
					"database": map[string]any{
						"type":        "string",
						"description": "MySQL database name",
					},
					"username": map[string]any{
						"type":        "string",
						"description": "MySQL username",
					},
					"password": map[string]any{
						"type":        "string",
						"description": "MySQL password",
					},
					"maxConnections": map[string]any{
						"type":        "integer",
						"description": "Maximum number of open connections",
						"default":     10,
					},
					"maxIdleConnections": map[string]any{
						"type":        "integer",
						"description": "Maximum number of idle connections",
						"default":     5,
					},
					"connectionTimeout": map[string]any{
						"type":        "integer",
						"description": "Connection timeout in seconds",
						"default":     30,
					},
				},
			},
		},
	}

	// Add session cleanup configuration
	schema["properties"].(map[string]any)["sessionCleanup"] = map[string]any{
		"type":        "object",
		"description": "Session cleanup configuration for removing old sessions",
		"properties": map[string]any{
			"maxAge": map[string]any{
				"type":        "string",
				"description": "Maximum age of sessions before they are eligible for cleanup. Supports Go duration strings (e.g. \"720h\") plus \"d\" for days and \"y\" for years. Examples: \"720h\", \"30d\", \"1y\". Defaults to \"30d\" (720h).",
				"default":     "30d",
			},
		},
		"additionalProperties": false,
	}

	// Add background-task configuration
	schema["properties"].(map[string]any)["backgroundTasks"] = map[string]any{
		"type":        "object",
		"description": "Background-task lifecycle policy",
		"properties": map[string]any{
			"stallThreshold": map[string]any{
				"type":        "string",
				"description": "How long an async subagent task may persist no new message on its own session before the runtime treats it as stalled and kills it, letting the step complete instead of parking until the flow deadline. Go duration string; \"0\" or any non-positive value disables detection. MUST exceed the largest single tool-call budget in the deployment (bash foreground hard cap 10m; MCP per-call budget 5m by default, raisable without limit via mcpServers.<name>.callToolTimeoutSeconds) or healthy subagents are killed mid-call. Applies to subagent tasks only — bash and monitor tasks are process-backed and a monitor is supposed to sit silent until its pattern matches. Defaults to \"30m\".",
				"default":     "30m",
			},
		},
		"additionalProperties": false,
	}

	schema["properties"].(map[string]any)["mcpComposition"] = map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"description":          "Bounded MCP read composition. Requires an agent to grant the exact mcp_compose tool name.",
		"properties": map[string]any{
			"mode": map[string]any{
				"type": "string", "enum": []string{config.MCPCompositionAllowlist, config.MCPCompositionAuto}, "default": config.MCPCompositionAllowlist,
				"description": "allowlist requires exact reviewed readTools. auto also accepts already-granted MCP tools explicitly annotated read-only by configured servers.",
			},
			"readTools": map[string]any{
				"type": "array", "uniqueItems": true, "default": []string{},
				"description": "Exact operator-reviewed read-only MCP tool names. Empty disables composition in allowlist mode. An explicit false read-only annotation always vetoes eligibility.",
				"items":       map[string]any{"type": "string", "minLength": 1, "maxLength": 256, "pattern": `^[^\s\x00-\x1F\x7F*?\[\]{}]+$`},
			},
		},
	}

	schema["properties"].(map[string]any)["memory"] = map[string]any{
		"type":        "object",
		"description": "Project memory reminders and a bounded index, using existing file tools.",
		"properties": map[string]any{
			"enabled":   map[string]any{"type": "boolean", "default": false},
			"directory": map[string]any{"type": "string", "default": "~/.agents/memory", "description": "Shared project-memory filesystem root; existing file permissions apply. A non-empty AGENTS_MEMORY_HOME environment variable overrides it."},
			"projectID": map[string]any{"type": "string", "description": "Explicit current-workspace identity; otherwise derived from origin or the local directory. Does not restrict access to other projects under directory."},
		},
		"additionalProperties": false,
	}

	// Add skills configuration
	schema["properties"].(map[string]any)["skills"] = map[string]any{
		"type":        "object",
		"description": "Skills configuration",
		"properties": map[string]any{
			"paths": map[string]any{
				"type":        "array",
				"description": "Custom paths to search for skills (supports ~ for home directory and relative paths)",
				"items": map[string]any{
					"type": "string",
				},
			},
			"maxDescriptionChars": map[string]any{
				"type":        "integer",
				"description": "Truncate each skill's description to this many characters in the skill tool's <available_skills> listing. Skill metadata is preloaded into every request, so a large inventory with unabridged descriptions costs tens of thousands of tokens of tool schema. Truncation keeps the head of the description, so front-load trigger terms. 0 disables truncation.",
				"minimum":     0,
				"default":     config.DefaultSkillMaxDescriptionChars,
			},
			"maxListingChars": map[string]any{
				"type":        "integer",
				"description": "Cap the whole <available_skills> listing at this many characters. Skills past the cap are omitted (alphabetically last first, so the result is reproducible) and the listing reports how many. Omitted skills remain loadable by name. 0 (default) means unbounded — prefer per-agent permission.skill rules, which shrink the listing without hiding anything.",
				"minimum":     0,
				"default":     0,
			},
		},
	}

	// Add per-run listing scope (docs/skills.md)
	listingScopePatterns := func(what string) map[string]any {
		return map[string]any{
			"type":        "array",
			"description": "Path globs, relative to the working directory, of the " + what + " listed in full during a flow run; every other permitted one is listed by name only and stays usable by name. `*` matches within a path segment, `**` across segments. Patterns may use ${args.<path>} tokens resolved from the run's args; a list with an unresolved token does not apply.",
			"items": map[string]any{
				"type": "string",
			},
		}
	}
	schema["properties"].(map[string]any)["listingScope"] = map[string]any{
		"type":        "object",
		"description": "Scope the skill tool's skill listing and the task tool's subagent listing to what a flow run is about. Applies only to flow-step agents and the subagents they spawn; other sessions keep full listings. See docs/skills.md.",
		"properties": map[string]any{
			"skills":    listingScopePatterns("skills (matched against each SKILL.md location)"),
			"subagents": listingScopePatterns("subagent types (matched against each agent definition file; agents defined in .opencode.json are always listed in full)"),
		},
		"additionalProperties": false,
	}

	// Add workspace CLI tools configuration (docs/cli-tools.md)
	schema["properties"].(map[string]any)["cliTools"] = map[string]any{
		"type":        "object",
		"description": "Workspace-defined CLI tools: declarative manifests (.agents/tools/<name>.yaml, .opencode/tools/, ~/.config/opencode/tools, ~/.agents/tools) that wrap a host binary as a first-class tool executed argv-only (no shell). Agents receive a tool only when they name it in `tools`/`allowTools` (manifest `grant: explicit`, the default). See docs/cli-tools.md.",
		"properties": map[string]any{
			"paths": map[string]any{
				"type":        "array",
				"description": "Extra directories scanned (non-recursively) for *.yaml / *.yml / *.json manifests after the project and global locations. Supports ~ for the home directory and relative paths (resolved against the working directory).",
				"items": map[string]any{
					"type": "string",
				},
			},
			"disabled": map[string]any{
				"type":        "boolean",
				"description": "Turn the feature off: no manifest is read and no CLI tool is built. OPENCODE_DISABLE_CLI_TOOLS=true is the environment equivalent.",
				"default":     false,
			},
			"timeout": map[string]any{
				"type":        []string{"string", "integer"},
				"description": "Per-call timeout a manifest inherits when it sets no `timeout`: a Go duration (\"90s\", \"2m\") or a number of seconds. Built-in default 2m. OPENCODE_CLI_TOOLS_TIMEOUT overrides it. Applied identically by the native tools and by `opencode tools serve`.",
			},
			"maxTimeout": map[string]any{
				"type":        []string{"string", "integer"},
				"description": "Cap on the per-call `timeout` parameter for manifests that set no `maxTimeout`; same format. Built-in default 10m, never below `timeout`. OPENCODE_CLI_TOOLS_MAX_TIMEOUT overrides it.",
			},
			"maxOutputBytes": map[string]any{
				"type":        "integer",
				"description": "Output cap a manifest inherits when it sets no `maxOutputBytes`: a positive value caps the bytes kept in the model context (the rest is spilled to a file and replaced by a head+tail preview, as for webFetch.maxOutputBytes and an MCP server's callToolMaxOutputBytes); a negative value disables the cap; zero or omitted keeps the built-in 51200. OPENCODE_CLI_TOOLS_MAX_OUTPUT_BYTES overrides it.",
			},
		},
		"additionalProperties": false,
	}

	// Add web search configuration
	schema["properties"].(map[string]any)["webSearch"] = map[string]any{
		"type":        "object",
		"description": "Web search provider configuration",
		"properties": map[string]any{
			"providers": map[string]any{
				"type":        "object",
				"description": "Search provider configurations keyed by provider name",
				"additionalProperties": map[string]any{
					"type":        "object",
					"description": "Search provider configuration",
					"properties": map[string]any{
						"baseUrl": map[string]any{
							"type":        "string",
							"description": "Full URL to POST search queries to",
						},
						"apiKey": map[string]any{
							"type":        "string",
							"description": "API key for the provider. Supports 'env:VAR_NAME' syntax. Falls back to LOCAL_ENDPOINT_API_KEY env var.",
						},
						"description": map[string]any{
							"type":        "string",
							"description": "Human-readable description shown to the LLM to help select the right provider",
						},
					},
					"required": []string{"baseUrl"},
				},
			},
		},
	}

	// Add web fetch configuration
	schema["properties"].(map[string]any)["webFetch"] = map[string]any{
		"type":        "object",
		"description": "Web fetch tool configuration",
		"properties": map[string]any{
			"maxOutputBytes": map[string]any{
				"type":        "integer",
				"description": "Cap, in bytes, on the content a single webfetch call keeps in the model context. Content over the cap is saved in full to a temp file and replaced by a head+tail preview naming that file, which the agent explores with grep/read. A positive value sets the cap; a negative value disables it (unbounded); 0 or omitted uses the built-in default of 51200 (50KB).",
				"default":     51200,
			},
		},
	}

	// Add maxTurns at the top level (CLI override)
	schema["properties"].(map[string]any)["maxTurns"] = map[string]any{
		"type":        "integer",
		"description": "Global maximum number of agent tool-use turns per request. When set, overrides per-agent maxTurns. Also settable via --max-turns CLI flag.",
		"minimum":     1,
	}

	schema["properties"].(map[string]any)["toolCallTimeoutSeconds"] = map[string]any{
		"type":        "integer",
		"description": "Default bound, in seconds, on one tool call in the agent loop (agents.<id>.toolCallTimeoutSeconds overrides it). Past it the call is cancelled and abandoned and the model receives an error result. task, question and bash are exempt; an MCP tool gets at least its server's callToolTimeoutSeconds plus 60 s. 0 disables the bound.",
		"minimum":     0,
		"default":     1200,
	}

	// Add structOutputSchemaDelivery at the top level (per-agent overrides it)
	schema["properties"].(map[string]any)["structOutputSchemaDelivery"] = map[string]any{
		"type":        "string",
		"description": "Where a flow step's struct_output JSON Schema is placed in the request. 'message' (default) keeps the struct_output tool definition invariant and ships the schema in the message tail, so consecutive flow steps of one agent share a cached prompt prefix. 'tool' splays the schema into the tool's parameters (pre-GENAI-325 behavior). Overridable per agent.",
		"enum":        []string{"message", "tool"},
	}

	// Add telemetry configuration
	schema["properties"].(map[string]any)["telemetry"] = map[string]any{
		"type":        "object",
		"description": "Telemetry configuration for identifying requests. Values are used by provider metadata resolution.",
		"properties": map[string]any{
			"userId": map[string]any{
				"type":        "string",
				"description": "User identifier attached to LLM requests. Takes precedence over auto-generated UUID but is overridden by OPENCODE_USER_ID env var.",
			},
			"tags": map[string]any{
				"type":        "array",
				"description": "Static tags attached to every LLM request when the provider metadata has a tags field configured. Useful for environment labels (e.g., 'prod', 'dev', 'team-a').",
				"items": map[string]any{
					"type": "string",
				},
			},
			"defaultTags": map[string]any{
				"type":        "array",
				"description": "List of predefined tag keys that OpenCode will automatically add to metadata. Supported keys: 'agent'. When set, only listed tag keys are included in dynamic metadata tags.",
				"items": map[string]any{
					"type": "string",
					"enum": []string{"agent"},
				},
			},
			"langfuse": map[string]any{
				"type":        "object",
				"description": "Langfuse observability integration. When enabled, traces and generations are sent directly to Langfuse for LLM observability.",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable Langfuse tracing",
						"default":     false,
					},
					"publicKey": map[string]any{
						"type":        "string",
						"description": "Langfuse public key. Supports 'env:VAR_NAME' syntax. Falls back to LANGFUSE_PUBLIC_KEY env var.",
					},
					"secretKey": map[string]any{
						"type":        "string",
						"description": "Langfuse secret key. Supports 'env:VAR_NAME' syntax. Falls back to LANGFUSE_SECRET_KEY env var.",
					},
					"baseURL": map[string]any{
						"type":        "string",
						"description": "Langfuse host URL. Supports 'env:VAR_NAME' syntax. Falls back to LANGFUSE_BASE_URL env var, then https://cloud.langfuse.com.",
					},
					// No "pattern" or "maxLength" on environment: a config may
					// legitimately hold a "$VAR" placeholder that the deployment
					// substitutes before opencode reads the file, and IDEs would
					// flag it. internal/langfuse enforces the rule at runtime.
					"environment": map[string]any{
						"type":        "string",
						"description": "Langfuse trace environment every exported span is filed under (e.g. 'dev', 'prod'). Supports 'env:VAR_NAME' syntax. Falls back to LANGFUSE_TRACING_ENVIRONMENT env var; with neither set, opencode adds no environment and Langfuse uses its 'default' environment unless OTEL_RESOURCE_ATTRIBUTES sets one. Langfuse's rule: lowercase letters, digits, '-' and '_' only, at most 40 characters, must not start with 'langfuse'. An invalid value is dropped with a warning and tracing stays enabled.",
					},
					"prompts": map[string]any{
						"type":        "object",
						"description": "Langfuse Prompt Management. When enabled, flow steps and agent types may reference a prompt stored in Langfuse (langfusePromptPath) instead of inlining its text, so wording changes ship from the Langfuse UI with no deploy. Independent of tracing: this may be enabled while telemetry.langfuse.enabled is false. Uses the same credentials and baseURL.",
						"properties": map[string]any{
							"enabled": map[string]any{
								"type":        "boolean",
								"description": "Enable Langfuse prompt management. When false (default), a langfusePromptPath reference fails to resolve.",
								"default":     false,
							},
							"label": map[string]any{
								"type":        "string",
								"description": "Default Langfuse label resolved for references that do not name one. Defaults to 'production'. Avoid 'latest' — it moves on every save, so an unfinished edit would reach a running flow immediately.",
								"default":     "production",
							},
							"cacheTTL": map[string]any{
								"type":        "string",
								"description": "How long a resolved prompt is reused before re-fetching, as a Go duration string (e.g. '60s', '5m'). Defaults to '60s'. This is the upper bound on how long a Langfuse UI edit takes to reach a running process for flow steps and subagents; primary agents (mode: agent) resolve once at startup and are pinned until restart.",
								"default":     "60s",
							},
							"timeout": map[string]any{
								"type":        "string",
								"description": "Timeout for a single prompt fetch, as a Go duration string. Defaults to '10s'.",
								"default":     "10s",
							},
							"warmup": map[string]any{
								"type":        "boolean",
								"description": "Pre-fetch every prompt referenced by the flow and agent registries at startup, in the background, so the first run does not pay a cold fetch. Defaults to true. Failures are logged and never fail or delay startup.",
								"default":     true,
							},
						},
						"additionalProperties": false,
					},
				},
				"additionalProperties": false,
			},
			"redaction": map[string]any{
				"type": "object",
				"description": "Client-side removal of secrets from telemetry payloads before they are exported. " +
					"Applies to tool input/output, LLM request/response, trace input/output, span metadata and error messages. " +
					"Enabled by default; built-in detectors cover GitLab/Slack/AWS/Langfuse/Anthropic/GitHub credentials, JWTs, " +
					"PEM private keys, credentials in URLs and authorization headers, and secret-shaped environment assignments.",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable secret redaction. Defaults to true. Set false to export payloads unredacted (pre-1.0 behavior).",
						"default":     true,
					},
					"mode": map[string]any{
						"type": "string",
						"description": "Replacement marker form. 'fingerprint' (default) emits [REDACTED:<detector>:<6 hex of SHA-256>], " +
							"which lets you tell one recurring secret from many distinct ones without exposing either; " +
							"'strict' omits the fingerprint; 'remove' deletes the value entirely.",
						"enum":    redactionModes(),
						"default": string(redact.ModeFingerprint),
					},
					"disableBuiltins": map[string]any{
						"type":        "array",
						"description": "Names of built-in detectors to switch off (e.g. 'generic-sk'). An unknown name fails config loading.",
						"items": map[string]any{
							"type": "string",
							"enum": redactionBuiltins(),
						},
					},
					"pii": map[string]any{
						"type": "boolean",
						"description": "Enable the personal-data detector group (email, IPv4, IPv6, phone). Off by default: agent telemetry " +
							"legitimately carries emails (Jira assignees, git authors) and IPs (pod addresses), so redacting them by default " +
							"would mangle ordinary output.",
						"default": false,
					},
					"rules": map[string]any{
						"type":        "array",
						"description": "Operator-supplied detectors, applied after all built-ins. An array (not an object) so rule names and patterns keep their case through config loading.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"description": "Detector name; appears in the replacement marker. Must be unique.",
								},
								"pattern": map[string]any{
									"type": "string",
									"description": "Go (RE2) regular expression. Lookahead and lookbehind are NOT supported — " +
										"match the surrounding text and put the secret in a capture group, then set 'group'.",
								},
								"group": map[string]any{
									"type":        "integer",
									"description": "Capture group to replace. 0 (default) replaces the whole match.",
									"default":     0,
								},
								"replacement": map[string]any{
									"type":        "string",
									"description": "Literal replacement text. When empty, the standard marker is used.",
								},
							},
							"required":             []string{"name", "pattern"},
							"additionalProperties": false,
						},
					},
					"allowlist": map[string]any{
						"type":        "array",
						"description": "Literal values never to redact, even when a detector matches them.",
						"items": map[string]any{
							"type": "string",
						},
					},
				},
				"additionalProperties": false,
			},
			"tools": map[string]any{
				"type":        "object",
				"description": "Controls what tool call data is logged to the telemetry backend. When enabled is false, no tool input/output is logged.",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable tool input/output logging. When false, no tool data is logged regardless of logInput/logOutput patterns.",
						"default":     false,
					},
					"logInput": map[string]any{
						"type":        "array",
						"description": "Tool name patterns controlling which tools have their input logged. Supports wildcards (e.g., 'datadog*', 'read', '*'). If empty, no tool inputs are logged.",
						"items": map[string]any{
							"type": "string",
						},
					},
					"logOutput": map[string]any{
						"type":        "array",
						"description": "Tool name patterns controlling which tools have their output logged. Supports wildcards (e.g., 'bash', 'grep', '*'). If empty, no tool outputs are logged.",
						"items": map[string]any{
							"type": "string",
						},
					},
				},
				"additionalProperties": false,
			},
			"media": map[string]any{
				"type":        "object",
				"description": "Opt-in attachment uploads to Langfuse media. Requires enabled tracing and generation input capture for the agent; media bytes are not text-redacted.",
				"properties": map[string]any{
					"enabled":              map[string]any{"type": "boolean", "default": false},
					"agents":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agent ID patterns, matched case-insensitively with the generation-capture wildcard matcher. Empty matches none."},
					"uploadTimeoutSeconds": map[string]any{"type": "integer", "default": 15, "description": "Cumulative upload wait per agent turn, in seconds. Zero uses 15; a negative value warns and uses 15. Values beyond the duration representation saturate at its maximum."},
				},
				"additionalProperties": false,
			},
			"generations": map[string]any{
				"type":        "object",
				"description": "Controls whether LLM request/response payloads are logged to the telemetry backend — the prompt sent to the model (system prompt + message history), the completion it returned, and the trace-level input/output of an agent turn. Disabled by default; when enabled is false nothing is captured regardless of logInput/logOutput.",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable LLM request/response logging. When false (default), no prompt or completion content is sent to the telemetry backend regardless of logInput/logOutput patterns.",
						"default":     false,
					},
					"logInput": map[string]any{
						"type":        "array",
						"description": "Agent ID patterns controlling which agents have their LLM request payload (system prompt + message history) and trace input logged. Supports wildcards (e.g., 'workhorse', 'sub*', '*'). If empty, no request payloads are logged.",
						"items": map[string]any{
							"type": "string",
						},
					},
					"logOutput": map[string]any{
						"type":        "array",
						"description": "Agent ID patterns controlling which agents have their LLM response (content, reasoning, tool calls, finish reason) and trace output logged. Supports wildcards (e.g., 'coder', 'sub*', '*'). If empty, no responses are logged.",
						"items": map[string]any{
							"type": "string",
						},
					},
				},
				"additionalProperties": false,
			},
			"flowArgs": map[string]any{
				"type":        "array",
				"description": "Top-level flow argument names to extract into Langfuse trace metadata. Supports wildcards (e.g., 'ticket_id', 'project*', '*'). Matched args appear as dedicated metadata fields on flow step traces.",
				"items": map[string]any{
					"type": "string",
				},
			},
			"metadataNamespace": map[string]any{
				"type":        "string",
				"description": "Prefix for custom (non-Langfuse-standard) metadata keys on traces and generations. When set, keys like flow_id and agent_id become namespace.flow_id, namespace.agent_id — grouping them visually in the Langfuse UI while keeping each value independently filterable. Empty (default) preserves flat keys.",
			},
			"requester": map[string]any{
				"type":        "string",
				"description": "Fallback value for the trace's requester metadata (the person a run works for). Used only when neither a 'requester' flow arg nor a per-turn requester is known — the per-turn one is the chat message's author (resolved to an email where the platform allows) or, for a scheduled job, the requester of the turn that created it. Suits a single-user deployment; leave empty when several people share the agent.",
			},
		},
		"additionalProperties": false,
	}

	// Add hooks configuration (Claude-Code-compatible PreToolUse / PostToolUse
	// subprocess hooks). When updating this schema, also update
	// `internal/hooks/config.go` (MatcherGroup, HookEntry) and the docs at
	// docs/hooks.md so the on-disk JSON shape stays in sync with the loader.
	hookEntrySchema := map[string]any{
		"type":        "object",
		"description": "A single executable hook within a matcher group.",
		"properties": map[string]any{
			"type": map[string]any{
				"type":        "string",
				"description": "Hook implementation type. v1 supports `command` only; settings entries with any other type are loaded and silently skipped with a WARN log so a settings.json that targets Claude Code's other hook types still loads cleanly.",
				"enum":        []string{"command"},
				"default":     "command",
			},
			"command": map[string]any{
				"type":        "string",
				"description": "Executable to spawn. When `args` is omitted, the value is passed to `sh -c \"…\"` (shell form). When `args` is present, the value is exec'd directly with `args` as argv[1:] (no shell tokenization).",
			},
			"args": map[string]any{
				"type":        "array",
				"description": "Optional argv tail. Presence switches the spawn from shell form to exec form — author-controlled inputs are passed through verbatim with no shell expansion.",
				"items":       map[string]any{"type": "string"},
			},
			"timeout": map[string]any{
				"type":        "integer",
				"description": "Per-hook timeout in seconds. Default 600. The runner SIGTERMs the process group on overrun, then SIGKILLs after a 2-second grace.",
				"minimum":     1,
			},
			"shell": map[string]any{
				"type":        "string",
				"description": "Override the shell binary used for shell-form invocations. Defaults to `bash` if available on PATH, else `sh`.",
			},
		},
		"required":             []string{"command"},
		"additionalProperties": false,
	}
	matcherGroupSchema := map[string]any{
		"type":        "object",
		"description": "A matcher group runs its inner `hooks` list sequentially when its matcher matches the triggering tool name.",
		"properties": map[string]any{
			"matcher": map[string]any{
				"type":        "string",
				"description": "Tool-name predicate. Empty / `*` matches every tool. A value composed only of `[A-Za-z0-9_, |]` is an exact name or `|`/`,`-separated list, compared case-insensitively. Anything else is a Go RE2 regex (case-sensitive unless `(?i)` is used). opencode tool names are lowercase (`bash`, `edit`, `write`, …); PascalCase matchers from Claude Code configs (`Bash`, `Edit|Write`) also match.",
			},
			"hooks": map[string]any{
				"type":        "array",
				"description": "Sequentially-run hook entries.",
				"items":       hookEntrySchema,
			},
		},
		"required":             []string{"hooks"},
		"additionalProperties": false,
	}
	schema["properties"].(map[string]any)["hooks"] = map[string]any{
		"type":        "object",
		"description": "Claude-Code-compatible PreToolUse / PostToolUse subprocess hooks. Keys are event names (`PreToolUse`, `PostToolUse`); values are matcher groups whose entries fire as POSIX subprocesses receiving event JSON on stdin and returning decisions on stdout. The block is loaded once at process startup; restart required to pick up edits. Shape matches Claude Code's `settings.json` `hooks` block byte-for-byte for the events implemented here. See docs/hooks.md and openspec/specs/hook-runtime/spec.md.",
		"properties": map[string]any{
			"PreToolUse": map[string]any{
				"type":        "array",
				"description": "Fires before tool dispatch. Hooks can mutate `tool_input`, deny the call (`permissionDecision: \"deny\"` or exit 2), or override the standard permission gate (`permissionDecision: \"allow\"`).",
				"items":       matcherGroupSchema,
			},
			"PostToolUse": map[string]any{
				"type":        "array",
				"description": "Fires after a tool's Run returns successfully. Hooks can replace `tool_output` (RTK-style log compaction) or append additional context to the next agent turn. Does NOT fire on tool error.",
				"items":       matcherGroupSchema,
			},
		},
		"additionalProperties": map[string]any{
			"type":        "array",
			"description": "Other Claude Code event names (SessionStart, UserPromptSubmit, Stop, etc.) load cleanly but do not yet fire in opencode v1.",
			"items":       matcherGroupSchema,
		},
	}

	// Add permission configuration
	schema["properties"].(map[string]any)["permission"] = map[string]any{
		"type":        "object",
		"description": "Global permission configuration. Keys are tool names (e.g., 'bash', 'edit', 'skill'). Values are either a simple action string or an object with glob-pattern keys.",
		"properties": map[string]any{
			"skill": map[string]any{
				"type":        "object",
				"description": "Skill permission patterns (supports wildcards like 'internal-*')",
				"additionalProperties": map[string]any{
					"type":        "string",
					"description": "Permission action",
					"enum":        []string{"allow", "deny", "ask"},
				},
			},
		},
		"additionalProperties": map[string]any{
			"anyOf": []map[string]any{
				{
					"type":        "string",
					"description": "Simple permission action for all uses of this tool",
					"enum":        []string{"allow", "deny", "ask"},
				},
				{
					"type":        "object",
					"description": "Granular permission patterns (glob-pattern keys to action values)",
					"additionalProperties": map[string]any{
						"type": "string",
						"enum": []string{"allow", "deny", "ask"},
					},
				},
			},
		},
	}

	// Add router (chat-bridge) configuration. When updating this schema, also
	// update internal/bridge/config.go (bridge.Config) and docs/bridge.md.
	schema["properties"].(map[string]any)["router"] = map[string]any{
		"type":        "object",
		"description": "Chat-bridge configuration. The bridge connects opencode to Telegram, Slack, and Mattermost. Set at least one channel identity to enable.",
		"properties": map[string]any{
			"questionMode": map[string]any{
				"type":        "string",
				"description": "How agent questions are surfaced: 'interactive' renders platform-native UI (buttons/blocks); 'auto-reject' returns the default without prompting; 'disabled' suppresses the question flow.",
				"enum":        []string{"interactive", "auto-reject", "disabled"},
			},
			"permissionMode": map[string]any{
				"type":        "string",
				"description": "How permission requests are resolved on bridge-owned sessions: 'allow' auto-approves, 'deny' auto-denies, 'ask' or empty defers to the opencode UI (hangs headless). Unrecognised values fail-safe to deny.",
				"enum":        []string{"allow", "deny", "ask"},
			},
			"toolUpdatesEnabled": map[string]any{
				"type":        "boolean",
				"description": "Stream tool-call lifecycle events (pending/running/completed) to the chat surface. Failures always surface regardless of this flag.",
				"default":     false,
			},
			"toolUpdateVerbosity": map[string]any{
				"type":        "string",
				"description": "How tool activity reaches chat when toolUpdatesEnabled is true: 'compact' (default) posts one progress card per agent run and edits it in place (tool calls completed, tool in flight, elapsed time, failure reason); 'full' posts one card per tool call with the argument summary and a truncated result body. 'verbose' and 'debug' are accepted as aliases of 'full'. Unrecognised values fall back to 'compact'.",
				"enum":        []string{"compact", "full", "verbose", "debug"},
				"default":     "compact",
			},
			"questionNudgeIntervalSeconds": map[string]any{
				"type":        "integer",
				"description": "Idle gap (seconds) after which the bridge re-posts a 'still waiting' nudge to a session with an outstanding question. 0 = built-in default (300 s); <0 = disable nudging.",
			},
			"questionNudgeMax": map[string]any{
				"type":        "integer",
				"description": "Maximum nudges per pending question. 0 = built-in default (3); <0 = unlimited.",
			},
			"queueAcknowledgementsEnabled": map[string]any{
				"type":        "boolean",
				"description": "When true, the bridge sends an in-place-editable '⏳ queued' acknowledgement to a sender whose message is enqueued behind an in-flight agent run. The ack is updated as the queue drains and resolved to '▶ Processing…' when the run starts. Disabled by default; enable for reviewers who need visibility into queue depth.",
				"default":     false,
			},
			"heartbeatReminder": map[string]any{
				"type":        "boolean",
				"description": "Daemon mode: post the weekly heartbeat setup reminder to direct-message chats whose heartbeat was never turned on or off. Only top-level DMs of a bot this process owns (inbound not mediated) are reminded. Set false to stop the reminder for every chat; /heartbeat and scheduled beats are unaffected.",
				"default":     true,
			},
			"isolateExternalSessions": map[string]any{
				"type":        "boolean",
				"description": "Keep chat peers out of external conversations: /sessions, /session <id-prefix> and /crons neither show nor switch into a session that holds a binding on the 'external' channel (each external peer is a separate conversation, often of another tenant), nor into any session sharing its root session (the other step sessions of the same flow run). The caller's own current session always stays visible. A failed lookup hides every other session. On unless set to false; false lets chat peers list and enter external conversations.",
				"default":     true,
			},
			"channels": map[string]any{
				"type":        "object",
				"description": "Per-platform channel configuration. See docs/bridge.md for field details.",
				"properties": map[string]any{
					"telegram":   nativeBridgeChannelSchema("Telegram", "bots"),
					"slack":      nativeBridgeChannelSchema("Slack", "apps"),
					"mattermost": nativeBridgeChannelSchema("Mattermost", "instances"),
					"external": map[string]any{
						"type":        "object",
						"description": "External relay channel configuration.",
						"properties": map[string]any{
							"commands": map[string]any{
								"type":        "array",
								"items":       map[string]any{"type": "string"},
								"description": "Chat commands a peer on the external channel may run (each external peer is one end user's conversation). A known command off the list gets a refusal reply; text that is not a command still reaches the agent. An alias counts as the command it stands for (stop and cancel are abort, new is reset). Session commands from an external peer only ever address its own session, whatever this list says. Unset or empty means [\"abort\", \"reset\"].",
								"default":     []string{"abort", "reset"},
							},
						},
					},
				},
			},
		},
		"additionalProperties": false,
	}

	allowEnvironmentReferences(schema)
	// After the environment-reference rewrite, which turned the agent model
	// enum into anyOf[enum, reference]: a config-defined model id is a third
	// way to name a model.
	agentModel := agentSchema["additionalProperties"].(map[string]any)["properties"].(map[string]any)["model"].(map[string]any)
	agentModel["anyOf"] = append(agentModel["anyOf"].([]map[string]any), map[string]any{
		"type":        "string",
		"pattern":     models.CustomModelIDPattern,
		"description": "A model defined in customModels.",
	})
	return schema
}

// customModelsSchema describes the customModels array (config.CustomModel).
func customModelsSchema() map[string]any {
	number := func(description string) map[string]any {
		return map[string]any{"type": "number", "minimum": 0, "description": description}
	}
	flag := func(description string) map[string]any {
		return map[string]any{"type": "boolean", "description": description}
	}
	return map[string]any{
		"type":        "array",
		"description": "Bedrock models defined in config rather than compiled in, registered at load so agents, flow steps and model pools can name them. An entry with a built-in model's id is ignored with a warning. See docs/providers.md.",
		"items": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"id", "provider", "wire", "apiModel", "costPer1MIn", "costPer1MOut", "contextWindow", "defaultMaxTokens"},
			"properties": map[string]any{
				"id":                              map[string]any{"type": "string", "pattern": models.CustomModelIDPattern, "description": "Model id agents and flows use, e.g. bedrock.acme-large."},
				"name":                            map[string]any{"type": "string", "description": "Display name; defaults to the id."},
				"provider":                        map[string]any{"type": "string", "enum": []string{string(models.ProviderBedrock)}, "description": "Provider serving the model; only bedrock."},
				"wire":                            map[string]any{"type": "string", "enum": config.CustomModelWires, "description": "Body format Bedrock's InvokeModel takes for the model: anthropic-messages (Claude) or openai-chat (chat completions: Kimi, GPT)."},
				"apiModel":                        map[string]any{"type": "string", "minLength": 1, "description": "Bedrock model or inference-profile id sent to the provider, e.g. us.vendor.model-v1."},
				"costPer1MIn":                     number("USD per million uncached input tokens; must be positive."),
				"costPer1MOut":                    number("USD per million output tokens; must be positive."),
				"costPer1MInCached":               number("USD per million cache-write tokens."),
				"costPer1MOutCached":              number("USD per million cache-read tokens."),
				"contextWindow":                   map[string]any{"type": "integer", "minimum": 1, "description": "Context window in tokens."},
				"defaultMaxTokens":                map[string]any{"type": "integer", "minimum": 1, "description": "Default maximum output tokens; at most contextWindow."},
				"canReason":                       flag("The model reasons; needed by every thinking flag."),
				"supportsAdaptiveThinking":        flag("Adaptive thinking with output_config.effort (anthropic-messages only)."),
				"supportsMaximumThinking":         flag("Accepts reasoning effort max."),
				"supportsXHighThinking":           flag("Accepts reasoning effort xhigh."),
				"supportsTaskBudget":              flag("Accepts task budgets (anthropic-messages only)."),
				"supportsToolSearch":              flag("Server-side tool search (anthropic-messages only)."),
				"supportsAttachments":             flag("Accepts image and file attachments."),
				"rejectsForcedToolChoice":         flag("The API rejects a forced tool_choice (anthropic-messages only)."),
				"longContextThreshold":            map[string]any{"type": "integer", "minimum": 0, "description": "Prompt tokens above which the whole request is billed at the long-context multipliers; set together with longContextCostMultiplier."},
				"longContextCostMultiplier":       number("Multiplier on all rates past longContextThreshold."),
				"longContextOutputCostMultiplier": number("Output multiplier past longContextThreshold when it differs from the input one."),
				"defaultReasoningEffort":          map[string]any{"type": "string", "enum": []string{"low", "medium", "high", "xhigh", "max"}, "description": "Effort used when an agent sets none; must be a level the model accepts."},
			},
		},
	}
}

// Keep literal constraints (especially enum) and add a reference alternative
// for scalars whose resolved values Viper checks at runtime.
func allowEnvironmentReferences(node map[string]any) {
	if properties, ok := node["properties"].(map[string]any); ok {
		for _, property := range properties {
			if child, ok := property.(map[string]any); ok {
				allowEnvironmentReferences(child)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties"} {
		if child, ok := node[key].(map[string]any); ok {
			allowEnvironmentReferences(child)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if branches, ok := node[key].([]map[string]any); ok {
			for _, child := range branches {
				allowEnvironmentReferences(child)
			}
		}
	}
	kind, _ := node["type"].(string)
	_, hasEnum := node["enum"]
	if kind != "integer" && kind != "number" && kind != "boolean" && !(kind == "string" && hasEnum) {
		return
	}
	literal := make(map[string]any)
	for key, value := range node {
		if key != "description" && key != "default" {
			literal[key] = value
			delete(node, key)
		}
	}
	node["anyOf"] = []map[string]any{
		literal,
		{"type": "string", "pattern": `\$\{[A-Za-z_][A-Za-z0-9_]*(:-[^{}]*)?\}`, "description": "Environment reference; the resolved value is validated at runtime."},
	}
}

func nativeBridgeChannelSchema(platform, collection string) map[string]any {
	return map[string]any{
		"type": "object", "description": platform + " channel configuration.",
		"properties": map[string]any{collection: map[string]any{
			"type": "array", "items": map[string]any{
				"type": "object", "properties": map[string]any{
					"disableCommands": map[string]any{"type": "boolean", "default": false, "description": "Refuse built-in chat commands for this identity."},
				},
			},
		}},
	}
}
