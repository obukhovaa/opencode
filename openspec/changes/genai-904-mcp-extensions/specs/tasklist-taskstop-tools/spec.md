# Spec Delta

## ADDED Requirements

### Requirement: Remote MCP tasks are listed and stopped

`tasklist` SHALL list tasks of kind `mcp` in the same session scope as other kinds, each row with the server, the tool, the remote status and the status message on one line. `taskstop` on such a task SHALL return once `tasks/cancel` was answered or its 10 second bound passed, and the killed report was written; its result SHALL say whether the server confirmed. The descriptions of both tools SHALL stay unchanged.

#### Scenario: Row of a running remote task
- **WHEN** the agent invokes `tasklist` while a remote task is `working` with status message "queued behind 2 jobs"
- **THEN** the row shows `kind=mcp`, the server, the tool, `working` and that message

#### Scenario: Stop confirmed
- **WHEN** the agent invokes `taskstop` on a running remote task and the server acknowledges `tasks/cancel`
- **THEN** the tool returns "Task <id> killed", and the killed report is already in the message log

#### Scenario: Stop not confirmed
- **WHEN** the server does not answer `tasks/cancel` within 10 seconds
- **THEN** the tool returns after that bound, the task is `killed`, and the result says the server did not confirm

#### Scenario: Child-owned remote task
- **WHEN** a subagent of the caller is waiting inside a call for a remote task
- **THEN** the task is listed as child-owned and `taskstop` from the caller ends the subagent's call with a cancellation error
