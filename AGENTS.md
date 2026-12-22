# OpenCode Development Guide

## Keep the repository independent of customer deployments

Use generic language in source code, user-facing messages, comments, tests, fixtures, examples, documentation and OpenSpec artifacts. Omit customer and internal product names, employee identities, deployment-specific agent IDs, private hosts, registry paths and other business details. Use fictional roles and reserved example domains such as `example.invalid`. Keep deployment values in external configuration. Preserve public dependency names and protocol identifiers required for interoperability.

Before committing, review the entire diff, including generated files and text imported from other branches. Check runtime messages in every supported locale. Describe only confirmed outcomes and never claim that someone was alerted without a notification receipt.

## Build/Test Commands
- **Build**: `./scripts/snapshot` (uses goreleaser)
- **Test**: `go test ./...` (all packages) or `go test ./internal/llm/agent` (single package)
- **Final check**: run `make test` when work is done to run final checks, including all tests and fromatters
- **E2E tests** run in a private home per script. `make test-e2e` includes live provider calls. Session storage tests run on SQLite and disposable Docker MySQL by default. Select one with `E2E_DB=sqlite` or `E2E_DB=mysql`. Use `make test-e2e-offline` for local fixtures and `make test-e2e-live` for the live subset. Follow [e2e-setup](.agents/skills/e2e-setup/SKILL.md) for credentials and test overrides. Add an executable `scripts/test/*.sh` sourcing `scripts/e2e/enter.sh` for runtime behavior unit tests cannot cover.
- **Generate schema**: `go run cmd/schema/main.go > opencode-schema.json`
- **Generate mocks**: `go generate ./...` (generates mocks for interfaces)
- **Database migrations**: Uses sqlc for SQL code generation from `internal/db/sql/`
- **Security check**: `./scripts/check_hidden_chars.sh` (detects hidden Unicode)

### `.opencode.json` schema is part of the public contract

**Whenever you add, rename, or remove a field on `Config` (`internal/config/config.go`) — or on any struct it references that surfaces in `.opencode.json` — you MUST:**

1. Update `cmd/schema/main.go` to declare the new field's JSON-Schema shape (type, description, defaults, enum constraints).
2. Regenerate `opencode-schema.json` via `go run cmd/schema/main.go > opencode-schema.json` and commit the result alongside the code change.
3. Update `docs/` (`docs/hooks.md`, `docs/flows.md`, etc.) and the relevant `openspec/changes/.../specs/<capability>/spec.md` if the field has user-facing behavior.

The schema file is consumed by IDEs / `vscode-jsonschema` / Claude Code's own validators — a stale schema means our users see false-positive errors on a valid config or no validation on an invalid one. Schema drift is a silent breakage; treat it as a build failure.

CI enforces this in `.github/workflows/schema.yml` on every PR:

- `make schema-check` fails if `opencode-schema.json` no longer matches `cmd/schema/main.go`. Fix with `make schema` and commit.
- `go test ./cmd/schema/...` fails if a schema `enum` diverges from the validator that accepts the value at runtime. This is the case regeneration CANNOT catch — generator and artifact agree while both are stale against `internal/config`. When you add a value to a validator (a new alias, a new mode), add it to the enum in `cmd/schema/main.go` AND to the `probe` corpus in `cmd/schema/main_test.go`.

When adding fields that contain hooks, agents, providers, or any map keyed on user-supplied names, ALSO add a unit test under `internal/config/` exercising `viper.Unmarshal` end-to-end. Viper case-folds map keys; pure `json.Unmarshal` tests pass but the loader silently mangles in production (see `TestConfig_HooksViperRoundTripLowercasesEventKeys`).

## Docs index — read on demand

Load the doc for the area you are changing; each is the reference for its feature's user-facing behaviour.

