## Why

Only some flows had a hard cap on how many `task`-tool subagents (sync or `async: true`) run at once (`tools.FlowTaskLimiter`, installed per flow run — only for a non-standalone dynamic flow, or a stored flow whose `record.Kind` is "generated"). An ordinary session — a TUI conversation, a headless `-p` run, or a session driven through `opencode serve`'s HTTP API — had no such cap either: a primary agent could fan out an unbounded number of concurrent subagents, each its own LLM loop with its own cost.

Separately, `POST /session/{id}/abort` only cancelled the session's own active turn. A synchronous subagent is cancelled along with it for free (it shares its spawning turn's context), but a `task async` subagent runs on a context **detached** from the turn by design (`agent-tool-async.go`, `subagentBaseContext`) — a turn ending, aborted or not, must never kill it on its own. So aborting a session left any of its async subagents running and spending indefinitely, and a descendant session that had been auto-resumed independently (on its own fresh context, after one of its own async subagents finished) was not reached by cancelling only the named session either.

## What Changes

- New `agents.<name>.maxParallelTasks` config field (also settable in agent markdown frontmatter): a hard cap on `task`-tool subagents running concurrently anywhere in a session rooted at that agent. `0` (the default) is unlimited — no behavior change for any existing config.
- A limiter per ROOT session (not per turn), created lazily and reused by every later turn of that conversation and every subagent nested under it, so nesting cannot multiply the cap and an async subagent's slot held across turns is still counted.
- A flow step — whether or not its own flow kind installs `WithFlowTaskLimit` — never originates or reuses a session-rooted limiter: it is recognised by `tools.StepScopedContext` being non-nil and is left exactly as unbounded as before this change for the flow kinds (standalone, named/stored) that don't install their own limit.
- `GET /agent` / `POST /agent/select` expose the resolved `maxParallelTasks` so a client can confirm its configured cap took effect.
- The task-tool refusal message is renamed from "Dynamic flow parallel subagent limit reached…" to "Parallel subagent limit reached (N); wait for a running task to finish.", since it can now apply to a plain session too.
- `POST /session/{id}/abort` now also cancels the agent run of every descendant session in the subtree rooted at the aborted session (not just the named one — a descendant can have been auto-resumed independently of any ancestor's context) and kills every running `task async` subagent anywhere in that subtree, the same way `taskstop` kills one by `task_id`. The kill is marked (`Task.SuppressResume`) so its completion does not auto-resume the session it just stopped; a plain `taskstop` is unaffected. The kill-and-suppress pass runs before cancelling ANY session's own run in the subtree, including the named session's own — a lead session that launched async subagents itself owns tasks keyed by its own session ID, exactly like a descendant does, so cancelling it first is not safe either; cancelling a session's run can itself reach an in-flight async subagent it owns, which would otherwise race that subagent's completion against the suppress-resume flag. The pass runs a second time after the named session's own run is cancelled, which narrows (not closes) the window for a task spawned between the two, before any OTHER descendant's run is cancelled. A flow step's own session is never reached by any of this (`CreateFlowSession` never sets `ParentSessionID`) — a flow's own stop path governs it.

## Capabilities

### New Capabilities

- `session-task-limit`: bounds how many `task`-tool subagents an ordinary session may run concurrently, across its whole life rather than one turn.

### Modified Capabilities

- `background-tasks`: "Session abort stops its async subagents" — abort now reaches the whole subtree, both for killing async subagents and for cancelling a descendant's independently-resumed run.

## Impact

- `internal/llm/tools/flow.go`: `NewFlowTaskLimiter`, `WithFlowTaskLimit`, `WithFlowTaskLimiter`, `HasFlowTaskLimit`, `FlowTaskLimit` — the primitives a session-rooted limiter reuses. `internal/llm/tools/tools.go`'s existing `StepScopedContext` (untouched) is the flow-step guard's signal.
- `internal/llm/agent/session_task_limit.go` (new): the per-root-session limiter registry and `installSessionTaskLimit`'s precedence rule.
- `internal/llm/agent/agent.go`: `processGeneration` attaches the session limiter at turn entry.
- `internal/llm/agent/agent-tool.go`, `agent-tool-async.go`: refusal message renamed; `AcquireFlowTask` call sites unchanged.
- `internal/config/config.go`, `internal/agent/registry.go`: `MaxParallelTasks` field, validation clamp, frontmatter/config precedence.
- `internal/api/types.go`, `internal/api/handler_agent.go`: `APIAgent.maxParallelTasks`.
- `internal/api/handler_session.go`: `handleSessionAbort`.
- `internal/app/session_abort.go`: `App.AbortSessionTree`, `abortSessionTree`, `descendantSessionIDs`, `killRunningAsyncSubagents`.
- `internal/bridge/service/cancel.go`: `cancelSession` uses `App.AbortSessionTree`.
- `internal/task/task.go`, `internal/task/background.go`: `Task.SuppressResume`.
- `internal/app/app.go`: `handleSessionDelete` forgets a deleted tree's limiter.
- `cmd/schema/main.go`, `opencode-schema.json`: `maxParallelTasks` in the generated schema.
- `docs/agents.md`, `docs/background-tasks.md`, `docs/server.md`: user-facing documentation.
- No change to the flow YAML format, or to any existing config's resolved behavior (`maxParallelTasks` defaults to `0`, unlimited).
