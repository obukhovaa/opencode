# Spec Delta

## MODIFIED Requirements

### Requirement: Per-process in-memory task registry
The system SHALL maintain a process-global, in-memory registry of background tasks keyed by `task_id`. The registry SHALL be the single source of truth for the lifecycle state of every running, completed, killed, or failed background task. The registry MUST NOT persist its contents to any durable store; opencode restart loses all in-flight `bash`, `task`, `monitor` and cron tasks. A remote MCP task (kind `mcp`) is registered again from its stored follow record (see `mcp-remote-tasks`).

#### Scenario: Task is registered at spawn
- **WHEN** a tool spawns a background task (bash `run_in_background`, task `async`, monitor, cron-fired completion, a tool call answered with a remote MCP task)
- **THEN** the spawning code path registers a `Task` entry in the registry containing `id`, `session_id`, `kind`, initial `state = running`, `started_at`, `output_path`, `originating_tool_call_id`, and a lifecycle handle (`*os.Process` for shell-spawned, `context.CancelFunc` for subagent-spawned, `context.CancelFunc` of its follower for a remote MCP task, whose follower then asks the server to cancel)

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

### Requirement: Non-interactive waits wake on the first report or user input

When `agent.Service.RunWith` uses `RunOptions{NonInteractive: true}`, a natural
terminal turn with pending background work SHALL suspend generation until the first
unconsumed background report or queued user message. An explicit `yield` SHALL enter
the same event wait without a success claim or `struct_output` (see `yield-tool`).
All flow steps, including interactive flow steps, use this non-interactive runtime
mode. Interactive flow input is delivered through the step session's inbox.

#### Scenario: Composition rejection with a pending monitor report

**Background for all scenarios in this requirement**

Explicit `permission_denied`, `canceled` and `error` finish reasons SHALL end the run
before consuming queued reviewer input or entering a background report wait. Pending
reports MUST NOT turn these stop outcomes into another model call or a natural
completion. This does not change the existing report-driven re-entry after
`max_tokens` or the turn-budget exhaustion behavior.

A queued server event item (see `interactive-step-inbox`) SHALL wake the wait like a
queued user message. It SHALL NOT by itself count as pending work: a run with no
pending task and no queued user message ends although such an item is queued. An event
of a `wake: false` subscription (see `mcp-event-subscriptions`) is held outside the
session and SHALL NOT wake the wait.

Waking MUST NOT require all tasks to terminate. A monitor-event SHALL resume the
model while its subprocess is still running; completion of one task SHALL resume
the model while other tasks remain active. The runtime SHALL subscribe to session
report and inbox notifications before checking durable history and pending tasks,
so a report or user message racing with the wait cannot be lost. Already available
reports/input and an empty pending set SHALL avoid blocking. Background report waits
are scoped to the exact session and retain its process-global run slot.

A successful final return from a non-interactive run MUST still require zero pending
tasks for that session and consumption of newly committed reports/input. An early
`struct_output` MUST NOT bypass this guarantee. After processing a report, the model
may perform independent work, stop a watch it no longer needs, or yield again. The
pending set SHALL be checked again on subsequent terminal turns, including tasks
spawned in later cycles. Cancellation, turn-budget exhaustion and other run failures
can stop observation with tasks still pending; they MUST NOT be described as success.

Foreground sleep interception remains a separate compatibility guard. When the
session or its direct children have pending non-monitor tasks, a foreground bash
command beginning with a wall-clock wait SHALL be redirected to `WaitForActiveTasks`
with `ScopeSessionAndChildren`, as defined in `bash-background-mode`. That primitive
waits for all tasks in its snapshot to terminate. It MUST NOT be confused with the
first-report wait used by `yield` and natural non-interactive terminal turns.

Report waits MUST use the surrounding `ctx` as their deadline, with no additional
internal timeout. Flow callers derive that context from `Step.Timeout` or
`OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT` (see `flow-runtime-resume`). Stall
detection SHALL continue alongside the wait and MAY terminate stalled task-kind
subagents as defined in `background-task-stall-detection`; it MUST NOT treat a silent
monitor as stalled. Periodic progress logs SHALL name still-pending tasks by ID, kind
and age without imposing a deadline. No progress log is needed for an immediate return.

**Example**

- **GIVEN** a monitor report commits while a composition child awaits permission
- **WHEN** the permission request is rejected
- **THEN** the run SHALL finish with `permission_denied` without another model call
- **AND** the rejected child SHALL NOT execute, the monitor SHALL remain active, and queued reviewer input SHALL remain queued

#### Scenario: Flow step waits for background bash before returning struct_output