| Doc | Read when |
|---|---|
| [`docs/flows.md`](docs/flows.md) | Touching `internal/flow` or authoring flow YAML: steps, routing, sessions, interactive steps, `include`/`extends` (also use the `flow-creator` skill) |
| [`docs/bridge.md`](docs/bridge.md) | Touching `internal/bridge`: `router` config, Slack/Telegram/Mattermost/external adapters, `/router/*` API, chat commands, `router_send`, question UI |
| [`docs/cron-and-heartbeat.md`](docs/cron-and-heartbeat.md) | Touching `internal/cron`, `internal/heartbeat`, the cron or `heartbeat` tools, or the bridge's heartbeat scheduler |
| [`docs/background-tasks.md`](docs/background-tasks.md) | Touching `internal/task` or `bash run_in_background`, `task async`, `monitor`, `tasklist`, `taskstop`, and how they drain per mode |
| [`docs/server.md`](docs/server.md) | Touching `opencode serve` (HTTP API, `internal/api`) or ACP mode |
| [`docs/context.md`](docs/context.md) | Changing how `AGENTS.md`/`CLAUDE.md` context files are resolved, the agent/step `context` field, or nested discovery |
| [`docs/skills.md`](docs/skills.md) | Touching `internal/skill`: skill discovery, permissions, preloading, substitution |
| [`docs/custom-commands.md`](docs/custom-commands.md) | Touching markdown slash commands / the command palette |
| [`docs/hooks.md`](docs/hooks.md) | Touching `internal/hooks` (Claude-Code-compatible hooks) |
| [`docs/tool-permissions.md`](docs/tool-permissions.md) | Changing how an agent's `tools` / `allowTools` gate tools |
| [`docs/cli-tools.md`](docs/cli-tools.md) | Touching `internal/clitool`, `opencode tools list\|serve`, or authoring `.agents/tools/*.yaml` manifests that wrap a host CLI as a first-class tool |
| [`docs/deferred-tools.md`](docs/deferred-tools.md) | Touching `deferredTools`, `toolsearch` or server-side tool search |
| [`docs/structured-output.md`](docs/structured-output.md) | Touching `struct_output` or `structOutputSchemaDelivery` |
| [`docs/telemetry.md`](docs/telemetry.md) | Touching `internal/langfuse`, `internal/redact` or the `telemetry` config: traces, metadata, redaction, requester |
| [`docs/session-providers.md`](docs/session-providers.md) | Configuring SQLite/MySQL session storage (writing migrations: sqlc in `internal/db/sql`, goose files in `internal/db/migrations`) |
| [`docs/memory.md`](docs/memory.md) | Touching `internal/memory`, the `memory` config / `AGENTS_MEMORY_HOME`, the memory system reminder or `MEMORY.md` index snapshot |
| [`docs/lsp.md`](docs/lsp.md) | Touching `internal/lsp` or the `lsp` tool |
| [`docs/configuration.md`](docs/configuration.md) | Adding a top-level config key or environment variable, or changing permission resolution |
| [`docs/config-env.md`](docs/config-env.md) | Touching `${VAR}` expansion in `.opencode.json` (`internal/config/env_expansion.go`) or settings writeback (`writeback.go`) |
| [`docs/agents.md`](docs/agents.md) | Adding an agent field, changing built-in agents, markdown agent discovery or Langfuse-managed agent prompts |
| [`docs/compaction.md`](docs/compaction.md) | Touching auto-compaction, `compactionThreshold`, `summarizerMaxInputTokens` or `selfCompact` / `compact_session` |
| [`docs/mcp.md`](docs/mcp.md) | Touching `internal/llm/agent/mcp*.go` or an `mcpServers` field (client pool, timeouts, `peerHeader`, `flowArgHeaders`) |
| [`docs/tools.md`](docs/tools.md) | Adding a built-in tool, or touching `shell`, `toolEnv` (`internal/toolenv`) or `webFetch` |
| [`docs/providers.md`](docs/providers.md) | Adding a provider or model (also use the `add-model` skill) |
| [`docs/tui.md`](docs/tui.md) | Changing TUI keybindings or auto-approve |
| [`docs/development.md`](docs/development.md) | Changing the build, Docker image or release process |
| [`README.md`](README.md) | Needing the user-facing overview; keep it short — details belong in a `docs/` page linked from its Documentation table |
| `openspec/specs/<capability>/spec.md` | Before changing a feature's behaviour: its requirements and scenarios. In-flight changes live in `openspec/changes/` |

