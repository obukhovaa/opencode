# MCP 2026-07-28 with the tasks, events and skills extensions

Tracks GENAI-904.

## Why

OpenCode's MCP client speaks only the pre-2026 handshake and consumes only tools: it declares no capabilities, discards server instructions, holds no server-to-client stream and has no notion of a long-running call. MCP revision 2026-07-28 makes the protocol stateless and moves long-running calls, server-initiated delivery and shipped instructions into three extensions (tasks, events, skills). Servers built on them — for example a server that routes messages between agent sessions, answers a request with a task, delivers an inbox as events and ships its guide as a skill — cannot be used by an OpenCode session today.

## What Changes

- **SDK.** `github.com/mark3labs/mcp-go` moves from v0.43.2 to v1.10.0, first with no behaviour change. The SDK's own task types (the withdrawn 2025-11-25 flavour) are not used; the extension wire layer is OpenCode's own, on top of the SDK client transport, and also sends `tools/call` on a 2026-07-28 connection.
- **Dual-era client.** Each server is probed with the 2026-07-28 revision first, by default. The era is decided from what the server answers: the handshake follows every answer that shows a pre-2026 server, including a discovery result or a version error that lists only pre-2026 versions, and an answer that says nothing about the era is not remembered. A per-server `protocol` setting pins either era, and a global switch (`mcp.protocol`, `OPENCODE_MCP_PROTOCOL`) turns probing off for every server that does not pin one. A stdio server that ignored the probe or exited on it is not probed again for 7 days. Existing server entries need no change.
- **Server instructions.** The `instructions` a server returns are shown to the model once per session history, bounded in size and marked as text from that server. They never enter the system prompt. They are shown by default, with an off switch per server and one for all servers.
- **Extensions.** Tasks and skills are used by default with a server that advertises them in a revision OpenCode knows, each with an off switch per server (`mcpServers.<name>.extensions.<ext>.enabled`) and one for all servers (`mcp.extensions.<ext>`). Events are used only where an entry declares a subscription: declaring one is the opt-in. Tasks and events also need a 2026-07-28 connection, skills works in either era.
- **Tasks.** A `tools/call` answered with a task becomes a background task of a new kind `mcp` in the existing registry. It is polled with `tasks/get`, stopped with `tasks/cancel`, and its result reaches the session through the existing completion path in every runtime mode. A followed task survives a process restart and is taken over only by a process that serves its session.
- **Events.** OpenCode lists a server's event types and holds the subscriptions its configuration declares, one subscriber per subscription and process, by push where offered and by poll otherwise, with cursors kept where the server gives them. An event enters exactly one session as untrusted data from that server: the session whose value the event carries in a member the entry names, or else a default by process — a dedicated session per conversation where a chat bridge runs, grouped by another member the entry names, the session a person used last in the TUI, the running step in a flow. An idle interactive session is woken, a busy one gets the event at its next safe point, a non-interactive run gets it through its inbox and is never kept open by it, and a chat-bound session's resulting turn is relayed to the chat. Nothing limits the turns that events start unless `maxUnattendedTurns` is set.
- **Skills.** A server that declares the skills extension becomes a skill source. Its skills are listed with their origin, loaded through the `skill` tool by reading resources, verified against the listing's sizes and digests, and never given argument substitution or shell markup. A served skill loads under the `skill` permission rules of any skill, wildcard rules and automatic approval included; a `permission.skill` rule or the extension's switch refuses a server's skills. Supporting files are read through the same tool.
- **Session-scoped identity.** `mcpServers.<name>.sessionIdentity` gives each root session its own connection identity and sends a value that names the session in a request header the entry names. Subagent sessions use their root session's identity. Discovery and event subscriptions belong to no session and send none.
- **Chat bridge.** A completion of a remote task or an event wakes a chat-bound session through the session's dispatcher, so the reply reaches the chat. Such a turn is quiet, is not cancelled by a person's message, and its prompts do not wait for ever. Its permission requests are posted into the chat and resolved by a person's answer there, under `router.permissionMode: "ask"` and under an unset mode alike, and are denied after 5 minutes without an answer. Under `ask` the requests of every other turn of a chat-bound session are posted into the chat too, and wait for an answer. `allow` and `deny` also resolve the requests of the sessions a bridge process keeps for events that name no session. The description of `router_send` says "chat destination", who reads the message, that nothing replies to the tool, and that another agent is reached with an MCP server's messaging tools.
- **TUI and API.** `/tasks` shows remote tasks with their status message and stops them; `/mcp` shows each server's protocol revision, extensions and subscriptions; the transcript shows what triggered an event-driven turn. `GET /mcp` keeps its response shape; protocol, extension and subscription detail is served by a new path, `GET /mcp/status`.
- **`opencode tools serve`.** It moves to the upgraded SDK and answers pre-2026 and modern clients. In a later task group it serves the skills that accompany CLI tool manifests and answers a long call with a task.
- **Config schema.** The new fields, the top-level `mcp` block among them, are added to the published schema. The stale `mcpServers.type` enum (no `http`) and the `required: ["command"]` list are corrected.
- **Tests.** An in-repo scripted MCP server implements revision 2026-07-28, the three extensions and the pre-2026 handshake, for unit tests and for `scripts/test/*.sh`; the scripted model provider of the existing end-to-end scripts becomes a shared helper.

