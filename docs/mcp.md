# MCP Servers

OpenCode extends its tool set with [Model Context Protocol](https://modelcontextprotocol.io) servers declared under `mcpServers` in `.opencode.json`. To keep a large MCP fleet out of the context until it is needed, see [deferred tools](deferred-tools.md); to scope which agents get which MCP tools, see [tool permissions](tool-permissions.md).

## Configuration

```json
{
  "mcpServers": {
    "stdio-example": {
      "type": "stdio",
      "command": "path/to/server",
      "env": [],
      "args": []
    },
    "sse-example": {
      "type": "sse",
      "url": "https://example.org/mcp",
      "headers": { "Authorization": "Bearer token" }
    },
    "http-example": {
      "type": "http",
      "url": "https://example.com/mcp",
      "headers": { "Authorization": "Bearer token" }
    }
  }
}
```

A stdio server inherits OpenCode's environment minus the [tool environment deny list](tools.md#tool-environment); give it a denied value through its own `env` instead.

### `$NAME` in headers and per-run secrets

For HTTP and SSE servers, OpenCode resolves `$NAME` in header values whenever it builds a client for tool discovery or calls. It checks the current run's secrets first, then the server process environment. An unknown name stays literal. Outside MCP headers, `$NAME` stays literal too. See [environment references](config-env.md) for the separate `${NAME}` syntax that expands when configuration loads.

- **Run secrets.** Clients can pass a `runSecrets` object on `POST /flow` to `opencode serve`. Each key must match `[A-Za-z_][A-Za-z0-9_]*`. Each string value must be 8 bytes to 8 KiB, and the JSON-encoded map can be at most 16 KiB. Invalid input returns HTTP 422 with error `invalid_run_secrets` and field `runSecrets`. The response can name the offending key and never echoes a value. The current run stays unchanged.
- **Lifetime.** OpenCode uses these secrets only to resolve MCP headers. It keeps them in memory for the run, out of child process environments and session storage. When a run ends, OpenCode drops its secrets and closes its clients. Each accepted run replaces the previous set, including when it supplies no secrets. OpenCode discards discovery results that arrive after the secrets change. Pool workers report `runSecrets: true` in the `pool` block of `GET /global/health` and disable process dumps on Linux.
- **Environment.** Header lookup can read the server's environment even if the [tool environment deny list](tools.md#tool-environment) hides a variable from child processes. To catch misplaced references, list variable names in `AGENT_MCP_HEADER_ENV`, separated by commas or newlines. At startup, OpenCode warns for each reference to a listed name outside MCP headers. The warning identifies the key path, such as `agents.build.prompt`, and omits the value. Loading continues. An empty or unset list disables this check.
- **Redaction.** OpenCode replaces run secrets and environment values used in MCP headers with `[redacted]` in tool results, errors, discovered tool definitions, logs and debug output. It matches raw and JSON-escaped values longest first and skips values shorter than 8 bytes.

## Per-server tuning

- `callToolTimeoutSeconds` — override the per-tool-call timeout (default 5 minutes). Raise it for slow servers.
- `peerHeader` — name of an HTTP header that carries the chat-bridge peer id of the turn making the call (sse and http servers), e.g. `"peerHeader": "X-Peer-Id"`. The value comes from the bridge's authenticated inbound request, never from the model, so a server can scope its answers to the conversation the peer id names. It replaces any static header of that name and is omitted on calls not made from a bridge turn (cron jobs, a task's auto-resumed turn).
- `peerAuthorHeader` — name of an HTTP header that carries the platform user id of the person who wrote the inbound message of the turn making the call (sse and http servers), e.g. `"peerAuthorHeader": "X-Peer-Author-Id"` (on Slack a `U…` id). Like the peer id it comes from the bridge's inbound message, never from the model. A static header of that name is always dropped, so a call not made from a bridge turn carries none. It names who started the turn: a person who answers a question the agent asks mid-turn is not named. `Authorization` and the server's `peerHeader` are refused at load.
- `flowArgHeaders` — map of HTTP header name to the name of a top-level job arg (sse and http servers), e.g. `"flowArgHeaders": {"X-Tenant-Token": "tenant_token"}`. The arg's value comes from the args the orchestrator supplied for the job (`POST /flow` `args`, or `--flow-args`), never from the model, and is sent on tool calls made by the job's steps, its subagents, its auto-resumed turns, and the chat-bridge turns of the peers and sessions the job itself bound (never a daemon's turns, nor a turn of another job); tool discovery (`tools/list`) runs outside any job and carries none, as does a daemon turn. A string is sent as is and a JSON number as digits; an absent, empty, object/array/bool/null or control-character value omits the header (the warning logs the header name only). A static `headers` entry of the same name, in any letter case, is always dropped. Each job gets its own client. `Authorization` and the server's `peerHeader` are refused at load. Every arg named here is **redacted**: it is not persisted in `flow_states.args` (a resumed step takes it from the args the orchestrator supplies again), never enters Langfuse metadata or logs regardless of `telemetry.flowArgs`, and renders as `[redacted]` in `${args.<name>}` and `${args}` in step prompts, repo or Langfuse-hosted.
- `callToolMaxOutputBytes` — cap a single tool call's output kept in the model context (default `51200`, i.e. 50KB). Output beyond the cap is spilled to a temp file and replaced with a head+tail preview that points the agent at the file, which it can then `grep`/`read`/`sed`. This protects the context window from tools that return very large payloads (e.g. multi-MB CI build logs). Set a higher value to keep more inline, or a negative value to disable the cap entirely (unbounded — a single result can then overflow the context).
- `clientIdleTimeoutSeconds` — how long a connected client is kept for reuse after its last call (default `600`). See below; a negative value disables reuse for that server.

## Client reuse

opencode keeps one connected, initialized client per MCP server and reuses it for every tool call and for tool discovery. For a stdio server, that means the server process stays up between calls instead of being spawned, initialized and stopped for each call.

- **HTTP servers** get one client per distinct set of request headers. A per-flow Authorization override, a `peerHeader` value or a `peerAuthorHeader` value therefore gets its own session and never shares one with another identity.
- **One stdio process serves every session, agent, bridge peer and flow run**, because a stdio server receives nothing per call. A server that keeps state in memory (logins, browser contexts, caches) therefore shares it across all of them. Calls to it are multiplexed on one process, so a server that handles requests one at a time queues them, and the time spent queued counts against each call's timeout. For a server where that matters (multi-tenant `opencode serve`, a strictly serial server), set `clientIdleTimeoutSeconds: -1`.
- **SSE servers are never pooled.** mcp-go cannot detect a dropped event stream, so each call gets its own client.

A client idle longer than `clientIdleTimeoutSeconds` is closed, and all clients close on shutdown. A client is replaced when it turns out to be stale:

- **Retried once on a fresh client** — the request provably never ran: an HTTP 404 on a session the server dropped, or a write to a stdio server that has exited. Tool discovery (`tools/list`, which has no side effects) is also retried once after any transport failure.
- **Replaced without retrying** — other transport failures, call timeouts, a remote server rejecting the session with a non-standard JSON-RPC error, and a stdio call the agent abandons mid-call. The abandoned case stops the server's work on it, as closing the per-call client used to.

## Timeouts

Every wait on an MCP server is bounded, so a server that starts but never answers cannot park an agent turn:

| Wait | Budget | Tunable |
|---|---|---|
| Connect (`Start` + `initialize`), on first use and after a client is replaced | 30s | no |
| Tool call (`tools/call`) | 5 min | `callToolTimeoutSeconds` |
| Any tool call in the agent loop (`task`, `question` and `bash` exempt) | 20 min, and for an MCP tool at least its server's `callToolTimeoutSeconds` + 60s; past it the call is cancelled and abandoned and the model gets an error result | `toolCallTimeoutSeconds` (top level or per agent; 0 = off) |
| Client close | off the call path; a stdio server still running 2s after stdin closes gets SIGTERM, then SIGKILL 2s later (at shutdown: SIGTERM at once, SIGKILL within the shutdown budget); any other close is abandoned after 30s | no |
| Shared client-cache entry | 30s backstop | no |

The connect and cache budgets are deliberately not per-server tunable: `initialize` is one request/response with no work behind it, so a server that misses the budget is broken rather than slow. Only tool latency is genuinely server-specific. A blown budget surfaces as a normal tool error, so the agent can try another approach instead of hanging.

No tool result waits for a client to close. A stdio transport's `Close` blocks in `cmd.Wait()` honouring no context, and some servers take 10–20s to exit after stdin EOF. opencode starts each stdio server in a session of its own (so its process group can be signalled as a whole, wrappers such as `npx` included) and signals the group if it outlives the grace period, so closes are bounded and do not leak processes. Having no controlling terminal, a server that tries to prompt on the terminal (ssh, git credentials) fails at once instead of hanging; Ctrl-C does not reach it directly, and opencode stops it on exit instead. On Windows only the server process itself can be stopped. Stdio servers' stderr goes to the debug log.

## TUI controls

Open `/mcp` to inspect servers and their tools. Use `r` or Enter to reconnect,
`e` to enable, `d` to disable, and `f` to toggle deferred discovery for the
selected session's agent. Settings are persisted to the active configuration
file and its toolset is refreshed without restarting. Changes require all agent
runs to be idle. Reconnecting retires pooled connections without cancelling
calls already using them. Disabling affects that agent's tool access; shared
connections remain available to other agents.

An agent using `allowTools` is converted to an equivalent `tools` map with a
`"*": false` default when its server policy is edited. Other allowed patterns
remain enabled. This keeps the configuration's tools/allowTools exclusivity.

Tool controls report “still loading” while initial discovery is pending, rather
than waiting behind startup. They also require active flows to pause or finish,
including the gaps between their individual steps.

### Prompt-cache behavior of live controls

An unchanged reconnect keeps the same tool contracts, descriptions and existing
per-session deferred discoveries. Refreshing one server does not rebuild other
servers' tools or unrelated dynamic descriptions such as `router_send`'s peer
snapshot. Newly discovered deferred tools append after the session's already
activated tools on providers using client-side tool search.

Enable/disable, switching eager/deferred delivery, or a server changing its tool
catalog can change the serialized tools prefix. Those are real configuration
changes and may invalidate cached tools and subsequent system/message prefixes;
the application does not advertise disabled schemas to conceal the change.
Disabled MCP calls are also denied at execution time, including stale cached
flow-step tool instances. Once the configuration settles, subsequent requests
again share a stable prefix. Native server-side discovery of an already-deferred
tool is different: it keeps `defer_loading` stable and does not require changing
the tool declarations. See [deferred tools](deferred-tools.md).

## Bounded read composition (opt-in)

`mcp_compose` runs a bounded MCP read plan and returns selected JSON. Grant its literal name in the agent's `allowTools` or set the exact legacy `tools.mcp_compose: true` entry. Choose an eligibility mode in the root configuration.

```json
{
  "mcpComposition": {
    "mode": "auto"
  }
}
```

- `auto` considers tools on configured MCP servers that explicitly advertise `readOnlyHint: true`. The list is optional in this mode. Listed endpoints can also be admitted when the server omits the annotation.
- `allowlist` considers only the reviewed names in `readTools` and advertises them as a sorted schema enum. This is the default when mode is omitted. An empty list disables composition in this mode.

Use automatic mode with servers whose read-only annotations you trust. Both modes require the wrapper grant and ordinary access to each child. An explicit `readOnlyHint: false` vetoes eligibility. Keep writes and general-purpose SQL, HTTP, and code execution out of `readTools`. Deferred tools are resolved without activating their provider schemas. Each call retains its own policy and hooks. Hook approval can bypass an ask prompt, never an explicit MCP policy deny.

Use `{"describe": {}}` to browse the eligible catalog, `{"describe": {"query": "catalog lookup"}}` to filter it, or `{"describe": {"tools": ["catalog_get"]}}` to look up exact names. Discovery reads MCP declarations and returns up to eight compact descriptions within 8 KiB. It issues no child calls. A null `declaredOutput` means the tool supplies no output schema. Declared output describes server metadata and can differ from the actual post-hook text.

Example plan:

```json
{
  "steps": [
    {"id":"lookup","tool":"catalog_find","arguments":{"key":"example"},
     "select":{"fields":{"id":"/id"}}},
    {"id":"detail","tool":"catalog_get","arguments":{"id":null},
     "bindings":[{"target":"/id","step":"lookup","pointer":"/id"}],
     "select":{"fields":{"id":"/id","state":"/state"}}}
  ],
  "return": ["detail"]
}
```

Bindings copy values from earlier **projected** results into existing argument locations. `select.fields` maps output names to RFC6901 pointers. For arrays, use `{"rows":"/items","fields":{"id":"/id"},"limit":20}`; field pointers are relative to each row. Missing required pointers fail; JSON null is a value. Use paths from the actual MCP response, which may differ from the upstream REST API. For an unknown shape, a step can set `"select":{"shape":""}` or give a pointer such as `"/items"`. This executes the authorized read and returns types, object keys, and the first array item's shape from the post-hook JSON. It omits scalar values, caps depth and node count, and marks limited views. Keys can contain data, so use shape inspection on known record objects. Shape selections cannot feed bindings. For example, GitLab MCP v2.1.48 strips the REST root `sha` field but retains `/diff_refs/head_sha`; selecting `/sha` fails even when the merge request exists. IDs retain exact numeric digits. Plans reject duplicate keys, extra fields, forward references, overlapping binding targets and noncanonical array indices. There is no script execution, automatic pagination, dynamic fanout, recursion or persistent intermediate state.

A one-step plan may omit `return` to return that step. Multi-step plans require explicit return IDs. Send `describe` by itself.

For documented variants of the same read, a field or row selector accepts up to four distinct pointers in preference order. For example, `"rows":["","/items"]` accepts a root array or the array under `items`. For fields, the first present value wins, including JSON null. To tolerate absent display metadata, use `"select":{"fields":{"id":["/id","/identifier"],"line":"/position/new_line"},"optional":["line"]}`. Missing optional aliases are omitted from results and counted in the step's `missingOptional` object. The envelope then reports `complete:false`. A binding to an omitted alias fails. Leave approval state, access checks, identity, and pagination evidence required whenever a decision depends on them.

For `child_response` limits, reduce the response at the endpoint with a smaller page or server-side filter. For `projected_values` limits, return fewer fields or split large descriptions across calls. A shape probe has its own repetition count so inspecting the schema can be followed by a corrected projection. Probes still honor an existing block on the underlying read.

Limits are 8 calls, 32 KiB plan input, depth 64, 256 KiB accepted child JSON text, 1 MiB cumulative accepted text, 16 KiB projected values, and 120 seconds of active execution, excluding human permission waits. Parent deadlines and smaller applicable tool limits still win. Plans run sequentially by default. `"parallel":true` admits up to three consecutive independent reads at a time when the agent allows parallel tool use. A binding or an identical request creates an ordering boundary. Results stay in plan order. On failure, admitted siblings whose results were discarded show `discarded`. Later groups show `skipped`. IDs are at most 64 characters, tool names 256 bytes, field names 64 bytes and pointers 1024 bytes. Row limits are 1–100. A deliberately limited row selection reports `limited:true` and `complete:false`; other failures stop later calls and mark them skipped. The result retains requested completed projections and explicit per-step source/status, never a raw-output fallback.

A `projection_failed` error includes `error.selection`, identifying the failed selection source (`fields`, `rows`, or `shape`), caller-supplied field name and JSON pointer, a zero-based row index for a failing row, and a static reason (`path_not_found` or `expected_array`). Object projection reports all failed fields in field-name order; row projection reports all failed fields of the first failing row within the selected limit. Diagnostics contain no response keys or values. Use a bounded shape read to correct the selectors; do not keep retrying the same child arguments with guessed paths, since repeated-call protection still applies.

An `output_limit` error includes `error.limit` with `scope` (`child_response`,
`total_response` or `projected_values`), `maxBytes` and `actualBytes`. The 16 KiB
projected-value bound is cumulative across all steps, including intermediate
steps omitted from `return`. Select small fields and bounded rows instead of
entire changed-file arrays, diffs or long descriptions. For a root array use
`"rows":""` and row-relative fields such as `"path":"/new_path"`; `/0/new_path`
would incorrectly index inside each row. Split the plan when needed. Diagnostics
include byte counts, never unprojected content; exceeding a bound still fails the
plan.

Only complete, text-only, post-hook JSON is supported. MCP error results, media/resources, structured-only responses, post-hook blocks and invalid JSON fail explicitly. Oversized composed responses report byte counts without spilling a scratch file. Composition never reopens spill files or substitutes raw structured content after redaction. Trusted hook context remains visible separately, including on failure. The 16 KiB projection limit does not cap hook context: the existing hook runner allows up to 1 MiB stdout per hook and can concatenate several contexts.

Child telemetry sits under the compose observation and records status, timing, and byte counts. Child values stay outside conversation history, raw child SSE results and agent-authored telemetry payloads; normal permission prompts may show the actual proposed child arguments. Shared MCP connections cannot attribute stderr or connection diagnostics to an individual call. Clients for servers reachable by the configured endpoint names suppress raw connection and close causes. The same restriction applies when a connection first carries an automatically discovered child. It suppresses stderr payloads and applies to all sharing calls until the client is replaced. Ambiguous configured server-name prefixes are conservatively restricted for diagnostics only; authorization still uses exact tool identities. Operator-written hooks retain their own trusted logging behavior.

If the builtin name conflicts with another tool, the conflicting declarations are omitted when composition is enabled. With composition disabled, an existing MCP tool named `mcp_compose` keeps ordinary tool behavior. Remove the literal grant, remove the composition block, or switch to `allowlist` with an empty list to disable composition. No workspace or daemon is opted in by default.

These are retained-data limits, not a hard transport-memory guarantee: the MCP client decodes server responses before the composition layer checks them. The acceptance fixtures measure result and serialized request bytes, not live model cost or production answer quality.

## SDK defaults

The MCP client and `opencode tools serve` are built on [mcp-go](https://github.com/mark3labs/mcp-go). OpenCode moved from v0.43.2 to v1.10.0 of it without changing what a server receives. The client still asks for protocol revision `2025-06-18` with `initialize` and sends no request of the `2026-07-28` revision. Its requests carry the same ids, params and headers. It follows redirects, reads answers of any size and waits for answers as long as the [timeouts](#timeouts) allow, and a call that runs out of time is reported as before. It starts, reads and stops stdio servers as before, and it shows the model a content block that is not text in the same form. Three things were kept although the SDK now does better: the request that ends a session on an `http` server carries none of the configured headers, a call that is running when a stdio server exits waits for its timeout, and `opencode tools serve` runs a call to its end when the client cancels it.

The following behaviours belong to the SDK and changed with it.

| Default | Since mcp-go v1.10.0 | On v0.43.2 |
|---|---|---|
| `tools-list-repeated-cursor` | A server that returns a `tools/list` cursor it has returned before ends discovery with an error at once. | The client asked again until the 30s budget of discovery ran out. The server contributes no tools either way. |
| `server-requests` | A request from a server other than `ping` is answered with `-32601` (method not found). OpenCode declares no client capability, so a server has no reason to send one. On `sse`, a request that carries the id of a call in progress is passed over. | It was answered with `-32603` (internal error). On `sse`, a request with the id of a call in progress was taken for the answer to that call, which failed with `failed to unmarshal response: unexpected end of JSON input`. |
| `http-requests-after-404` | Once an `http` server answers 404 for a session, a call that still holds that client is not sent on it: it fails with the lost-session error and goes out on a new session. | It was sent without a session id and failed with the server's error. |
| `http-error-answers` | A 401 is reported as `authorization required`, on `http` and `sse`, and a 4xx answer to `initialize` as `server returned 4xx for initialize POST, likely a legacy SSE server`. Neither shows the body, also when the body is a JSON-RPC error. A status other than 200 and 202 fails the call with `request failed with status <n>: <body>`, whatever the body holds. The exceptions are a 404, which means a lost session, and a body that is a JSON-RPC error, which is reported as one. At most 64 KiB of a body are quoted. The client is replaced. | A 401 and a 4xx answer to `initialize` were reported as `request failed with status <n>: <body>`, with the server's message when the body was a JSON-RPC error, and a 404 answer to `initialize` as a lost session. A JSON body under any other status was taken for the answer: a result made the call succeed and kept the client, and a body that is no JSON-RPC message failed to parse. |
| `http-notification-204` | An `http` server may answer a notification with 204. | Only 200 and 202 were accepted, so such a server failed the connect with `notification failed with status 204`. |
| `event-stream-parsing` | An event whose data spans several `data:` lines is put together, on `http` and `sse`, and one space after the colon is dropped. A stream that ends before the answer fails the call with `SSE stream ended without a response`; when its events carried ids, the call fails after the retry delay the server asked for (1s if it asked for none). | Only the last `data:` line was kept, so such an answer was lost; on `sse` the call then waited for its timeout. A stream that ended early failed the call at once with `unexpected nil response`. |
| `sse-endpoint-origin` | The endpoint an `sse` server names for messages must have the scheme, host and port of the configured URL. Otherwise the connect fails after its 30s budget. | Host and port were compared, not the scheme. |
| `sse-endpoint-repeated` | When an `sse` stream names its endpoint a second time, messages go to the endpoint it named last. | The second event ended OpenCode with `panic: close of closed channel`. |
| `initialize-typed-members` | The connect fails with `failed to unmarshal response: json: cannot unmarshal …` when `icons`, `websiteUrl` or `description` of `serverInfo` in the `initialize` answer has another type than the SDK expects, such as an icon whose `sizes` is one string. | Those members were not read, so the connect succeeded. |
| `tool-schema-decoding` | A tool whose input or output schema has an array as `type` is listed. In a schema with `definitions` and neither `$defs` nor `$schema`, references to `#/definitions/…` reach the model as `#/$defs/…`. | The array failed tool discovery for the whole server. References were passed on as written. |
| `tool-list-typed-members` | Tool discovery fails for the whole server when `title`, `icons`, `execution` or `defer_loading` of a tool, or `ttlMs`, `cacheScope` or `resultType` of the list, has another type than the SDK expects. The server then contributes no tools. | Those members were not read, so the tools were listed. |
| `tool-result-decoding` | The SDK decodes a result into its own types. Accepted now: a result with `structuredContent` or `resultType: input_required` and no `content` array, and `"content": null`, each of which reaches the model as an empty result; an image or audio block without `data` or `mimeType`; a resource link without `uri` or `name`; an embedded resource with an empty `text` or `blob`; blocks of type `tool_use` and `tool_result`. Refused now, with `failed to unmarshal response: json: cannot unmarshal …`: a result in which `text`, `isError`, `_meta`, `annotations`, `resultType`, `requestState` or `inputRequests` has another type than the SDK expects, such as `"text": 5`. A result that failed before fails in other words, such as `failed to unmarshal response: unknown content type: <type>`. A result that fails replaces the client of a remote server, as before. | The results accepted now failed the call, with `content is missing`, `content is not an array`, `image data or mimeType is missing`, `resource_link uri or name is missing`, `unsupported resource type` or `unsupported content type: <type>`. The results refused now were accepted without the member of the wrong type, so `"text": 5` reached the model as an empty result. |
| `error-answer-texts` | A JSON-RPC error with one of four codes is shown in the SDK's words: `-32020` as `header mismatch: <message>`, `-32021` as `missing required client capability: "<capability>"`, `-32022` as `unsupported protocol version: "<version>"` and `-32042` as `URL elicitation required: <n> elicitation(s) needed`. The capability, the version and the number are read from the `data` of the error, and only the first shows the server's message. Which clients such an error replaces is unchanged. An answer whose `error` is a string is shown as `internal error: <string>` and keeps the client. | The server's message was shown. A string as `error` failed the call with `transport error: failed to decode response: …` and replaced the client. |
| `sdk-log-wording` | The SDK's own diagnostics carry their details as fields, such as `err=…`. Some are worded differently, an `sse` server that closes its stream is now reported, and closing a stdio server no longer reports a read from a closed pipe. | The details were part of the text. The level (`INFO`) and the `INFO: ` or `ERROR: ` in front of the text are unchanged. |
| `serve-duplicate-request-ids` | `opencode tools serve` refuses a request that reuses the id of a request that is still running, with `-32600`, `Request ID is already in use` and a null id. | Both requests were answered. |
| `serve-requests-of-2026-07-28` | `opencode tools serve` answers `server/discover`, and any request that carries revision `2026-07-28` in `_meta`, in the form of that revision: results carry `resultType` and the server's name, listings also cache hints. A request that names that revision, or one the server does not know, in `_meta` without the client's capabilities there is refused with `-32602`. Clients of an earlier revision get the answers they got before. | `server/discover` was an unknown method (`-32601`) and the metadata was ignored. |
| `serve-tool-annotations` | `opencode tools serve` lists a tool without an `annotations` member. | Each tool carried an empty `annotations` object. |
| `serve-unsupported-method-texts` | `opencode tools serve` refuses `tasks/list`, `tasks/get`, `tasks/cancel` and `tasks/result` with `tasks not supported`, `resources/subscribe` and `resources/unsubscribe` with `resources not supported`, `completion/complete` with `completions not supported`, and `server/discover` and `subscriptions/listen` without `2026-07-28` metadata with `"<name>" requires protocol version 2026-07-28 or later`. The code is `-32601` as before. | The text was `Method <name> not found`. |
| `serve-request-validation` | `opencode tools serve` checks a request before it runs it. An `id` that is `true`, an object, an array or `null` is refused with `-32600`, `Invalid request id` and a null id. A member whose name differs from the defined one in letter case, such as `"Method"`, or that occurs twice is refused with `-32600`. Params that are an object or an array and do not fit the method are refused with `-32602` and other wording. That includes a `tools/list` whose `_meta` is no object, a `tools/call` whose `task` is no object, and an `initialize` whose `clientInfo` has `icons` of an unexpected type. A line that is a response is passed over. An integer id beyond 2^53 comes back as it was sent. The last line of the input needs no newline at its end. | The id came back whatever its type, and a request with a null id ran as a notification, unanswered. Member names matched in any letter case, and the last of two members counted. Params that did not fit were refused with `-32600`. The three requests named ran, because those members were not read. A response line was answered with `-32601` and `Method  not found`. A large id came back rounded. A last line without a newline was dropped. |
| `serve-tool-call-queue` | `opencode tools serve` runs five calls at a time and keeps up to 100 waiting. A call beyond that is refused with `-32603` and `Tool call queue is full`. When 100 refusals wait for a client that does not read them, the server stops reading input and, once the calls it accepted have ended, exits with `stdio server overloaded`. | A call beyond the queue ran at once, in place of reading further input. No call was refused. |
| `serve-answer-order` | `opencode tools serve` handles every request on its own and reads on while it does. Answers can therefore come in another order than the requests, and a client that sends several requests without waiting has to match the answers by id. | That held for tool calls only. Every other request was answered before the next line was read. |
