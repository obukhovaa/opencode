# Telemetry & Observability

OpenCode supports telemetry for tracking LLM usage, costs, and agent behavior. This includes direct [Langfuse](https://langfuse.com) integration for tracing, as well as provider-level metadata injection.

## Langfuse Integration

Langfuse provides LLM observability with traces, generations, tool calls, token usage, and cost tracking. OpenCode sends telemetry via the OpenTelemetry (OTLP) protocol directly to Langfuse — no proxy or collector required.

### What Gets Traced

| Langfuse Concept | OpenCode Source | Description |
|---|---|---|
| **Session** | Root session ID | Groups all traces for a conversation (including subagent sessions) |
| **Trace** | Agent turn | One trace per `processGeneration` call — covers the full tool-use loop. With `telemetry.generations` enabled for the agent, trace input is the user message that started the turn and trace output is the final assistant response (or structured output). A run [interrupted](#run-metadata) while it waited for the user's answer uses the question’s nonblank `message` as its output, falling back to the last reply text or a neutral marker |
| **Generation** | LLM API call | Each `StreamResponse`/`SendMessages` call with model, tokens, cost, timing. With `telemetry.generations` enabled for the agent, input is the exact request payload (system prompt + message history, chat format) and output is the exact response (content, reasoning, tool calls, finish reason) |
| **Tool** | Tool execution | Each tool call with name, timing, optional input/output. A failed call is at level `ERROR`. A `question` cut off by a shutdown or cancellation while it waited for the user's answer is not: it keeps level `DEFAULT`, with the reason in its status message |
| **Span: `background_wait`** | Flow/headless event wait | Actual suspension between model calls, with numeric `suspended_ms`, `wake_reason`, `trigger`, report count and pending task counts. Separate from the immediate `yield` tool acknowledgement. See [background task metrics](background-tasks.md#working-and-waiting). |

[Langfuse v4 aggregates sessions and users by observation](https://langfuse.com/integrations/native/opentelemetry/migration-to-v4#propagate-trace-context-to-observations).
OpenCode attaches the root trace name, session ID, user ID, tags and release to every nested agent, generation, tool call and background wait. These observations also carry the trace's redacted `requester`, `team`, `flow_id`, `flow_step_id` and `flow_step_iteration` metadata when present, with the configured namespace. A nested agent keeps its own run metadata on its observation.

Only generations carry token counts and costs. This attribution works with input and output capture disabled and applies to newly exported spans. Historical sessions with IDs only on the root can still show costs in the trace detail while their session totals are blank.

A generation's `usage_details` carry `input` (uncached input, cache writes and cache reads together), `output` and `total`, plus `cache_read` and `cache_creation` when non-zero and `thinking` when the provider breaks it out: the part of `output` the model spent reasoning (Anthropic `output_tokens_details.thinking_tokens`, OpenAI-compatible `completion_tokens_details.reasoning_tokens`). `thinking` is already inside `output` and `total`, and the cost is sent explicitly, so it changes neither. It is the measure of how much a model thought, since the reasoning text a Claude model returns is a summary.

### Setup

1. Get your API keys from [Langfuse](https://langfuse.com) (Settings > API Keys)
2. Configure in `.opencode.json`:

```json
{
  "telemetry": {
    "langfuse": {
      "enabled": true,
      "publicKey": "env:LANGFUSE_PUBLIC_KEY",
      "secretKey": "env:LANGFUSE_SECRET_KEY",
      "baseURL": "https://cloud.langfuse.com"
    }
  }
}
```

Or set environment variables directly:

```bash
export LANGFUSE_PUBLIC_KEY=pk-lf-...
export LANGFUSE_SECRET_KEY=sk-lf-...
export LANGFUSE_BASE_URL=https://cloud.langfuse.com  # optional, this is the default
export LANGFUSE_TRACING_ENVIRONMENT=dev              # optional, see Trace Environment
```

### Langfuse Config Fields

| Field | Type | Required | Description |
|---|---|---|---|
| `enabled` | bool | yes | Enable/disable Langfuse tracing |
| `secretKey` | string | yes | Langfuse secret key. Supports `env:VAR_NAME` syntax |
| `publicKey` | string | yes | Langfuse public key. Supports `env:VAR_NAME` syntax |
| `baseURL` | string | no | Langfuse host URL. Falls back to `LANGFUSE_BASE_URL` env var, then `https://cloud.langfuse.com` |
| `environment` | string | no | Langfuse trace environment (e.g. `dev`, `prod`). Supports `env:VAR_NAME` syntax. Falls back to `LANGFUSE_TRACING_ENVIRONMENT` env var. See [Trace Environment](#trace-environment) |
| `prompts` | object | no | Langfuse Prompt Management (see [below](#langfuse-prompt-management)). Independent of `enabled` — prompts may be used without tracing. |

### Trace Environment

Langfuse files every trace under an [environment](https://langfuse.com/docs/observability/features/environments), `default` unless one is set. Set `telemetry.langfuse.environment` to keep the traces of separate deployments apart, for example `dev` and `prod` sending to one Langfuse project:

```json
{
  "telemetry": {
    "langfuse": {
      "enabled": true,
      "environment": "env:AGENT_ENV"
    }
  }
}
```

The value is resolved like the keys: a literal, an `env:VAR_NAME` reference, or, when the field is empty, the `LANGFUSE_TRACING_ENVIRONMENT` variable that Langfuse's own SDKs read. A resolved value is set on the OpenTelemetry resource of every exported span as both `langfuse.environment` and `deployment.environment.name`. With nothing set, opencode adds no environment attribute and the resource it builds is the same as before.

The OpenTelemetry SDK also merges `OTEL_RESOURCE_ATTRIBUTES` into the resource of every exported span, with opencode's own keys winning. So when no environment resolves from the field or `LANGFUSE_TRACING_ENVIRONMENT`, or the resolved one is dropped as invalid, an environment set there (for example `OTEL_RESOURCE_ATTRIBUTES=langfuse.environment=staging`) is still exported, and opencode does not validate it. Traces land in `default` only when none of these sets one.

Langfuse accepts lowercase letters, digits, `-` and `_` only, at most 40 characters, and no name starting with `langfuse`. A value that breaks the rule is dropped with a warning in the log that names the value and the reason, and tracing carries on without it; it never fails startup. A value containing `$` gets a warning that it looks like an unexpanded placeholder: a deployment that fills `$VAR` placeholders in `.opencode.json` before opencode reads it did not fill this one.

### Trace Hierarchy

A typical conversation produces this structure in Langfuse:

```
Session: abc-123
├── Trace: coder (agent turn 1)
│   ├── Generation: coder/claude-sonnet-4-6
│   ├── Tool: bash
│   ├── Tool: read
│   ├── Generation: coder/claude-sonnet-4-6
│   ├── Tool: edit
│   └── Generation: coder/claude-sonnet-4-6
├── Trace: explorer (subagent)
│   ├── Generation: explorer/claude-sonnet-4-6
│   ├── Tool: glob
│   └── Generation: explorer/claude-sonnet-4-6
└── Trace: descriptor (title generation)
    └── Generation: descriptor/gemini-3.0-flash
```

The descriptor trace appears only for attended sessions (TUI, chat bridge, API, interactive flow steps). Unattended ones — non-interactive flow steps, headless `-p` runs, cron jobs that fire while no TUI or chat binding watches their session, and the subagents they spawn — skip title generation.

A subagent the `task` tool runs in the foreground nests inside its caller's trace as an observation. Its metadata (`agent_id`, `session_id`, `model_id`, `parent_session_id`, `requester`, flow args, [run metadata](#run-metadata)), input and output are written on that observation, so the caller's trace keeps its own values. A subagent session run on a detached context, such as an async subagent or a subagent session auto-resumed after a background task, has no caller trace to nest in. It gets a trace of its own and records its metadata at trace level, as a root run does.

### Flow Tracing

When running [flows](flows.md), traces are enriched with flow context:

- **Trace name** becomes `agentID/flowID/stepID` (e.g., `coder/deploy/analyze`)
- **Metadata** includes `flow_id`, `flow_step_id`, and any matched flow args (as bare keys, no prefix)
- **Tags**: on a pool pod, a run started through `POST /flow` carries a `flow:<flowID>` tag. It replaces any `flow:` tag from `telemetry.tags` (a pool pod boots with `flow:none` and serves many flows), the same way the run's `identity:` and `team:` tags replace the pod's boot-time ones. The run's tags apply to the whole process while it runs, so a server outside pool mode, which may serve chat turns alongside the run, does not publish the `flow:` tag. A flow started with `opencode serve --flow` keeps the configured `flow:` tag.

```
Session: deploy-flow-abc123
├── Trace: coder/deploy/analyze      [flow_id=deploy, flow_step_id=analyze]
├── Trace: coder/deploy/implement    [flow_id=deploy, flow_step_id=implement]
└── Trace: coder/deploy/verify       [flow_id=deploy, flow_step_id=verify]
```

## Telemetry Config Reference

The `telemetry` section in `.opencode.json` controls all telemetry behavior:

```json
{
  "telemetry": {
    "userId": "artem@example.com",
    "tags": ["team:platform", "env:dev"],
    "defaultTags": ["agent"],
    "langfuse": { ... },
    "tools": { ... },
    "flowArgs": ["ticket_id", "project*"]
  }
}
```

### Fields

| Field | Type | Description |
|---|---|---|
| `userId` | string | User identifier for traces and provider metadata. Overridden by `OPENCODE_USER_ID` env var. If neither is set, an auto-generated UUID is used. |
| `tags` | string[] | Static tags attached to every trace and provider metadata request (e.g., `["team:platform", "env:prod"]`). |
| `defaultTags` | string[] | Predefined dynamic tag keys. Currently only `"agent"` is supported — adds the active agent name as a tag. |
| `langfuse` | object | Langfuse configuration (see [above](#langfuse-config-fields)). |
| `tools` | object | Controls tool input/output logging (see [below](#tool-io-logging)). |
| `generations` | object | Controls LLM request/response logging (see [below](#llm-request--response-logging)). |
| `flowArgs` | string[] | Flow argument names to extract into Langfuse trace metadata. Supports wildcards (e.g., `"ticket_id"`, `"project*"`, `"*"`). |
| `metadataNamespace` | string | Prefix for custom metadata keys. When set, keys like `flow_id` become `namespace.flow_id` — grouping them in the Langfuse UI while keeping each independently filterable. Empty (default) preserves flat keys. |
| `requester` | string | Fallback value for the trace's `requester` metadata — the person a run works for. Used only when no per-turn requester is known (see [Requester](#requester)). Set it on a single-user deployment; leave it empty when several people share the agent. |

### Secret Redaction

Everything captured below — tool input/output, LLM request/response, trace input/output, span metadata and error messages — is scanned for credentials and rewritten **before** the span is exported. This is on by default.

It exists because it had to: a 90-day scan of a production Langfuse project found 13 distinct live credentials sitting in plaintext tool spans (GitLab PATs, Slack bot tokens, AWS access keys, and the Langfuse key the exporter itself writes with). The original design treated the 10KB truncation cap as the mitigation for sensitivity, but a `.env` file or an `aws configure` dump is far under 10KB and passed through whole. Langfuse offers no way to restrict who can see input/output within a project, so the only control that holds is client-side, before the data leaves the process.

```json
{
  "telemetry": {
    "redaction": {
      "enabled": true,
      "mode": "fingerprint",
      "pii": false,
      "disableBuiltins": [],
      "rules": [
        { "name": "piano-internal-id", "pattern": "PI-[0-9]{12}" }
      ],
      "allowlist": []
    }
  }
}
```

| Field | Type | Description |
|---|---|---|
| `enabled` | bool | Master switch, default `true`. Set `false` to export payloads unredacted. |
| `mode` | string | Marker form: `fingerprint` (default), `strict`, or `remove`. See below. |
| `pii` | bool | Enable the personal-data group (email, IPv4, IPv6, phone). Default `false`. |
| `disableBuiltins` | string[] | Built-in detector names to switch off. An unknown name fails config loading. |
| `rules` | object[] | Your own detectors: `{name, pattern, group?, replacement?}`. |
| `allowlist` | string[] | Literal values never to redact, even when a detector matches. |

#### Built-in detectors

| Name | Catches |
|---|---|
| `gitlab-pat` | `glpat-…` (body ≥16 chars — the short legacy shape is real and a `{20,}` pattern misses it) |
| `slack-token` | `xoxb-`/`xoxp-`/`xoxa-`… |
| `aws-access-key-id` | `AKIA`/`ASIA`/`AROA`… + 16 |
| `langfuse-key` | `sk-lf-…` / `pk-lf-…` |
| `anthropic-key` | `sk-ant-…` |
| `github-token` | `ghp_`/`gho_`/`ghu_`/`ghs_`/`ghr_` |
| `jwt` | Three-segment JWTs |
| `private-key` | `-----BEGIN … PRIVATE KEY-----` blocks |
| `url-userinfo` | The password in `https://user:secret@host` |
| `auth-header` | The credential after `Authorization: Bearer/Basic/Token` |
| `secret-assignment` | The value in `ANYTHING_TOKEN=…`, `*_SECRET=…`, `*_PASSWORD=…`, `*_API_KEY=…` |
| `generic-sk` | `sk-`/`pk-` keys of unknown provider (gated, see below) |

The three positional detectors — `url-userinfo`, `auth-header`, `secret-assignment` — are the ones that earn their keep. They match on *position*, not shape, so they catch a credential whose format nobody has seen yet — `url-userinfo` alone covers the single largest finding in the incident, a PAT embedded in a fetched URL 300 times over.

#### Why `sk-` is special-cased

A naive `sk-[A-Za-z0-9_-]{20,}` is badly polluted in practice. Real strings from the production corpus that it matches: `sk-clusters-fork-ebs-csi-metrics`, `sk-id-token-refresh-fails`, `sk-mitigation-plan-scan` — these are fragments of `task-`, `risk-` and `disk-` followed by ordinary hyphenated English.

Entropy does not separate them. Measured over the corpus, the real key `glpat-7Fq2MxVn8KpLdR4T` and the false positive `sk-for-sync-with-upstream-id` both score exactly 4.00 bits/char. `generic-sk` therefore accepts a candidate only when its body is ≥40 characters, **or** contains an uppercase letter and no lowercase-alphabetic word segment. Prefix-specific detectors are not subject to this gate.

#### Markers and fingerprints

In the default `fingerprint` mode a match becomes `[REDACTED:gitlab-pat:38e77b]`, where the suffix is the first 6 hex of the SHA-256 of the value. That answers the question incident response actually asks — "is this the same token in all 600 spans, or 600 different ones?" — without exposing anything. `strict` drops the fingerprint; `remove` deletes the value outright.

Redaction is re-entrant: a marker already present in a payload is left alone, so a subagent's redacted output keeps its original detector name and fingerprint when it is nested into a parent span.

#### Writing your own rule

`pattern` is a Go (RE2) regular expression. **RE2 has no lookahead or lookbehind** — this is the most common first mistake, and config loading will tell you so by name. Match the surrounding text instead and point `group` at the capture group holding the secret:

```json
{ "name": "internal-header", "pattern": "X-Internal-Key:\\s*(\\S+)", "group": 1 }
```

A malformed pattern, an unknown `disableBuiltins` name, a duplicate rule name or an out-of-range group **fails startup** rather than being skipped — a filter that silently drops a mistyped rule is worse than no filter, because you believe you are covered.

#### What is deliberately not redacted

Span names, tool names, timings, token usage, cost, model name, session and user ids. These carry most of the diagnostic value and none of the risk.

### Tool I/O Logging

By default, tool spans record only the tool name and timing. To include input/output content in traces, enable tool logging:

```json
{
  "telemetry": {
    "tools": {
      "enabled": true,
      "logInput": ["bash", "read", "edit"],
      "logOutput": ["bash", "grep"]
    }
  }
}
```

| Field | Type | Description |
|---|---|---|
| `enabled` | bool | Master switch. When `false`, no tool input/output is logged regardless of other fields. |
| `logInput` | string[] | Tool name patterns whose input should be logged. Supports wildcards (`"*"` = all tools, `"datadog*"` = prefix match), matched case-insensitively. If empty, no inputs are logged. |
| `logOutput` | string[] | Tool name patterns whose output should be logged. Same wildcard support. If empty, no outputs are logged. |

Tool input/output is truncated to 10KB, after redaction has run over it (see [Secret Redaction](#secret-redaction)). Error output is always logged regardless of `logOutput` patterns — errors are diagnostic, and they are redacted too.

### LLM Request / Response Logging

By default, generation observations record only model, tokens, cost and timing — the prompt and completion themselves are **not** sent to Langfuse. Enable `telemetry.generations` to capture them, selecting agents by ID:

```json
{
  "telemetry": {
    "generations": {
      "enabled": true,
      "logInput": ["workhorse", "coder"],
      "logOutput": ["*"]
    }
  }
}
```

| Field | Type | Description |
|---|---|---|
| `enabled` | bool | Master switch. When `false` or absent (default), no prompt or completion content is logged regardless of other fields. |
| `logInput` | string[] | Agent ID patterns whose **request** payload is logged — the system prompt plus the cleaned message history, rendered in chat format. Also sets the trace-level input. Supports wildcards (`"*"` = all agents, `"sub*"` = prefix match). If empty, no request payloads are logged. |
| `logOutput` | string[] | Agent ID patterns whose **response** is logged — content, reasoning, tool calls and finish reason. Also sets the trace-level output. Same wildcard support. If empty, no responses are logged. |

Notes:

- Patterns match the agent ID that issued the call, case-insensitively. Built-in agents that serve a specific job use their own ID, so they are selectable independently: `descriptor` (title generation), `summarizer` (compaction / recap), plus any configured agent (`coder`, `workhorse`, custom markdown agents, …).
- Payloads are truncated to 400KB per attribute. Binary attachments are summarized (`[binary attachment: <mime>, N bytes]`), never embedded.
- **This is the full conversation.** An opted-in agent sends the entire message history — including tool results embedded in it — to Langfuse, independently of the per-tool `logInput`/`logOutput` patterns above, which only govern the dedicated tool observations. Opt in per agent rather than using `"*"` when any agent handles sensitive content.
- Reasoning (thinking) blocks and replayed Anthropic server-side tool-search blocks are included, since both are part of the outgoing request. Redacted thinking blocks are noted but their opaque payload is never embedded.
- On Claude models with adaptive thinking the request asks for `thinking.display: "summarized"`, so reasoning is the model's summarized thinking. Without it, Claude Opus 4.7 and later and the Claude 5 family return each thinking block empty, with only its signature. Billing is the same either way: output is billed on the full thinking tokens, and a replayed block costs its thinking tokens as input whatever its displayed text.
- Enabling this materially increases export volume (up to ~800KB per LLM call versus a few hundred bytes). Spans are exported gzipped and in batches; a batch that still exceeds the ingestion endpoint's body limit is rejected whole — losing traces that carried no payload alongside the large ones. Scope `logInput`/`logOutput` to the agents you are actually debugging, and if you run `"*"` across a busy multi-agent fleet, consider lowering the OTel batch size (`sdktrace.WithMaxExportBatchSize`, currently the SDK default of 512, in `internal/langfuse/client.go`).

### Flow Args

When using flows, you can extract business-critical arguments into Langfuse trace metadata for filtering and analysis:

```json
{
  "telemetry": {
    "flowArgs": ["ticket_id", "environment", "project*"]
  }
}
```

Each matched arg appears as a dedicated metadata field (e.g., `ticket_id`). Values are truncated to 200 characters. Only top-level args are checked.

A matched arg is taken from the args the current run supplied, when it supplied a non-blank value, and from the step's args otherwise. A step resumed from its persisted `flow_states` row (a woken or recovered step), and every step after it, is therefore stamped with the run that executes it: a continuation job's `c2_job_id`, not the first job's. Only the trace metadata follows the run; the step's prompt, its routing predicates and its persisted row keep the step's args.

### Requester

Every trace carries a `requester` metadata field naming the person the run is working for, so traces can be filtered by who asked for the work even when many people share one agent. The value is chosen per trace, first match wins:

1. A flow arg named `requester` listed in `flowArgs` — set by whatever launched the flow, and taken from the current run like every [flow arg](#flow-args), so a resumed step is attributed to the requester of the run that resumed it. An empty or whitespace-only value counts as absent.
2. The author of the chat message that started the turn, when the agent runs behind the chat bridge. Each turn is attributed separately, so a thread several people post in records each message's author. Slack resolves the author's user id (workspace `U…` or Enterprise Grid `W…`) to an email address via `users.info`, which needs the `users:read` and `users:read.email` scopes; a profile without an email falls back to the Slack user id. Telegram and Mattermost turns carry the raw platform user id (Telegram's numeric user id, Mattermost's user id), and inbound forwarded to `/router/inbound` carries the `authorId` the forwarder sets. A resolved author is cached for an hour. A lookup is bounded by a 3 s timeout, so it delays an author's turn by at most that; a failed lookup falls back to the user id and is cached for 5 minutes, so a missing scope or an unknown user costs one `users.info` call and one warning per author every 5 minutes rather than on every message.
3. For a scheduled job (the `cron` tool), the requester of the turn that created the job, resolved as for that turn's trace: a `requester` flow arg when the job is created inside a flow step, else the turn's per-turn requester. It is stored with the job (clamped to 320 bytes) and replayed on every run.
4. The static `telemetry.requester` from config.

When none applies, the field is omitted. Subagents spawned during a turn — synchronous or async — inherit the turn's requester, as do the turn's session-title generation, where one runs (an interactive flow step's `requester` arg included), and the turn that a background task's completion (async `task`, `bash` with `run_in_background`, `monitor`) auto-resumes. A chat-bridge `/compact` attributes its summarizer trace to the command's author, resolved as for a chat turn.

```json
{
  "telemetry": {
    "metadataNamespace": "app",
    "requester": "owner@example.com"
  }
}
```

With a namespace configured the key is `app.requester`, like every other custom key.

### Run Metadata

Every agent run (one `RunWith` call: a chat turn, a flow step, a subagent) records three facts on its trace, so a run can be measured without fetching its observations:

| Key | Set | Value |
|---|---|---|
| `max_turns` | when the trace is created | The run's effective turn budget: the caller's override (a flow step's `maxTurns`), else the global `maxTurns` / `--max-turns`, else the agent's `maxTurns`, else the default (100). |
| `turns_used` | when the run ends | Model calls the run's agent made, across every non-interactive re-entry after background tasks finish. The forced wrap-up call and stall, peer-reset and overflow recovery resends count. Without resends, a run that exhausted its budget reports `max_turns + 1`. A run that re-enters after background tasks gets a fresh inner budget each time, so `turns_used` can exceed `max_turns + 1`. A compaction's summarizer call is not counted: it is traced separately, under the `summarizer` agent. Recovery resends count as model calls in `turns_used`, but do not consume additional turns of the `max_turns` budget. |
| `finish_reason` | when the run ends | `end_turn` (any natural finish, including an accepted `struct_output`), `max_tokens` (the run's last model call stopped on the output-token limit, so its final reply is truncated; the loop does not continue a truncated reply, and one the run re-entered past after background tasks does not count), `turns_exhausted` (a turn-budget gate ended the run, even when the forced wrap-up call itself failed or was cancelled), `permission_denied` (a rejected permission prompt), `canceled` (the user or the caller cancelled the run), `interrupted` (the run was cancelled, by a process shutdown such as a redeploy or by the caller, while a `question` waited for the user's answer; the trace keeps the question’s message or the most recent visible reply, falling back to a neutral marker), or `error` (the run failed, panicked or ran past its deadline, a step timeout included). A cancellation or deadline counts even when it lands while a non-interactive run waits on background tasks or runs a tool, where the run still returns a result. A step deadline that ends a `question` wait is `error`, not `interrupted`. |

The keys are namespaced like every other custom key (`app.turns_used` with `"metadataNamespace": "app"`). They are counters, not content, so `telemetry.generations` does not gate them. A subagent nested in its caller's trace writes them as observation metadata, so they never replace the caller's (see [Trace Hierarchy](#trace-hierarchy)).

### Metadata Namespace

By default, custom metadata keys (`flow_id`, `agent_id`, flow args, etc.) are stored as flat top-level keys in Langfuse metadata. When multiple systems write metadata to the same traces, this can cause collisions or clutter.

Set `metadataNamespace` to group all OpenCode-specific metadata under a common prefix:

```json
{
  "telemetry": {
    "metadataNamespace": "app"
  }
}
```

This changes how metadata keys appear in Langfuse:

| Without namespace (default) | With `"metadataNamespace": "app"` |
|---|---|
| `flow_id` | `app.flow_id` |
| `flow_step_id` | `app.flow_step_id` |
| `ticket_id` | `app.ticket_id` |
| `agent_id` | `app.agent_id` |
| `session_id` | `app.session_id` |
| `turns_used` | `app.turns_used` |
| `opencode_version` | `app.opencode_version` |

Each prefixed key remains a top-level metadata entry in Langfuse and is independently filterable. Standard Langfuse attributes (`langfuse.session.id`, `langfuse.user.id`, `langfuse.trace.tags`, etc.) are not affected — only custom metadata keys are namespaced.

## Langfuse Prompt Management

Separate from tracing, Langfuse can also be the *source* of prompts rather
than a destination for them. With `telemetry.langfuse.prompts.enabled`, a
flow step or an agent type may reference a prompt stored in Langfuse by path
instead of inlining its text, so wording changes ship from the Langfuse UI
with no deploy.

It is worth naming the wart: fetching prompts is not observability, and this
is the one thing under `telemetry` that changes what the agent *does* rather
than what is recorded about it. It lives here because the credentials and
`baseURL` already resolve here, and duplicating them would create a second
way for a deployment to end up half-configured.

```json
{
  "telemetry": {
    "langfuse": {
      "publicKey": "env:LANGFUSE_PUBLIC_KEY",
      "secretKey": "env:LANGFUSE_SECRET_KEY",
      "baseURL": "env:LANGFUSE_BASE_URL",
      "prompts": {
        "enabled": true,
        "label": "production",
        "cacheTTL": "60s",
        "timeout": "10s",
        "warmup": true
      }
    }
  }
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `false` | Enable prompt management. When false, a `langfusePromptPath` reference fails to resolve. |
| `label` | string | `production` | Default label resolved for references that do not name one. Avoid `latest` — it moves on every save, so an unfinished edit in the UI would reach a running flow immediately. |
| `cacheTTL` | duration | `60s` | How long a resolved prompt is reused before re-fetching. This is the upper bound on how long a UI edit takes to reach a running process for flow steps and subagents — see [Freshness](#freshness-what-a-ui-edit-reaches-and-when) for primary agents. |
| `timeout` | duration | `10s` | Timeout for a single prompt fetch. |
| `warmup` | bool | `true` | Pre-fetch every prompt referenced by the flow and agent registries at startup, in the background. Failures are logged and never fail — or delay — the boot. |

**Credentials are shared with tracing, the switches are not.**
`prompts.enabled` with resolvable `publicKey` / `secretKey` is sufficient;
`telemetry.langfuse.enabled` may stay `false`. A deployment that manages
prompts in Langfuse but ships its traces elsewhere is a supported setup.

**Where references are declared:**

- Flow steps — `langfusePromptPath` / `langfusePromptLabel` in place of
  `prompt`. See [flows.md](flows.md#langfuse-managed-prompts).
- Agent types — the same two keys in place of the markdown body or the
  `prompt` field. See [agents.md](agents.md#langfuse-managed-system-prompts).

Either way, exactly one prompt source per definition; declaring both is a
load-time error, not a precedence rule.

**Templating dialect.** Prompt bodies stored in Langfuse use opencode's own
`${args.*}` / `${step.*}` placeholders, not Langfuse's `{{variable}}` syntax
— `{{…}}` passes through verbatim. One dialect for authors, at the cost of
the Langfuse playground not previewing variables.

### Freshness: what a UI edit reaches, and when

`cacheTTL` bounds the cache, but *when* a definition is re-resolved differs
by consumer, and this is worth knowing before relying on "edit in the UI, no
deploy":

| Consumer | Resolved | A UI edit reaches it |
|---|---|---|
| Flow step | Every step run | Within `cacheTTL` |
| Subagent (`task` tool) | Every spawn | Within `cacheTTL` |
| Agent with `mode: subagent` used by a flow step | Per step | Within `cacheTTL` |
| Primary agent (`mode: agent`) | Once, at startup | **On restart** |

Primary agents are built once by `InitPrimaryAgents` and held for the
process lifetime, with the resolved text baked into the provider's system
message — so for a long-lived `opencode serve` or TUI process, a primary
agent's system prompt is pinned to what it resolved at boot. Switching the
model re-uses that same text rather than re-fetching. Restart the process to
pick up an edit to a primary agent's prompt.

**Chat-type prompts** are accepted and flattened to text by joining their
`role: content` blocks in source order, with a log line. Both consumers take
a single string, so there is nowhere to put the message structure. Blocks
that carry no text — Langfuse's `placeholder` block, for instance — are
dropped, with a warning naming how many blocks were seen versus kept. A chat
prompt whose blocks carry *no* role or text at all (an array-valued
`content`, say) is a resolution error naming the shape rather than a
misleading "empty prompt".

**Failure behaviour.** A fetch failure with a cached copy serves the cached
copy and logs a warning — a step running last minute's prompt beats a step
that cannot run at all. A failure with nothing cached fails the step (or
agent construction) naming the path and the HTTP status. An empty or
whitespace-only prompt is a resolution error. The agent is never run on an
empty prompt, and never falls back to the built-in prompt for its name: that
would read as "Langfuse is being ignored", which is much harder to diagnose
than an error.

A failed fetch is remembered for a short floor (10s) before another is
attempted. Without it a sustained outage costs one full `timeout` per
caller, serialised — a fan-out of parallel steps over one prompt would stall
for minutes on a cached copy that was already available.

Note the asymmetry with boot: a primary agent whose prompt cannot be
resolved at startup is *skipped* — `InitPrimaryAgents` logs an error and
continues — so the agent is absent from the switcher rather than broken. If
it was the only primary agent, boot fails with `no primary agents has been
created`. Check the log for `resolving langfusePromptPath` if an agent
disappears.

## Provider Metadata

Separate from Langfuse, OpenCode can inject metadata directly into LLM API request bodies. This is configured per-provider:

```json
{
  "providers": {
    "anthropic": {
      "apiKey": "...",
      "metadata": {
        "sessionId": "session_id",
        "userId": "user_id",
        "tags": "tags"
      }
    }
  }
}
```

The `metadata` object maps built-in identifiers to the field names sent in the API request body:

| Key | Description | Resolved From |
|---|---|---|
| `sessionId` | Current session ID | Session context |
| `userId` | User identifier | `OPENCODE_USER_ID` > `telemetry.userId` > auto UUID |
| `tags` | Tag array | `telemetry.tags` + dynamic tags (e.g., agent name) |

### Provider Support

Not all providers handle metadata the same way:

| Provider | Metadata Support | Notes |
|---|---|---|
| **Anthropic** | Partial | Only `user_id` is a native field. Other fields are passed as extra fields. |
| **OpenAI** | Full | All fields supported. Arrays are joined as comma-separated strings. |
| **Gemini** | Full | Metadata passed in HTTP body `ExtraBody`. |
| **Bedrock** | None | **All metadata is stripped.** Bedrock's native API rejects unknown fields, and many proxies (e.g., litellm) also reject them. |
| **VertexAI** | Partial | Delegates to the underlying provider (Anthropic or Gemini). |

> **Tip:** If you're using Langfuse, you don't need provider metadata at all. Langfuse captures richer observability data (traces, tool calls, cost) independently of what the LLM API accepts. Provider metadata is useful when routing through observability proxies that read request bodies.

## Full Example

```json
{
  "telemetry": {
    "userId": "artem@example.com",
    "tags": ["team:composer"],
    "defaultTags": ["agent"],
    "metadataNamespace": "app",
    "langfuse": {
      "enabled": true,
      "publicKey": "env:LANGFUSE_PUBLIC_KEY",
      "secretKey": "env:LANGFUSE_SECRET_KEY"
    },
    "tools": {
      "enabled": true,
      "logInput": ["bash", "edit", "read"],
      "logOutput": ["*"]
    },
    "flowArgs": ["ticket_id", "project_name"]
  },
  "providers": {
    "anthropic": {
      "apiKey": "env:ANTHROPIC_API_KEY"
    }
  }
}
```

This configuration:
- Sends all traces to Langfuse with user ID and team tag
- Groups custom metadata under the `app.` prefix (e.g., `app.flow_id`, `app.agent_id`, `app.ticket_id`)
- Logs input for `bash`, `edit`, and `read` tools; logs output for all tools
- Extracts `ticket_id` and `project_name` from flow args into trace metadata
- Does not use provider-level metadata (recommended when using Langfuse)

## Attachment media (opt-in)

`telemetry.media` can replace binary placeholders in trace and generation input
with references to full attachments stored in Langfuse media. It is absent/off by
default. It does not enable file ingestion or change the provider request, session
history, attachment naming or retention.

```json
{
  "telemetry": {
    "media": {
      "enabled": false,
      "agents": ["my-file-agent"],
      "uploadTimeoutSeconds": 15
    }
  }
}
```

Upload and token lookup require enabled Langfuse tracing with credentials,
`media.enabled`, an agent ID matching `media.agents`, and generation input capture
for that agent (`telemetry.generations.enabled` and `logInput`). Agent patterns use
the same case-insensitive wildcard matcher as generation capture. Every render
checks the current agent: another agent's cached media never grants access.

**Text redaction does not cover media bytes.** Opt in only agents whose full files
may be retained in the Langfuse project. Text parts (including file-name lines)
keep the normal redaction policy. Confirm media storage is configured on your
Langfuse installation before enabling this setting; this repository enables no
agent or deployment automatically.

Each model call's history is scanned before sending. A process-wide LRU retains
up to 1024 `(MIME type, SHA-256)` keys and media IDs, not file bytes. Concurrent runs
share a registration for the same key. A later turn reuses the ID while cached;
after eviction or restart it registers again and skips upload when Langfuse
already has the bytes. New inbox attachments are ensured before the next call.

All uploads for an agent turn share `uploadTimeoutSeconds` (15 by default; zero uses the
default, and negative values warn and use it). Failure or timeout never fails the
turn: telemetry keeps `[binary attachment: <mime>, <N> bytes]`, and a later turn
tries again. Success renders `<name>: @@@langfuseMedia:type=<mime>|id=<id>|source=bytes@@@`
(`attachment` for an unnamed file). Operational warnings include only status,
a fixed reason code, media type and byte size; no filename, bytes, hash, presigned
URL or upstream error text.

Media upload attempts share a cumulative wait budget within one agent turn, including newly drained files. A failed file is retried on a later turn, not another model call in the same turn. Model/tool processing time does not consume this upload allowance. Positive timeout values beyond the representable duration saturate at that technical maximum rather than overflowing.
