# Spec Delta

## MODIFIED Requirements

### Requirement: `taskstop` is synchronous
The `taskstop` tool SHALL block until the kill operation has completed, including:
1. Signal sent (SIGTERM for subprocess, `Cancel()` for subagent and for the follower of a remote MCP task).
2. Subprocess exit observed (with a 5-second SIGTERM-to-SIGKILL escalation if needed).
3. Synthetic `Status: StatusKilled` completion notification written via `EnqueueTaskCompletion`.

The tool MUST return only after step 3 completes successfully.

#### Scenario: Subprocess respects SIGTERM

**Background for all scenarios in this requirement**

For a remote MCP task, step 2 SHALL be the server's answer to the follower's `tasks/cancel`, or the end of that request's 10 second bound. `taskstop` SHALL wait up to 12 seconds for the killed report of such a task. When the report is not written by then, the tool SHALL return all the same and its result SHALL say that the stop was requested and is still in progress; the task is already `killed` locally.

`Registry.Kill` itself SHALL NOT wait for the server: every other caller of it — the TUI, the chat `/stop` and stop-turn paths, session deletion — returns at once.

**Example**
- **WHEN** the bash subprocess installs a SIGTERM handler and exits cleanly within 1 second
- **THEN** `taskstop` returns 1 second later; the synthetic completion is already in the message log

#### Scenario: Subprocess ignores SIGTERM
- **WHEN** the bash subprocess ignores SIGTERM
- **THEN** after 5 seconds the kill path escalates to SIGKILL; `taskstop` returns ~5 seconds later; the synthetic completion is written with status killed

#### Scenario: Subagent kill via context cancel
- **WHEN** `taskstop` targets an `agent_*` task
- **THEN** the registry calls the stored `context.CancelFunc`; the subagent's `agent.Run` returns with cancellation error; cost rollup runs; synthetic completion with `StatusKilled` is written; `taskstop` returns

#### Scenario: Remote task, server confirms
- **WHEN** `taskstop` targets an `mcp_*` task and the server acknowledges `tasks/cancel` after 2 seconds
- **THEN** `taskstop` returns about 2 seconds later with "Task <id> killed", and the killed report is already in the message log

#### Scenario: Remote task, server silent
- **WHEN** the server does not answer `tasks/cancel` within 10 seconds
- **THEN** `taskstop` returns after that bound, the killed report is in the message log, and the result says the server did not confirm the cancellation

#### Scenario: Stop from outside the tool
- **WHEN** a chat peer's `/stop` kills two remote tasks of a session
- **THEN** the command's answer is not delayed by either server, and each task's `tasks/cancel` follows

## ADDED Requirements

### Requirement: Remote MCP tasks are listed and stopped

`tasklist` SHALL list tasks of kind `mcp` in the same session scope as other kinds, each row with the server, the tool, the remote status and the status message on one line. `taskstop` SHALL stop such a task through its follower, which asks the server to cancel, and its result SHALL say whether the server confirmed. The descriptions of both tools SHALL stay unchanged.

#### Scenario: Row of a running remote task
- **WHEN** the agent invokes `tasklist` while a remote task is `working` with status message "queued behind 2 jobs"
- **THEN** the row shows `kind=mcp`, the server, the tool, `working` and that message

#### Scenario: Stop confirmed
- **WHEN** the agent invokes `taskstop` on a running remote task and the server acknowledges `tasks/cancel`
- **THEN** the server received one `tasks/cancel` and the tool returns "Task <id> killed"

#### Scenario: Child-owned remote task
- **WHEN** a subagent of the caller is waiting inside a call for a remote task
- **THEN** the task is listed as child-owned, and `taskstop` from the caller ends the subagent's call with a cancellation error and sends the server one `tasks/cancel`
