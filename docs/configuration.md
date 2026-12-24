# Configuration

OpenCode reads `.opencode.json` from the first of these that exists:

1. `./.opencode.json` (project directory)
2. `$XDG_CONFIG_HOME/opencode/.opencode.json`
3. `$HOME/.opencode.json`

The JSON Schema for the file is [`opencode-schema.json`](../opencode-schema.json); point your editor at it for completion and validation.

Any string value can reference the environment with `${VAR}` or `${VAR:-default}`, so secrets stay out of the file (`"apiKey": "${MY_KIMI_KEY}"`). An unset `${VAR}` without a default fails loading; `$${VAR}` keeps the text literal. Full rules: [config-env.md](config-env.md).

## Example

```json
{
  "data": {
    "directory": ".opencode"
  },
  "providers": {
    "anthropic": { "apiKey": "..." },
    "vertexai": {
      "project": "your-project-id",
      "location": "us-central1"
    }
  },
  "agents": {
    "coder": {
      "model": "vertexai.claude-opus-4-6",
      "maxTokens": 5000,
      "reasoningEffort": "high"
    },
    "explorer": {
      "model": "claude-4-5-sonnet[1m]",
      "maxTokens": 5000
    },
    "summarizer": {
      "model": "vertexai.gemini-3.0-flash",
      "maxTokens": 5000
    },
    "descriptor": {
      "model": "claude-4-5-sonnet[1m]",
      "maxTokens": 80
    }
  },
  "shell": {
    "path": "/bin/bash",
    "args": ["-l"]
  },
  "mcpServers": {
    "example": {
      "type": "stdio",
      "command": "path/to/mcp-server",
      "args": []
    }
  },
  "lsp": {
    "gopls": {
      "initialization": { "codelenses": { "test": true } }
    }
  },
  "sessionProvider": { "type": "sqlite" },
  "skills": { "paths": ["~/my-skills"] },
  "permission": {
    "skill": { "*": "ask" },
    "rules": {
      "bash": { "*": "ask", "git *": "allow" },
      "edit": { "*": "allow" },
      "read": { "/proc/*": "deny" }
    }
  },
  "webSearch": {
    "providers": {
      "tavily": {
        "baseUrl": "https://api.tavily.com/search",
        "apiKey": "env:TAVILY_API_KEY",
        "description": "Web search via Tavily"
      }
    }
  },
  "webFetch": { "maxOutputBytes": 51200 },
  "autoCompact": true,
  "debug": false
}
```

## Where each section is documented

