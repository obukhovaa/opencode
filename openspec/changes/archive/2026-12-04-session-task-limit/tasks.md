## 1. Config

- [x] 1.1 `Agent.MaxParallelTasks int` (`json:"maxParallelTasks,omitempty"`), `0` = unlimited, negative clamped to `0` with a warning
- [x] 1.2 Markdown frontmatter / config / markdown-merge precedence (zero config override does not clobber a positive frontmatter value)
- [x] 1.3 `maxParallelTasks` in the generated JSON schema (`cmd/schema/main.go`, `opencode-schema.json`)
- [x] 1.4 Viper round-trip test (twin of `TestConfig_SelfCompactViperRoundTrip`)

## 2. Limiter

- [x] 2.1 `tools.FlowTaskLimiter` primitives reused by a session-rooted limiter: `NewFlowTaskLimiter`, `WithFlowTaskLimit`, `WithFlowTaskLimiter`, `HasFlowTaskLimit`, `FlowTaskLimit`
- [x] 2.2 `internal/llm/agent/session_task_limit.go`: one limiter per ROOT session, process-wide registry keyed by root session ID, lazily created
- [x] 2.3 Precedence: an existing ctx limiter (flow's own) always wins; a flow step without its own limiter (`tools.StepScopedContext` non-nil) is left unbounded, never originating or reusing a session-rooted limiter; otherwise the root already registered wins; otherwise only the root run, and only `maxParallelTasks > 0`, may originate one
- [x] 2.4 Wired into `(a *agent).processGeneration` at turn entry
- [x] 2.5 `ForgetSessionTaskLimit` on whole-tree session delete (`internal/app/app.go`)

## 3. Task-tool wiring

- [x] 3.1 Sync (`agent-tool.go`) and async (`agent-tool-async.go`) refusal message renamed to name the configured capacity and apply to either a flow's or a session's limit

## 4. API

- [x] 4.1 `APIAgent.maxParallelTasks` surfaced by `GET /agent` / `POST /agent/select`

## 5. Abort

- [x] 5.1 `descendantSessionIDs`: the whole subtree rooted at the aborted session, arbitrary depth, following `ParentSessionID` chains — a flow step's own session is structurally excluded, since `CreateFlowSession` never sets `ParentSessionID` (unlike `CreateTaskSession`, which a real task subagent uses); resolved once per abort and passed into both the kill pass and the cancel loop, not re-walked
- [x] 5.2 `abortSessionTree`: kill-and-suppress pass over the whole subtree BEFORE cancelling any session's own run in it — including the named session's own, which owns tasks keyed by its own session ID exactly like a descendant does, so it is not safe to cancel first either; a second kill-and-suppress pass after the named session's own run is cancelled narrows (does not close) the window for a task spawned between the two; only then is every OTHER descendant's own run cancelled
- [x] 5.3 `killRunningAsyncSubagents`: kill every running, non-`FlowOwned` `task async` subagent across a set of session ids, same mechanism `taskstop` uses for one task; returns the kill count
- [x] 5.4 `Task.SuppressResume`: the kill does not auto-resume the session it just stopped; a plain `taskstop` is unaffected

## 6. Tests

- [x] 6.1 `session_task_limit_test.go`: precedence unit tests (flow wins; flow step without its own limiter stays unbounded and still yields to one that has a limit; root-registered reused; only the root run originates; `0` installs nothing; forget-and-recreate)
- [x] 6.2 `session_task_limit_wiring_test.go`: real `processGeneration` wiring — persists across turns, flow wins, `0` unlimited, subagent session reuses root's limiter
- [x] 6.3 `session_task_limit_async_test.go`: end-to-end through the real `task` tool dispatch — N+1th refused while N run, accepted after one frees its slot (deadline-polled, not asserted immediately); matching sync-path test
- [x] 6.4 `internal/app/session_abort_test.go` (moved from `internal/api`): `killRunningAsyncSubagents` / `descendantSessionIDs` / `abortSessionTree` — own and nested descendants, unrelated session left alone, `FlowOwned`/non-`task` skipped, a flow step session (no `ParentSessionID`) excluded, nil registry/cancel no-ops, still cancels the named session when the tree can't be resolved, and three ordering regression tests: a descendant's own task is already `Killed` with `SuppressResume` set by the time that descendant's own cancel fires; the NAMED session's own task gets the same treatment before its own cancel fires; and a task spawned between the first kill pass and the named session's cancel is still caught by the second pass
- [x] 6.5 `background_suppress_resume_test.go`: `SuppressResume` skips auto-resume; plain kill still resumes
- [x] 6.6 `max_parallel_tasks_test.go`, `config_max_parallel_tasks_test.go`: merge precedence, negative clamp, zero-override-does-not-clobber
- [x] 6.7 `handler_agent_max_parallel_tasks_test.go`: `toAPIAgent` surfaces the resolved value
- [x] 6.8 `-race` with repeated runs on the async/sync limit tests and on `internal/api`, `internal/task`, `internal/config`, `internal/agent`
- [x] 6.9 `internal/flow/...` and `internal/llm/tools/...` show no new failures against an unpatched base run

## 7. Docs

- [x] 7.1 `docs/agents.md`: `maxParallelTasks` row, including the flow-step exemption and a corrected anchor link
- [x] 7.2 `docs/background-tasks.md`: abort note; "Capping concurrent subagents on an ordinary session" section, including the flow-step exemption
- [x] 7.3 `docs/server.md`: abort note

## 8. Review follow-ups

- [x] 8.1 Tree abort moved to `internal/app/session_abort.go` and exposed as `App.AbortSessionTree`, returning the kill count; the unused standalone tree-kill helper deleted; a nil session service falls back to the named session
- [x] 8.2 Bridge `cancelSession` (`/stop`, `/reset`) uses `App.AbortSessionTree` (cancelling only busy sessions) plus `task.KillSession` for the other task kinds; test `TestStopKillsAsyncSubagentsOfTheWholeSessionTree`
- [x] 8.3 The cap's size is sticky (fixed when the root session first creates the limiter): documented in `docs/agents.md`, the config and `APIAgent` field comments, and `specs/session-task-limit` (new scenario); `installSessionTaskLimit` and registry comments shortened
- [x] 8.4 `AGENTS.md`: `maxParallelTasks` bullet; `docs/background-tasks.md` and `docs/server.md` state that bridge `/stop` shares the abort and TUI Esc does not
- [x] 8.5 Second kill pass documented as narrowing, not closing, the spawn window (code comment and `specs/background-tasks`)