## Code Style Guidelines

### Imports
- Three groups: stdlib, external, internal (separated by blank lines)
- Sort alphabetically within groups
- Internal imports: `github.com/opencode-ai/opencode/internal/...`

### Naming
- Variables: camelCase (`filePath`, `contextWindow`)
- Functions: PascalCase exported, camelCase unexported
- Types/Interfaces: PascalCase, interfaces often end with "Service"
- Packages: lowercase single word (`agent`, `config`)

### Error Handling
- Named error variables: `var ErrRequestCancelled = errors.New(...)`
- Early returns: `if err != nil { return nil, err }`
- Error wrapping: `fmt.Errorf("context: %w", err)`

### Testing
- Table-driven tests with anonymous structs
- Subtests with `t.Run(name, func(t *testing.T) {...})`
- Test naming: `Test<FunctionName>`
- Use `go:generate mockgen` for interface mocks
- Mock files in `<package>/mocks/` directory

## Configuration

### Agent Configuration

Agents can be configured in `.opencode.json`:

```json
{
  "agents": {
    "coder": {
      "model": "vertexai.claude-sonnet-4-5-m",
      "maxTokens": 64000,
      "reasoningEffort": "medium",
      "permission": {
        "skill": {
          "internal-*": "allow",
          "experimental-*": "deny"
        }
      },
      "tools": {
        "skill": true
      }
    },
    "summarizer": {
      "model": "vertexai.gemini-3.0-flash",
      "maxTokens": 64000,
      "tools": {
        "skill": false
      }
    }
  }
}
```