Nothing is **BREAKING**: an existing configuration keeps its tools, timeouts and pooling. These visible differences apply to it:

- a server that implements 2026-07-28 is now spoken to in that revision. Off: `protocol: "legacy"` on the entry; `mcp.protocol: "legacy"` or `OPENCODE_MCP_PROTOCOL=legacy` for all servers;
- a server's `instructions` are shown to the model. Off: `instructions: false` on the entry; `mcp.instructions: false` for all servers;
- a 2026-07-28 server that offers the tasks extension may answer a call with a task, which is acknowledged and followed in the background, and a server that offers the skills extension has its skills listed by the `skill` tool and loadable under the `skill` permission rules. Off: `extensions.<ext>.enabled: false` on the entry; `mcp.extensions.<ext>: false` for all servers;
- every HTTP request to an MCP server carries `User-Agent: opencode/<version>` unless the entry's `headers` set one;
- a server whose discovery succeeds but which offers no tools reports `connected` in `GET /mcp` and can be reconnected, where it reported `failed`. The response shape of `GET /mcp` does not change;
- an entry with an unrecognised `type` value still runs over stdio, as today, and now logs a warning;
- with `router.permissionMode: "ask"`, a permission request of a chat-bound session is asked in the chat, in a turn a person started too. Until now `ask` left it to the process's own prompt surface, where a daemon without one waited for ever. `allow` and `deny` keep their meaning, and so does an unset mode for a turn a person started;
- with `router.permissionMode` unset, a permission request in a turn that a remote task's report started on a chat-bound session is asked in the chat, and denied after 5 minutes without an answer. Such a turn exists only where a server answers a call with a task, so the tasks switch above removes it;
- the description of `router_send` has new wording. Its parameters and behaviour do not change.

## Capabilities

### New Capabilities

- `mcp-protocol-negotiation`: which protocol revision a server is spoken to in, the per-server and the global setting, the stored probe result, what requests carry, which extensions are used by default and how they are switched off, what the client declares, and how the result is reported.
- `mcp-server-instructions`: reading a server's instructions and showing them to the model by default, bounded and marked, with a switch per server and one for all.
- `mcp-remote-tasks`: a tool call answered with a task: follow-up, stop, delivery of the result in each runtime mode, input requests, error answers, forgotten tasks and restarts.
- `mcp-event-subscriptions`: configured event subscriptions: one subscriber per process, delivery mode, cursors and types without them, which session receives an event — the one it names, or a default by runtime mode — delivery in each runtime mode, the optional limit on turns nobody started and what the model is told.
- `mcp-served-skills`: skills served by an MCP server: listing, naming, loading, verification, permission and supporting files.
- `mcp-session-identity`: one connection identity per root session and the header that carries the session's value.

### Modified Capabilities

- `mcp-client-pool`: the connection identity gains the session value header and the job-arg headers; a client is negotiated in either era; on a 2026-07-28 connection no error answer retires a client and an HTTP 404 is a method-not-found answer; a push stream runs on a client of its own.
- `mcp-call-deadline-bounds`: the handshake bound covers the modern probe and its fallback together; what a hanging stdio server costs at start.
- `mcp-tool-output-limit`: the per-server cap also applies to a task's result, to an event delivery, to a supporting file of a served skill and to a served `SKILL.md` above the filesystem limit.
- `mcp-read-composition`: a composition child call never becomes a task.
- `task-notifications`: remote tasks and event deliveries use the completion primitive; fixed, reserved report names for them; the primitive returns what it wrote; a pair can be written without resuming; a skipped resume keeps its causes; a resume with an MCP report among them takes the chat route for a chat-bound session; prompts of such turns are bounded.
- `background-tasks`: a new task kind `mcp` that is registered again from a stored follow record after a restart, and an `mcp_` task id prefix; a queued server event wakes a non-interactive wait and never holds a run open.
- `tasklist-taskstop-tools`: remote tasks are listed with their remote status; `taskstop` waits for the server's answer to the cancellation within a bound.
- `interactive-step-inbox`: server events wait in a lane of their own beside reviewer input, are stored as event reports, and never displace, answer or stand in for reviewer input.
- `chat-bridge`: wake turns for remote task completions and events run through the session dispatcher, quietly, and their reply is relayed; under `ask` a permission request of a chat-bound session is asked in the chat, and under an unset mode that of a wake turn is; the permission mode covers the sessions a bridge process keeps for events.
- `chat-bridge-agent-tool`: the description of `router_send` says what the tool reaches and what it does not.
- `bridge-http-api`: a request-bound reply answers a permission prompt.
- `session-run-exclusivity`: a run's slot also says which root session it serves, for lookups by root, and what started its turn.
- `telemetry-requester`: a wake turn keeps the requester of the turn that created the task; a turn started by an event has none.
- `prompt-surface`: text from MCP servers stays out of the system prompt; the `skill` tool gains a `file` parameter.
- `tui-activities`: remote tasks in `/tasks`; the trigger of an event-driven turn is shown.
- `tui-service-management`: the MCP view shows protocol revision, extensions, subscriptions and the selected session's value.
- `workspace-cli-tools`: `opencode tools serve` answers both eras, serves manifest skills and answers a long call with a task.