- **WHEN** a non-interactive flow step starts background bash and emits an early `struct_output`
- **THEN** the run MUST NOT return successfully while that bash remains pending
- **AND** its completion report MUST resume generation so the model can incorporate the result
- **AND** the final output delivered to the flow runner MUST reflect the response after the completion report

#### Scenario: One task reports while another remains active

- **GIVEN** two background tasks are pending when the model emits a natural `end_turn`
- **WHEN** one task commits a completion report
- **THEN** the run MUST resume the model with that report while the other task remains running
- **AND** a later successful final return MUST still require the other task to finish or be stopped

#### Scenario: Monitor event wakes before subprocess exit

- **GIVEN** a flow run is waiting on a streaming monitor
- **WHEN** a non-terminal monitor-event pair commits
- **THEN** the run MUST resume with the report while the monitor remains `running`
- **AND** it MUST NOT kill the monitor merely to wake the model

#### Scenario: Queued user input wakes a flow wait

- **GIVEN** an interactive flow step is running with `NonInteractive: true` and a pending task
- **WHEN** reviewer input enters its session inbox while generation is suspended
- **THEN** the existing run MUST resume with that input without waiting for task completion
- **AND** it MUST retain the step's agent, tools and output schema

#### Scenario: Server event wakes a flow wait

- **GIVEN** a flow step is waiting for a pending task
- **WHEN** a server event item is queued for its session
- **THEN** the existing run MUST resume with that event without waiting for task completion

#### Scenario: Passive delivery during a wait

- **GIVEN** a non-interactive run is waiting for a pending task
- **WHEN** an event of a `wake: false` subscription arrives for its session
- **THEN** the run keeps waiting and nothing is written to the session for that event

#### Scenario: Report races with entry into the wait

- **WHEN** a report commits before or during the wait's history/pending checks
- **THEN** the runtime MUST observe it from durable history or the subscribed session channel
- **AND** it MUST NOT require a second report to wake

#### Scenario: Model attempts to self-poll with sleep while tasks pending

- **GIVEN** a non-interactive flow step has pending non-monitor tasks
- **WHEN** the model issues foreground `bash sleep N` with an optional trailer
- **THEN** the runtime MUST redirect the sleep to the snapshot terminal-task wait
- **AND** the result MUST describe the completed tasks and run any permitted trailer after waiting

#### Scenario: Tasks spawned across multiple cycles remain pending

- **GIVEN** a run processes a first report and then spawns additional background work
- **WHEN** the model next ends its turn
- **THEN** the runtime MUST re-check the current pending set
- **AND** it MUST NOT return successfully while any exact-session task remains pending

#### Scenario: Event cap does not bypass final completion

- **WHEN** a flow step starts a monitor with `max_events: 1` and yields
- **THEN** its monitor-event MAY wake the model before the terminal report
- **AND** final success MUST still wait for no pending tasks and consumption of the terminal report

#### Scenario: Interactive run releases instead of holding

- **GIVEN** a TUI or bridge run uses `NonInteractive: false` and has pending background work
- **WHEN** the model emits `end_turn` or calls `yield`
- **THEN** the run SHALL release its session slot
- **AND** user input can start a new turn
- **AND** a later background report SHALL use the existing idle auto-resume path
- **AND** foreground sleep SHALL retain its existing interactive behavior

#### Scenario: Context deadline bounds a natural end-of-turn wait

- **GIVEN** the run has a context deadline and pending tasks
- **WHEN** that context expires during a natural end-of-turn wait
- **THEN** the runtime MUST record the synthetic wait-timeout note for the pending tasks
- **AND** stop waiting with the latest `AgentEvent`, without claiming those tasks succeeded

#### Scenario: Progress logs do not bound the wait

- **GIVEN** a pending task has produced no report or inbox input for several progress intervals
- **AND** the surrounding context has no deadline
- **THEN** the wait SHALL keep logging the pending task's ID, kind and age
- **AND** logging SHALL NOT end the wait

#### Scenario: Stalled subagent reports while other tasks remain active

- **GIVEN** one task-kind subagent has exceeded `backgroundTasks.stallThreshold`
- **WHEN** stall handling terminates it and writes its completion report
- **THEN** the report SHALL wake the model without requiring other active tasks to terminate

#### Scenario: Healthy silent monitor keeps waiting

- **GIVEN** the only pending task is a monitor whose pattern has not matched
- **AND** there is no inbox input or context deadline
- **THEN** the runtime SHALL keep waiting for a report or user input
- **AND** silence SHALL NOT trigger stall termination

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