**Agent fields:**
- `model`: Model ID to use for this agent
- `maxTokens`: Maximum response tokens
- `maxTurns`: Maximum number of tool-use turns per request (default 100). Also configurable via `--max-turns` CLI flag (overrides per-agent config) or top-level `maxTurns` in `.opencode.json`.
- `reasoningEffort`: For models that support it (`low`/`medium`/`high`)
- `mode`: `agent` (primary, switchable via tab) or `subagent` (invoked via task tool)
- `name`: Display name for the agent
- `description`: Short description of agent's purpose
- `prompt`: Custom system prompt (overrides builtin prompt)
- `color`: Badge color for subagent indication in TUI (e.g., `primary`, `secondary`, `warning`, `error`, `info`, `success`)
- `hidden`: If true, agent is not shown in TUI switcher or subagent lists
- `native`: Whether this is a built-in agent (set automatically, not user-configurable)
- `skills`: List of skill names to preload into the agent's system prompt at startup (e.g., `["review", "domain-knowledge"]`). Skills are injected as `<skill_content>` blocks — the agent gets the knowledge without needing to invoke the skill tool. Only skills with `allow` or default (no explicit deny) permission are injected. Preloaded skills are independent of the skill tool — `tools: {"skill": false}` disables runtime loading but preloaded skills are still injected. Variable substitution (`$ARGUMENTS`, `${SKILL_DIR}`) and shell markup (`!`command``) are not expanded for preloaded skills.
- `structOutputSchemaDelivery`: Where this agent's `struct_output` JSON Schema is placed in the request — `message` (default) or `tool`. In `message` mode the `struct_output` tool definition is byte-identical for every agent, step and schema, and the schema ships as a `<struct_output_schema>` block in the message tail; that keeps the provider's cached prefix (`tools` → `system` → `messages`) stable, so consecutive flow steps of one agent hit the cache instead of each writing a fresh entry. `tool` restores the pre-GENAI-325 behavior of splaying the schema into the tool's parameters. Also settable at the top level of `.opencode.json`; the per-agent value wins. Matched exactly (case-sensitive, no whitespace trimming) so the accepted set equals the published JSON-Schema enum; an unrecognized value warns and falls back to `message`. Message delivery is skipped automatically — falling back to `tool` — for non-object root schemas, schemas declaring their own `output` property, and Gemini-served models. Full docs: [docs/structured-output.md](docs/structured-output.md#where-the-schema-is-placed).
- `taskBudget`: Advisory token budget for the full agentic loop (min 20,000). Only supported by models with `SupportsTaskBudget` (Claude Opus 4.7 and later, Fable 5/5.1, Sonnet 5.5, Haiku 5.5). Uses the `task-budgets-2026-03-13` beta header. The budget is carried across compaction via the `remaining` field.
- `compactionThreshold`: Fraction of the model's context window, in (0, 1], at which this agent's sessions auto-compact (default 0.95). Precedence: flow step `compact.threshold` > agent `compactionThreshold` > 0.95. Gated by the top-level `autoCompact` — it never enables compaction on its own. Out-of-range values warn and fall back to the default. Also settable in markdown frontmatter — the place to set it for a markdown-defined agent: a JSON `agents.<id>` entry without `model` is given the default model and `maxTokens`, which replace the frontmatter values, so such an entry must repeat them. The check runs before a turn's first model call too (`processGeneration`'s pre-turn gate), and the count is the session's last reported usage plus an estimate of the messages added since (no report yet: the provider's token count) — see `openspec/specs/auto-compaction/spec.md`.
- `summarizerMaxInputTokens`: Cap, in estimated tokens, on what this agent's compactions send the summarizer (the text transcript since the previous summary; oldest entries dropped first). The budget is `min(0.9 × summarizer window, summarizerMaxInputTokens)`. Precedence: this agent's frontmatter/registry value > `agents.<id>` > `agents.summarizer` — set on the `summarizer` agent it caps every agent without its own value. Unset: 90% of the summarizer's window. Negative values warn and are ignored. Also settable in markdown frontmatter, with the same JSON-entry caveat as `compactionThreshold`. Failed auto-compactions back off per session (`compaction_backoff.go`) — see `openspec/specs/auto-compaction/spec.md`.
- `toolCallTimeoutSeconds`: Bound, in seconds, on one tool call in this agent's loop (`internal/llm/agent/tool_watchdog.go`). Past it the call's ctx is cancelled, the call is abandoned and the model gets an error result, so a tool that ignores its ctx cannot wedge a run. Unset inherits the top-level `toolCallTimeoutSeconds` (default 1200); 0 disables it. `task`, `question` and `bash` are exempt, and an MCP tool gets at least its server's `callToolTimeoutSeconds` + 60s. Set in `.opencode.json` (`agents.<id>` or the top level) or in markdown frontmatter; the agent's `.opencode.json` entry wins over frontmatter, which wins over the top level. Time a call spends waiting on a permission prompt does not count towards the bound.
- `maxParallelTasks`: Hard cap on `task`-tool subagents (sync and async) running at once anywhere in a session rooted at this agent; `0` (default) is unlimited. Only the root run sets it, so nesting does not multiply the cap. A flow's own parallel-subagent limit wins, and flow steps are never capped by it. The size is fixed when the session first uses it (later config changes only affect new sessions). Also settable in agent frontmatter; see `docs/agents.md`.
- `selfCompact`: `{"enabled": bool, "minTokens": int}` — opt-in `compact_session` tool (primary agents only) with which the agent asks for its own session to be compacted once a task is done. The tool records the request as its persisted result (below `minTokens`, counted by `countContextTokens`, it returns `skipped` and records nothing); `compactAfterTurn` runs it after the turn's terminal event is sent and before the run's channel closes, still holding the session slot, on a ctx detached from the caller's cancellation (only the agent's `Cancel` ends it), and the bridge holds it until the reply is posted (`WithTurnDelivery`); background completions that land meanwhile are moved after the summary and resumed once the slot is free (`task.TakeSkippedResume`); a flow step's run skips it, and a request still pending at the next turn runs at the pre-turn gate. The summarizer trace is named `<agent>/self-compaction`. Every compaction appends the pending requests' `keep` notes to its prompt. Independent of `autoCompact`, honours the failure backoff. Also settable in markdown frontmatter, with the same JSON-entry caveat as `compactionThreshold` — see `openspec/specs/agent-self-compaction/spec.md` and `compaction_self.go`.
- `permission`: Agent-specific permission overrides (supports granular glob patterns per tool)
- `answerBeforeQuestion`: Opt-in (default `false`) guard for client-facing agents. A `question` call without a `message` is answered without running it — a non-error hint telling the model to call again with its answer in `message` — whenever another tool call since the user's message has no visible text after it (reply text in a later assistant message, or a shown question that carried a `message`). Up to 3 hold-backs since the user last saw an answer, then the call is dropped with a non-error result and a warning; another call without `message` after a drop ends the turn. Skipped where questions are auto-answered. Also settable in markdown frontmatter. The `message` argument itself is available to every agent and is shown above the question by the bridge (also when the run is cancelled), the TUI and the API. See `internal/llm/agent/question_guard.go` and [docs/agents.md](docs/agents.md).
- `tools`: Enable/disable specific tools (e.g., `{"skill": false, "bash": false}`)
- `deferredTools`: Opt-in on-demand tool loading (e.g., `{"jira_*": true}`). Matching enabled tools keep only their name in context until discovered via tool search: on models with `SupportsToolSearch` (Claude on anthropic/vertexai/bedrock) Anthropic's GA server-side tool search gives single-turn discovery with the prompt-cache prefix untouched; elsewhere (OpenAI-compatible, Gemini, Kimi) a client-side `toolsearch` tool loads schemas with two-turn activation. Patterns use the same wildcards as `tools`, matched case-insensitively (viper lowercases JSON keys). `toolsearch` and `struct_output` are never deferrable; disabling `toolsearch` while declaring deferrals ignores the deferral entirely (fail-open). Activation state is per session.
- `context`: Scoped context resolution — `{"paths": ["AGENTS.runtime.md"], "mode": "replace", "nested": false}`. `paths` overrides the global `contextPaths` for this agent: `mode: replace` (the default when `paths` is declared) excludes the lower layers, `mode: append` concatenates after them; precedence is step > agent > global, and each declaring layer's own `mode` decides whether the layers below contribute. Path entries support `${agent}`, `${flow.id}`, `${flow.step}`, and `${env.VAR}` tokens (shell-free; entries with an unknown token or an empty expansion are skipped) and must resolve inside the working directory. `nested: false` opts the agent out of the nested-context manifest and tool-result injection. Flow steps accept the same object per step (`context` in the step YAML, inheritable via `extends`). Nested-file discovery is governed by the top-level `contextDiscovery` object (`enabled`, `maxFiles`, `maxDepth`, `maxFileBytes`, `maxSessionBytes`). With no `context` declared anywhere the assembled prompt is byte-identical to the pre-feature behavior. Full docs: [docs/context.md](docs/context.md).

