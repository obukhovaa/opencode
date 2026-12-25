# Spec Delta

## MODIFIED Requirements

### Requirement: Per-process in-memory task registry
The system SHALL maintain a process-global, in-memory registry of background tasks keyed by `task_id`. The registry SHALL be the single source of truth for the lifecycle state of every running, completed, killed, or failed background task. The registry MUST NOT persist its contents to any durable store; opencode restart loses all in-flight `bash`, `task`, `monitor` and cron tasks. A remote MCP task (kind `mcp`) is registered again from its stored follow record (see `mcp-remote-tasks`).

#### Scenario: Task is registered at spawn
- **WHEN** a tool spawns a background task (bash `run_in_background`, task `async`, monitor, cron-fired completion, a tool call answered with a remote MCP task)
- **THEN** the spawning code path registers a `Task` entry in the registry containing `id`, `session_id`, `kind`, initial `state = running`, `started_at`, `output_path`, `originating_tool_call_id`, and a lifecycle handle (`*os.Process` for shell-spawned, `context.CancelFunc` for subagent-spawned, a stop function that asks the server to cancel for a remote MCP task)

#### Scenario: Restart drops in-flight tasks
- **WHEN** opencode restarts while one or more `bash`, `task` or `monitor` tasks have state `running`
- **THEN** the registry is empty after boot and no completion notification is injected for the lost tasks; the agent's session still contains the original spawn ack message referencing the now-orphaned `task_id`

#### Scenario: Lookup by id
- **WHEN** a caller invokes `Registry.Get(taskID)`
- **THEN** the caller receives the `Task` entry and an existence boolean; concurrent lookups are safe via internal `sync.RWMutex`

#### Scenario: Per-session listing
- **WHEN** a caller invokes `Registry.ListBySession(sessionID)`
- **THEN** the caller receives every `Task` whose `session_id` matches, regardless of state, in registration order

#### Scenario: Remote MCP task is registered again
- **WHEN** opencode restarts while a remote MCP task of a session it serves is running on its server
- **THEN** the task is registered again under its `task_id` when it is taken over, and its completion is delivered once

### Requirement: Task ID format
Task IDs SHALL be of the form `<kind>_<base32(16-byte-random)>`, where `kind` is one of `shell`, `agent`, `monitor`, `cron`, or `mcp`, lowercase. The random component MUST be cryptographically random and base32-encoded without padding. IDs MUST be globally unique within a process; the registry MUST refuse to register a duplicate.

#### Scenario: Bash background mode produces a `shell_` ID
- **WHEN** the bash tool is invoked with `run_in_background: true`
- **THEN** the ack ToolResult contains a `task_id` matching `^shell_[A-Z2-7]+$` (16 random bytes → 26 base32 chars)

#### Scenario: Task async mode produces an `agent_` ID
- **WHEN** the task tool is invoked with `async: true`
- **THEN** the ack ToolResult contains a `task_id` matching `^agent_[A-Z2-7]+$`

#### Scenario: Monitor produces a `monitor_` ID
- **WHEN** the monitor tool is invoked
- **THEN** the ack ToolResult contains a `task_id` matching `^monitor_[A-Z2-7]+$`

#### Scenario: A remote MCP task produces an `mcp_` ID
- **WHEN** a tool call is answered with a remote MCP task
- **THEN** the acknowledgement contains a `task_id` matching `^mcp_[A-Z2-7]+$`

## ADDED Requirements

### Requirement: Remote MCP tasks are a registry kind

A remote MCP task SHALL be a registry task of kind `mcp` with the states of every other kind: the remote status `completed` maps to `completed`, `failed` and every local give-up to `failed`, and `cancelled` or a local stop to `killed`; `working` and `input_required` keep it `running`. It SHALL have an output file that receives the full result at completion, SHALL count as pending for the exact-session waits and the foreground-wait redirect, and SHALL NOT be subject to stall detection.

#### Scenario: Pending for a non-interactive wait
- **WHEN** a non-interactive run's model ends its turn while a task of kind `mcp` is running for its session
- **THEN** the run waits for a report as it does for a pending `bash` task

#### Scenario: Input required is still running
- **WHEN** the server reports `input_required`
- **THEN** the registry state stays `running`

#### Scenario: Output file
- **WHEN** a remote MCP task completes with a result
- **THEN** `<data dir>/tasks/<task_id>.out` holds the full rendered result before the report is written

#### Scenario: Long silence
- **WHEN** a remote MCP task has reported `working` for longer than the stall threshold
- **THEN** stall detection does not end it
