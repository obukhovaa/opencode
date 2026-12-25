# MCP 2026-07-28 with the tasks, events and skills extensions

Tracks GENAI-904.

## Why

OpenCode's MCP client speaks only the pre-2026 handshake and consumes only tools: it declares no capabilities, discards server instructions, holds no server-to-client stream and has no notion of a long-running call. MCP revision 2026-07-28 makes the protocol stateless and moves long-running calls, server-initiated delivery and shipped instructions into three extensions (tasks, events, skills). Servers built on them — for example a server that routes messages between agent sessions, answers a request with a task, delivers an inbox as events and ships its guide as a skill — cannot be used by an OpenCode session today.

## What Changes

- **SDK.** `github.com/mark3labs/mcp-go` moves from v0.43.2 to v1.10.0, first with no behaviour change. The SDK's own task types (the withdrawn 2025-11-25 flavour) are not used; the extension wire layer is OpenCode's own, on top of the SDK client transport.
- **Dual-era client.** Each server is tried with the 2026-07-28 revision first and falls back to the pre-2026 handshake. A per-server `protocol` setting pins either era. Existing server entries need no change.
- **Server instructions.** The `instructions` a server returns are shown to the model once per session history, bounded in size and marked as text from that server. They never enter the system prompt.
- **Extensions are opt-in.** `mcpServers.<name>.extensions.{tasks,events,skills}` enables each extension per server. An enabled extension is declared in per-request client capabilities only when the server advertises it with a revision OpenCode knows.
- **Tasks.** A `tools/call` answered with a task becomes a background task of a new kind `mcp` in the existing registry. It is polled with `tasks/get`, stopped with `tasks/cancel`, and its result reaches the session through the existing completion path in every runtime mode. A followed task survives a process restart.
- **Events.** OpenCode lists a server's event types and holds the subscriptions its configuration declares, one subscriber per root session, by push where offered and by poll otherwise, with cursors kept. An event enters a session as untrusted data from that server. An idle interactive session is woken, a busy one gets the event at its next safe point, a non-interactive run gets it through its inbox, and a chat-bound session's resulting turn is relayed to the chat. A per-session budget bounds turns started by events without a person.
- **Skills.** A server that declares the skills extension becomes a skill source. Its skills are listed with their origin, loaded through the `skill` tool by reading resources, verified against the listing's sizes and digests, never given argument substitution or shell markup, and governed by `permission.skill` patterns that name the server. Supporting files are read through the same tool.
- **Session-scoped identity.** `mcpServers.<name>.sessionIdentity` gives each root session its own connection identity and sends a per-session label in a configurable request header. Subagent sessions use their root session's identity.
- **Chat bridge.** A completion of a remote task or an event wakes a chat-bound session through the session's dispatcher, so the reply reaches the chat.
- **TUI.** `/tasks` shows remote tasks with their status message and stops them; `/mcp` shows each server's protocol revision, extensions and subscriptions; the transcript shows what triggered an event-driven turn.
- **`opencode tools serve`.** It moves to the upgraded SDK and answers pre-2026 and modern clients. In a later task group it serves the skills that accompany CLI tool manifests and answers a long call with a task.
- **Config schema.** The new fields are added to the published schema. The stale `mcpServers.type` enum (no `http`) and the `required: ["command"]` list are corrected.
- **Tests.** An in-repo scripted MCP server implements revision 2026-07-28, the three extensions and the pre-2026 handshake, for unit tests and for `scripts/test/*.sh`.

Nothing is **BREAKING**: a configuration without the new fields keeps today's tools, timeouts and pooling. Two visible differences apply to existing servers: a server that implements 2026-07-28 is now spoken to in that revision, and a server's `instructions` are shown to the model unless the entry sets `instructions: false`.

## Capabilities

### New Capabilities