Here's the list of **built-in agents** available by default:
- `coder`: Main coding agent, can spawn subagents (all tools)
- `hivemind`: Supervisory agent, can spawn subagents (coordinates subagents to solve complex problems, read-only tools)
- `explorer`: Codebase exploration subagent (read-only tools)
- `workhorse`: Autonomous coding subagent (all tools)
- `summarizer`: Summarization subagent (no tools)
- `descriptor`: Short description generation subagent (no tools)

### Custom Agents via Markdown

Agents can also be defined as markdown files with YAML frontmatter (same format as skills). The registry discovers agents from these locations, in merge priority order (lowest to highest):

1. `agentPaths` in `.opencode.json` — custom directories scanned for `*.md` agents (lowest priority; supports `~` and relative paths, scanned non-recursively, mirrors `skills.paths`)
2. `~/.config/opencode/agents/*.md` (global)
3. `~/.agents/types/*.md` (global)
4. `.opencode/agents/*.md` (project)
5. `.agents/types/*.md` (project)
6. `.opencode.json` `agents` config (project — highest priority)

The file basename (without `.md`) becomes the agent ID. Example:

`.opencode/agents/reviewer.md`:
```markdown
---
name: Code Reviewer
description: Reviews code for quality, security, and best practices
mode: subagent
color: info
skills:
  - review
  - composer-domain-expertise
permission:
  bash:
    "*": deny
  edit:
    "*": deny
tools:
  bash: false
  write: false
---

You are a code review specialist. When given code to review...
```

Fields set in higher-priority sources override lower-priority ones. For native agents, markdown files can override `name`, `description`, `prompt`, `color`, `permission`, and `tools` while preserving built-in defaults.