## Impact

- `go.mod`, `go.sum`: `github.com/mark3labs/mcp-go` v1.10.0. Eighteen files import the SDK today (three sources, fifteen tests).
- `internal/llm/agent`: `mcp-tool.go`, `mcp_pool.go`, `mcp_reconnect.go`, `mcp_composition.go`, `runtime_tools.go` (per-server parts of the `skill` tool on reconnect), `background_wait.go`, `session_locks.go` (read-only fields on a run's slot), the run loop's inbox drain and run-start reminders, plus new files for negotiation, the extension wire layer, the task follower, the event subscriber and the skill source.
- `internal/task`: a new kind, a resume mode, a `SkippedResume` that keeps its causes, a `Deps.WritePair` that returns ids (implemented in `internal/app/app.go`, `cmd/background-e2e/main.go` and the test fakes), a resume route hook.
- `internal/session`: root sessions created for events that name no session, through the existing create calls.
- `internal/inbox`: an event lane per session with a refusing push; the reviewer queue's behaviour is unchanged.
- `internal/flow`: a run-end hook that stops a flow's subscribers, and a test that a stopped interactive step is not restarted by a server event (`turn_stop.go`).
- `internal/llm/tools/skill.go`, `internal/skill`: a remote skill source behind an interface, the `file` parameter. `internal/permission` is not changed.
- `internal/llm/tools/router_send.go`: the fixed text of the tool's description.
- `internal/bridge/service`: wake turns in the dispatcher, the posting of a reply for a run that consumed an MCP report, the permission prompt in `permission.go` with the rendering and reply paths of `question.go` and `http_question.go`, its texts in every locale, tests for the inbox consumers (`question.go`, `interactive_inbox.go`, `stop_turn.go`).
- `internal/app`, `internal/api/handler_mcp.go`, `internal/api/server.go`: wiring, resume routing, the new route `GET /mcp/status`; `GET /mcp` keeps its handler and its shape.
- `internal/tui`: `page/activities.go`, `page/services.go`, `components/chat/message.go`.
- `internal/clitool/mcpserve`, `cmd/tools.go`, `internal/clitool/manifest.go`: both eras, a stdio request router, skills and tasks.
- `internal/config/config.go`, `cmd/schema/main.go`, `cmd/schema/main_test.go`, `opencode-schema.json`.
- `internal/db/sql`, `internal/db/migrations/{sqlite,mysql}`, `internal/db/mysql_querier.go`: four additive tables (followed tasks, event subscribers, event sessions, session values). The `sessions` table is not changed. One file, `mcp-probe.json`, is kept in the data directory.
- New test support under `internal/mcptest` and `internal/docscheck`, a shared scripted provider under `scripts/e2e`, new `scripts/test/mcp_*.sh` scripts (those that use session storage are added to `STORAGE` in `scripts/e2e/run.py`), an ACP case in `scripts/test/acp.sh`, and `scripts/check_repo_independence.sh`.
- Docs: `docs/mcp.md`, `docs/background-tasks.md`, `docs/skills.md`, `docs/bridge.md`, `docs/flows.md`, `docs/server.md`, `docs/tui.md`, `docs/cli-tools.md`, `docs/session-providers.md`, `docs/configuration.md`, `docs/agents.md`, `AGENTS.md`.
- No provider change. No new network listener: every request is client-initiated. The flow engine's routing and the session-run ledger's claim and release are unchanged; the ledger gains fields and the flow service a hook, as listed above.