- `mcp-protocol-negotiation`: which protocol revision a server is spoken to in, the per-server override, how extensions are enabled and negotiated, what the client declares, and how the result is reported.
- `mcp-server-instructions`: reading a server's instructions and showing them to the model, bounded and marked.
- `mcp-remote-tasks`: a tool call answered with a task: follow-up, stop, delivery of the result in each runtime mode, input requests, forgotten tasks and restarts.
- `mcp-event-subscriptions`: configured event subscriptions: delivery mode, cursors, which session receives an event, delivery in each runtime mode, the unattended-turn budget and what the model is told.
- `mcp-served-skills`: skills served by an MCP server: listing, naming, loading, verification, permissions and supporting files.
- `mcp-session-identity`: one connection identity per root session and the session label header.

### Modified Capabilities

- `mcp-client-pool`: the connection identity gains the session label header and the job-arg headers; a client is negotiated in either era; specification error codes do not retire a client; a push stream holds its client.
- `mcp-call-deadline-bounds`: the handshake bound covers the modern probe and its fallback together.
- `mcp-tool-output-limit`: the per-server cap also applies to a task's result, to an event delivery and to a supporting file of a served skill.
- `mcp-read-composition`: a composition child call never becomes a task.
- `task-notifications`: remote tasks and event deliveries use the completion primitive; fixed report names for them; a delivery can be written without resuming; a resume they cause takes the chat route for a chat-bound session.
- `background-tasks`: a new task kind `mcp` that is registered again from a stored follow record after a restart, and an `mcp_` task id prefix.
- `tasklist-taskstop-tools`: remote tasks are listed with their remote status and stopped by asking the server to cancel.
- `interactive-step-inbox`: a server event item in the inbox is stored as an event report, not as a user message, and never displaces reviewer input.
- `chat-bridge`: wake turns for remote task completions and events run through the session dispatcher, quietly, and their reply is relayed.
- `prompt-surface`: text from MCP servers stays out of the system prompt; the `skill` tool gains a `file` parameter.
- `tui-activities`: remote tasks in `/tasks`; the trigger of an event-driven turn is shown.
- `tui-service-management`: the MCP view shows protocol revision, extensions and subscriptions.
- `workspace-cli-tools`: `opencode tools serve` answers both eras, serves manifest skills and answers a long call with a task.

## Impact

- `go.mod`, `go.sum`: `github.com/mark3labs/mcp-go` v1.10.0. Eighteen files import the SDK today (three sources, fifteen tests).
- `internal/llm/agent`: `mcp-tool.go`, `mcp_pool.go`, `mcp_reconnect.go`, `mcp_composition.go`, `background_wait.go`, the run loop's inbox drain and run-start reminders, plus new files for negotiation, the extension wire layer, the task follower, the event subscriber and the skill source.
- `internal/task`: a new kind, a no-resume delivery option, a resume route hook.
- `internal/inbox`: an item kind and a push that never evicts reviewer input.
- `internal/llm/tools/skill.go`, `internal/skill`: a remote skill source behind an interface, the `file` parameter.
- `internal/bridge/service`: wake turns in the dispatcher.
- `internal/app`, `internal/api/handler_mcp.go`: wiring, resume routing, `GET /mcp` fields.
- `internal/tui`: `page/activities.go`, `page/services.go`, `components/chat/message.go`.
- `internal/clitool/mcpserve`, `cmd/tools.go`, `internal/clitool/manifest.go`: both eras, a stdio request router, skills and tasks.
- `internal/config/config.go`, `cmd/schema/main.go`, `cmd/schema/main_test.go`, `opencode-schema.json`.
- `internal/db/sql`, `internal/db/migrations/{sqlite,mysql}`: three additive tables (followed tasks, event subscribers, session labels).
- New test support under `internal/mcptest` and new `scripts/test/mcp_*.sh` scripts, registered in `scripts/e2e/run.py`.
- Docs: `docs/mcp.md`, `docs/background-tasks.md`, `docs/skills.md`, `docs/bridge.md`, `docs/server.md`, `docs/tui.md`, `docs/cli-tools.md`, `docs/session-providers.md`, `AGENTS.md`.
- No provider, flow-engine or session-run ledger change. No new network listener: every request is client-initiated.