### Skills System

Skills are reusable instruction sets that agents can load on-demand. See [Skills Guide](docs/skills.md) for details.

**Key concepts:**
- Skills are markdown files with YAML frontmatter
- Discovered from `.opencode/skills/`, `.agents/skills/`, `~/.config/opencode/skills/`, `~/.agents/skills/`, and custom paths
- Permissions control which skills agents can access
- Agent-specific permissions override global permissions

**Example skill structure:**
```
.opencode/skills/git-release/SKILL.md
```

**Permission patterns:**
- Exact match: `git-release: allow`
- Wildcards: `internal-*: deny`, `*-test: ask`
- Global: `*: ask`

### Workspace CLI Tools

A workspace wraps a host CLI as a first-class tool with one manifest under `.agents/tools/<name>.yaml` (also `.opencode/tools/`, `~/.config/opencode/tools`, `~/.agents/tools`, `cliTools.paths`). The binary runs **argv-only, no shell**, under the manifest's `args.deny` / `args.allow` globs, env / cwd / timeout / output confinement; policy rejections come back to the model as tool errors (the run continues). `mode: argv` (default) exposes `args: string[]` and never describes the CLI's subcommands — `--help` and skills do; `mode: structured` renders declared parameters onto a fixed argv template for lock-down (per-tenant tools such as `snow_dcs`). `grant: explicit` (default) means an agent receives the tool only by naming it in `tools:` / `allowTools` (a bare `"*"` does not count); `permission.<name>` globs on the argument string layer above the manifest's `permission` default; `deferredTools` applies by name. Limits a manifest leaves unset (`timeout`, `maxTimeout`, `maxOutputBytes`) come from `OPENCODE_CLI_TOOLS_*` over the `cliTools` config block over the built-ins, identically for the native tools and `opencode tools serve`. `opencode tools list [--strict] [--agent id]` audits the resolved set; `opencode tools serve` exposes the same manifests over stdio MCP for Claude Code (`.mcp.json`). Full reference: [docs/cli-tools.md](docs/cli-tools.md).

### Permission System

Permissions use pattern matching with priority:

1. **Agent tool disable**: `agents.coder.tools.bash = false` → deny
2. **Agent-specific**: `agents.coder.permission.bash.{"git *": "allow"}` 
3. **Global**: `permission.rules.bash = "ask"` or `permission.skill.internal-* = deny`
4. **Default**: ask

**Actions:**
- `allow`: Execute immediately
- `deny`: Block access
- `ask`: Prompt user (default)

**Granular permissions** support both simple strings and glob-pattern objects per tool:

```json
{
  "permission": {
    "skill": { "*": "ask", "internal-*": "allow" },
    "rules": {
      "bash": { "*": "ask", "git *": "allow", "rm -rf *": "deny" },
      "edit": { "*": "allow", "*.env": "deny" },
      "read": { "*": "allow" },
      "task": { "*": "allow", "explorer": "allow" }
    }
  }
}
```

**Supported permission keys:**

| Key | Granular Pattern | Example |
|-----|-----------------|---------|
| `skill` | Skill name glob | `{"internal-*": "allow", "*": "ask"}` |
| `bash` | Command glob | `{"*": "ask", "git *": "allow"}` |
| `edit` | File path glob | `{"*": "deny", "src/**/*.go": "allow"}` |
| `read` | File path glob | `{"*": "allow", "*.env": "deny"}` |
| `task` | Subagent name glob | `{"*": "allow", "explorer": "allow"}` |
| `<cli tool name>` | Argument-string glob (workspace CLI tool, e.g. `snow`) | `{"*": "ask", "sql *": "allow"}` |

### TUI Agent Switching

Press `tab` to cycle through primary agents (mode=`agent`, hidden=false) in the TUI. The active agent is shown in the status bar. Agent switching applies to the next new session.

### Flow step templates (`include` / `extends`)

