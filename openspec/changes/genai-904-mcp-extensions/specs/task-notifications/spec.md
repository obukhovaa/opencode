# Spec Delta

## MODIFIED Requirements

### Requirement: `EnqueueTaskCompletion` is the single injection primitive
The system SHALL expose exactly one public function for asynchronously injecting a background-task event into a session's message log: `task.EnqueueTaskCompletion(ctx, CompletionInput)`. All callers (bash background, task async, monitor, cron, remote MCP task follow-up, MCP event delivery) MUST use this function. No other code path is permitted to write the synthetic Assistant(ToolCall)+Tool(ToolResult) shape that this primitive produces.

#### Scenario: Cron uses the primitive
- **WHEN** the cron scheduler's `writeSyntheticMessages` fires
- **THEN** it calls `task.EnqueueTaskCompletion` with `OriginatingToolName: "task"` and `Kind: KindCron`; it does not call `messages.CreatePair` directly

#### Scenario: Bash background uses the primitive
- **WHEN** a bash subprocess started with `run_in_background: true` exits
- **THEN** the bash tool's monitor goroutine calls `task.EnqueueTaskCompletion` with `OriginatingToolName: "bash"` and `Kind: KindBash`

#### Scenario: Task async uses the primitive
- **WHEN** an async task tool's subagent run finishes
- **THEN** the task tool's monitor goroutine calls `task.EnqueueTaskCompletion` with `OriginatingToolName: "task"` and `Kind: KindTask`

#### Scenario: Monitor uses the primitive for every event
- **WHEN** a monitor task's coalesce window expires with one or more matched lines
- **THEN** the monitor's tick handler calls `task.EnqueueTaskCompletion` with `OriginatingToolName: "monitor"`, `Kind: KindMonitor`, and `Status: StatusMonitorEvent`

#### Scenario: Remote MCP task uses the primitive
- **WHEN** a followed remote MCP task reaches a terminal status
- **THEN** its follower calls `task.EnqueueTaskCompletion` with `OriginatingToolName: "mcp_task"` and `Kind: KindMCP`

#### Scenario: MCP event delivery uses the primitive
- **WHEN** an MCP event is stored in a session, at once or when a run drains it from its inbox
- **THEN** the pair is written by `task.EnqueueTaskCompletion` with `OriginatingToolName: "mcp_event"` and a non-terminal status; the inbox drain does not call `messages.CreatePair` itself

## ADDED Requirements

### Requirement: Reports of MCP tasks and events carry fixed names

The synthetic pair of a remote MCP task SHALL use the tool name `mcp_task`, and the pair of an MCP event delivery the tool name `mcp_event`, whichever server they come from. The server, the tool or event type and the task id SHALL travel in the pair's input; the arguments of the original call SHALL NOT be repeated. Neither name is a callable tool. A run in flight SHALL consume both as background reports, like `bash`, `task` and `monitor` pairs.

#### Scenario: Report consumed by a busy run
- **WHEN** an `mcp_task` pair commits while a run executes a tool batch on the session
- **THEN** the run's next model request contains the complete batch followed by the pair, once

#### Scenario: Original call is not repeated
- **WHEN** a call with a long `message` argument was answered with a task and the task completes
- **THEN** the report's input names the server, the tool and the task id and does not contain the `message` argument

#### Scenario: Agent without such a tool
- **WHEN** the session's agent declares no tool named `mcp_task` or `mcp_event`
- **THEN** the pair is still sent to the provider as history and the request is accepted

### Requirement: A report can be written without resuming the session

A caller of the primitive SHALL be able to write a pair that never starts a run: neither the idle auto-resume nor the release-time handoff starts one for it. An MCP event delivery to a flow-owned session, a delivery stored by a run's own inbox drain and a delivery of a `wake: false` subscription SHALL be written this way. A `wake: false` delivery SHALL also leave session watchers asleep.

#### Scenario: Event drained by a flow step
- **WHEN** a flow step's run stores an event item from its inbox
- **THEN** the pair is written and no resume is recorded for the session, so nothing starts on it after the step routed

#### Scenario: Passive delivery to an idle session
- **WHEN** a `wake: false` delivery is written to an idle interactive session
- **THEN** `ResumeSession` is not called

#### Scenario: Passive delivery during a wait
- **WHEN** a `wake: false` delivery is written while a non-interactive run waits for a background report
- **THEN** the run keeps waiting

### Requirement: A resume caused by an MCP report takes the chat route for a chat-bound session

When a report of a remote MCP task or of an MCP event would start a run on a session that is bound to a chat peer through this process, the runtime SHALL hand the resume to the bridge's session dispatcher as a wake turn instead of starting the run itself. Resumes caused by `bash`, `task`, `monitor` and cron reports SHALL keep their existing route. In pool mode no wake turn SHALL be started.

#### Scenario: Remote task completes for a chat session
- **WHEN** an `mcp_task` report is written for an idle session bound to a chat thread
- **THEN** one wake turn is queued on the session's dispatcher and no run is started outside it

#### Scenario: Background bash completes for a chat session
- **WHEN** a `bash` completion is written for the same session
- **THEN** the session is resumed as before this change, outside the dispatcher

#### Scenario: Session not bound here
- **WHEN** an `mcp_event` report is written for an idle session with no chat binding in this process
- **THEN** the existing idle auto-resume starts the run