| Key | Guide |
|-----|-------|
| `providers` | [Providers & models](providers.md) |
| `customModels` | [Config-defined models](providers.md#config-defined-models) |
| `agents`, `agentPaths` | [Agents](agents.md) |
| `permission` | [Permissions](#permissions) below, [tool permissions](tool-permissions.md) |
| `autoCompact` | [Compaction](compaction.md) |
| `shell`, `toolEnv`, `webFetch` | [Built-in tools](tools.md) |
| `maxTurns`, `toolCallTimeoutSeconds` | [Agent fields](agents.md#agent-fields) (top-level values are the defaults) |
| `mcpServers` | [MCP servers](mcp.md) |
| `cliTools` | [Workspace CLI tools](cli-tools.md) |
| `lsp`, `disableLSPDownload` | [LSP](lsp.md) |
| `skills` | [Skills](skills.md) |
| `listingScope` | [Per-run listing scope](skills.md#2-scope-the-listing-per-flow-run) |
| `contextPaths`, `contextDiscovery` | [Context files](context.md) |
| `flowPaths` | [Flows](flows.md) |
| `hooks` | [Hooks](hooks.md) |
| `router` | [Chat bridge](bridge.md) |
| `backgroundTasks` | [Background tasks](background-tasks.md) |
| `memory` | [Project memory](memory.md) |
| `telemetry` | [Telemetry & Langfuse](telemetry.md) |
| `sessionProvider` | [Session providers](session-providers.md) |
| `structOutputSchemaDelivery` | [Structured output](structured-output.md) |
| `tui` | [TUI](tui.md) |

## Permissions

Each tool call resolves to `allow` (run immediately), `deny` (blocked) or `ask` (prompt the user; the default). Resolution order:

1. **Agent tool disable**: `agents.coder.tools.bash = false` → deny
2. **Agent-specific**: `agents.coder.permission.bash.{"git *": "allow"}`
3. **Global**: `permission.rules.bash = "ask"` or `permission.skill.internal-* = deny`
4. **Default**: ask

Each key takes either a single action or an object of glob patterns:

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

| Key | Pattern matches | Example |
|-----|-----------------|---------|
| `skill` | Skill name | `{"internal-*": "allow", "*": "ask"}` |
| `bash` | Command | `{"*": "ask", "git *": "allow"}` |
| `edit` | File path | `{"*": "deny", "src/**/*.go": "allow"}` |
| `read` | File path | `{"*": "allow", "*.env": "deny"}` |
| `task` | Subagent name | `{"*": "allow", "explorer": "allow"}` |
| `<cli tool name>` | Argument string of a [workspace CLI tool](cli-tools.md) | `{"*": "ask", "sql *": "allow"}` |

Non-interactive runs (`-p`, flows) auto-approve every `ask`; in the TUI, [auto-approve](tui.md#auto-approve) does the same per session. `deny` always holds.

## Environment variables

Provider credentials (`ANTHROPIC_API_KEY`, `VERTEXAI_PROJECT`, `AWS_REGION`, …) are listed in [providers.md](providers.md#credentials).

| Variable | Default | Purpose |
|----------|---------|---------|
| `LANGFUSE_PUBLIC_KEY` | | Langfuse public key ([guide](telemetry.md)) |
| `LANGFUSE_SECRET_KEY` | | Langfuse secret key |
| `LANGFUSE_BASE_URL` | `https://cloud.langfuse.com` | Langfuse host URL |
| `LANGFUSE_TRACING_ENVIRONMENT` | | Langfuse trace environment when `telemetry.langfuse.environment` is unset ([guide](telemetry.md#trace-environment)) |
| `OPENCODE_USER_ID` | | User ID for telemetry (overrides config) |
| `SHELL` | | Default shell |
| `OPENCODE_SESSION_PROVIDER_TYPE` | `sqlite` | Session storage backend (`sqlite` or `mysql`) |
| `OPENCODE_MYSQL_DSN` | | MySQL connection string |
| `OPENCODE_FILE_OP_TIMEOUT` | `180` | Timeout in seconds for glob/grep file operations |
| `OPENCODE_PROVIDER_STREAM_INACTIVITY_TIMEOUT` | `300` | Seconds to wait for next SSE event before treating stream as stalled |
| `OPENCODE_MAX_REPEAT_CALLS` | `3` | Completed calls with identical arguments and results before loop detection triggers; persisted inbox messages and actual user answers reset the streak; automatic defaults do not |
| `OPENCODE_SERVER_PASSWORD` | | HTTP Basic Auth password for `opencode serve` ([guide](server.md)) |
| `AGENTS_MEMORY_HOME` | `~/.agents/memory` | Project-memory store root for this launch; overrides `memory.directory` ([guide](memory.md)) |
| `OPENCODE_TOOL_ENV_DENY` | | Comma-separated extra variable names (or globs) hidden from every process OpenCode starts ([details](tools.md#tool-environment)) |
| `OPENCODE_CLI_TOOLS_TIMEOUT` / `_MAX_TIMEOUT` / `_MAX_OUTPUT_BYTES` | | Limits for workspace CLI tools that a manifest leaves unset ([guide](cli-tools.md)) |
| `OPENCODE_DEV_DEBUG` | `false` | Enable development debug logging |
| `OPENCODE_DISABLE_LSP_DOWNLOAD` | `false` | Disable automatic LSP binary downloads |
| `OPENCODE_DISABLE_CLAUDE_SKILLS` | `false` | Disable `.claude/skills/` discovery |
| `OPENCODE_DISABLE_CRON` | | Disable cron scheduling entirely ([guide](cron-and-heartbeat.md)) |
| `RUN_AS_DAEMON` | | `true` enables daemon provider policy and authenticated [idle restart leases](server.md#idle-daemon-restart) |
| `OPENCODE_MEDIATED_HEARTBEAT_OWNER` | unset | Select a single managed daemon for [scheduled chat checks](./cron-and-heartbeat.md#scheduling-behind-an-orchestrator). Format `<OPENCODE_BRIDGE_JOB_ID>/<slack or mattermost>/<identity>`. |
| `OPENCODE_DAEMON_PROVIDER` | `bedrock` | One inference provider for the daemon, either `bedrock` or `kimi` |

### Daemon inference

With `RUN_AS_DAEMON=true`, the daemon permits only Bedrock by default.
To use Kimi instead, set `OPENCODE_DAEMON_PROVIDER=kimi` in the daemon
process. Set `LOCAL_ENDPOINT` to an HTTP or HTTPS gateway origin and
`LOCAL_ENDPOINT_API_KEY` to its virtual key. Configure the workspace
to reference the same settings after expansion:

```json
{
  "providers": {
    "kimi": {"baseURL": "${LOCAL_ENDPOINT}", "apiKey": "${LOCAL_ENDPOINT_API_KEY}"}
  },
  "agents": {"coder": {"model": "kimi.kimi-k3.1-pro-highspeed"}}
}
```

All configured agent models must use the selected provider. The Kimi daemon
defaults to K3.1 Pro Highspeed. A missing or disabled Kimi configuration,
different endpoint or key, custom provider headers, and unknown provider
settings fail closed. Requests and token estimates do not follow redirects.
The same provider policy covers saved sessions, selectors and subagents.
Idle restart leases remain active. Flow and pool processes without daemon
mode use their ordinary providers.

### Agent dynamicFlow

An agent may opt into persistent TUI workflows with
`"dynamicFlow": {"enabled": true, "flowComplexity": "M"}`. Both fields belong to
`agents.<id>`; the same object works in custom-agent YAML frontmatter. The feature
is disabled by default and restricted to primary agents. Omit `flowComplexity`
for automatic sizing, or choose exactly `XS`, `S`, `M`, `L`, `XL`, `XXL` to set a
fixed ceiling. Invalid sizes fail configuration validation. See
[dynamic workflows](flows.md#dynamic-flows-in-the-tui) for runtime limits,
OpenSpec requirements and profile-scoped persistence.

## MCP composition

`mcpComposition.mode` defaults to `allowlist`. This mode requires a nonempty `readTools` list of exact, case-sensitive, reviewed MCP endpoint names. Set `mode: "auto"` to also accept granted endpoints with an explicit read-only annotation from a configured MCP server. `readTools` is optional in auto mode and can include reviewed endpoints whose server supplies no annotation. An explicit false annotation always vetoes eligibility. Names must be nonempty, at most 256 bytes, and contain no whitespace, control characters or wildcard syntax. Duplicates are rejected. Agents must explicitly grant `mcp_compose` and already have access to every child. See [MCP read composition](mcp.md#bounded-read-composition-opt-in).

### Mattermost callback URL

`OPENCODE_BRIDGE_ACTION_URL_BASE` sets the externally reachable base URL for Mattermost question buttons. A blank value uses `OPENCODE_BRIDGE_REGISTRAR_URL`. See [bridge configuration](bridge.md).