Flow files can share step definitions: a top-level `include:` lists files of `.`-prefixed step templates that steps pull in via `extends:`. See [`docs/flows.md`](docs/flows.md#shared-step-templates-include--extends) and the `flow-creator` skill (`.agents/skills/flow-creator/`) for authoring; the implementation and its load-order / merge / reflection invariants live in `internal/flow/include.go` (heavily commented) and `openspec/changes/archive/2026-08-04-flow-step-includes/design.md`.

### Chat Bridge

Telegram / Slack / Mattermost adapters live in-process under `internal/bridge/` and mount HTTP routes under `/router/*` on the existing API mux. The bridge boots when `.opencode.json` has a non-empty `router` section with at least one enabled channel identity. Full docs: [`docs/bridge.md`](docs/bridge.md).

Things to know when working in the codebase:

- **Package layout**: `internal/bridge/` holds types only (no internal deps); orchestrator code lives in `internal/bridge/service/`; per-platform adapters under `internal/bridge/{slack,telegram,mattermost}/`. The split is required to break the import cycle `bridge.service → llm/agent → llm/tools → bridge`.
- **Per-session dispatch goroutine**: each bound session owns one inbound-handling goroutine (cap 16 inbound, never drop) + one parts-handling goroutine (cap 64 parts, drop-oldest). Tool-update streaming runs in parallel with `agent.Run` — both run concurrently so tool icons interleave with the agent's progress instead of arriving after the final reply.
- **Sub-package config**: `cfg.Router.PermissionMode` (`allow` / `deny` / `ask` / empty) determines whether the bridge auto-resolves agent permission requests on bridge-owned sessions (direct bindings or subagent sessions whose `root_session_id` matches a bound row). Unrecognised values fail-safe to deny with a one-shot WARN log.
- **`router_send` agent tool**: lives at `internal/llm/tools/router_send.go` (not under `internal/llm/agent/tools/`). The tools package declares a `BridgeSender` interface; the bridge service satisfies it without creating an import cycle. The tool's description is rebuilt dynamically per registration from the live `cfg.Router` snapshot.
- **Single-writer election**: the bridge takes a per-identity lock to prevent two opencode processes from owning the same chat identity — SQLite uses `flock` on `<dataDir>/bridge.lock`; MySQL uses `GET_LOCK` on a dedicated `*sql.Conn`. Adapter launch fails cleanly if another process already owns the identity.
- **Cost attribution**: each `task` run adds only its own spend (child cost minus the run's baseline) to the parent's `sess.Cost` via `rollUpSubagentCost` in `agent-tool.go`, even on canceled/error paths; `task_cost_ledger.go` keeps one run plus roll-up per task session in flight. Stored cost changes only through the single-statement `session.Service.AddCost` / `RecordUsage` / `RecordCompaction` — `Save` never writes it. The bridge's `/sessions` and `/session` commands use this aggregated value.
- **`tools.GetContextValues(ctx)`** returns `(sessionID, messageID)`; the bridge dispatcher injects both before calling `agent.Run`. Subagent sessions inherit `sessionID` from `taskSession.ID` and `root_session_id` from the parent — this is the link the bridge's `PermissionRouter` and parts demux use to scope to "bridge-owned" sessions.

## TUI Pitfalls

### Background color gaps in dialogs/pages

`lipgloss.JoinVertical` and `lipgloss.JoinHorizontal` produce lines of different widths. Shorter lines (e.g. a button row) leave cells with no background, which render as black. **Always** wrap the final rendered string with `styles.ForceReplaceBackgroundWithLipgloss(rendered, bg)` before returning from `View()`. This forces every ANSI cell to the theme background. See `internal/tui/styles/background.go` for the implementation and `internal/tui/page/crons.go` or `internal/tui/components/dialog/missed_crons.go` for usage examples.

### Value-receiver Update and shared state

`appModel.Update` uses a **value receiver** (`func (a appModel) Update`). Bubbletea dereferences the pointer returned by `New()`, copies the struct, mutates the copy, and stores the returned copy. The original `*appModel` is never updated again. **Never** capture the model pointer in a closure that outlives `New()` — the closure will read stale zero-values. Instead, store shared mutable state on `*app.App` (which is a pointer field that survives copying) using `atomic.Value` or a mutex. See `App.SetActiveSessionID` / `App.ActiveSessionID` for the pattern.
