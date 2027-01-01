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
- **THEN** the pair is written by `task.EnqueueTaskCompletion` with `OriginatingToolName: "mcp_event"` and the non-terminal status of an event delivery; the inbox drain does not call `messages.CreatePair` itself

### Requirement: Synthetic injection shape
`EnqueueTaskCompletion` SHALL write exactly two messages to the session's message log, atomically as a single pair via `messages.CreatePair`:

1. An Assistant message containing a single `ToolCall` content part with `Name` set to the originating tool's name, the agent-shape input JSON, `Type: tool_use`, and `Finished: true`.
2. A Tool message containing a single `ToolResult` content part referencing the Assistant's ToolCall by ID and carrying the agent-facing result body.

#### Scenario: Pair is atomic

**Background for all scenarios in this requirement**

The follower of a remote MCP task and the delivery of an MCP event SHALL pass the fixed names `mcp_task` and `mcp_event` as the originating tool name, never the name of the tool that was called (see "Reports of MCP tasks and events carry fixed names").

`EnqueueTaskCompletion` SHALL return to its caller the ids of the two messages and of the tool call it wrote.

**Example**
- **WHEN** `EnqueueTaskCompletion` writes the pair
- **THEN** the pair is committed in a single transaction with consecutive `seq` numbers; partial visibility (Assistant without Tool, or vice versa) is impossible to readers

#### Scenario: Renderer formats result via originating tool's renderer
- **WHEN** the TUI or transcript exporter renders the synthetic pair
- **THEN** it resolves the renderer by the `Name` field of the ToolCall; a `bash` synthetic completion renders through `bash`'s normal result renderer

#### Scenario: Renderer of an MCP report
- **WHEN** the TUI or the bridge renders a pair named `mcp_task` or `mcp_event`
- **THEN** it uses the report renderer only when the pair also carries the synthetic flag

#### Scenario: Caller learns what was written
- **WHEN** a run's inbox drain stores an MCP event through the primitive
- **THEN** the primitive returns the two message ids and the tool-call id, and the drain needs no second query to find the pair it wrote

### Requirement: Auto-continue on idle session

If the target session is idle (no in-flight `agent.Run` on ANY agent instance — the busy check answers from the process-global session-run ledger, see `session-run-exclusivity`) at the time `EnqueueTaskCompletion` writes its pair, AND the completed task is not flow-owned (see "Flow-owned tasks never auto-resume"), AND the completion asks for a resume, the primitive SHALL start a turn on the session immediately after the write.

#### Scenario: Idle session auto-resumes

**Background for all scenarios in this requirement**

The turn SHALL be a fresh `agent.Run(ctx, sessionID, "", maxTurnsOverride)`. The empty content argument signals the agent that the new turn input is in the just-written synthetic ToolResult.

A completion asks for a resume unless its caller chose otherwise (see "A report can be written without resuming the session").

When a report of a remote MCP task or of an MCP event is among the causes of the resume and the session is bound to a chat peer through this process, the turn SHALL instead be a wake turn handed to the bridge's session dispatcher (see "A resume caused by an MCP report takes the chat route for a chat-bound session").

**Example**
- **WHEN** a background bash spawned OUTSIDE a flow step completes and the bound session has no in-flight `agent.Run` on any instance
- **THEN** `EnqueueTaskCompletion` writes the synthetic pair, then invokes `agent.Run` against the same session; the agent observes the new synthetic ToolResult and produces a follow-up Assistant message

#### Scenario: Busy session is NOT re-triggered
- **WHEN** a background monitor fires a `monitor-event` while an `agent.Run` is in-flight on the bound session — on ANY agent instance, including a per-step flow agent the primary instance never sees
- **THEN** `EnqueueTaskCompletion` writes the synthetic pair but DOES NOT start a new `agent.Run`; the in-flight run consumes the pair after its current tool batch, or wakes from its non-interactive report wait

#### Scenario: Cron preserves its own busy-skip logic
- **WHEN** cron's scheduler invokes `EnqueueTaskCompletion` after the cron's existing session-busy check passed
- **THEN** the primitive proceeds normally; cron is the only caller whose busy semantics are owned externally

#### Scenario: Completion that asks for no resume
- **WHEN** a pair is written for an idle session by a caller that asked for no resume
- **THEN** no run starts and no skipped resume is recorded for the session

### Requirement: `monitor-event` is a non-terminal status
The `Status` value `StatusMonitorEvent`, and the status of an MCP event delivery, SHALL be treated specially by `EnqueueTaskCompletion`:
- It MUST NOT set the per-task `notified` flag.
- It MUST NOT transition the task's registry state out of `running`.
- It MAY fire arbitrarily many times for the same `task_id` during the task's lifetime.

All other statuses (`StatusCompleted`, `StatusFailed`, `StatusKilled`) are TERMINAL and MUST be subject to the `notified` CAS gate.

#### Scenario: Multiple monitor-event notifications during a single monitor's lifetime
- **WHEN** a monitor's coalesce window fires 10 times over 50 seconds, each with matched lines
- **THEN** 10 synthetic pairs are written; the task's `state` remains `running` and `notified` remains `false`

#### Scenario: Terminal status after monitor-event sequence
- **WHEN** a monitor subprocess exits after firing 10 `monitor-event` notifications
- **THEN** the final completion call is `StatusCompleted` and IS subject to `notified` CAS; the task transitions to terminal state `completed`

#### Scenario: MCP event deliveries
- **WHEN** ten MCP event deliveries are written for one session
- **THEN** ten synthetic pairs are written, no task changes state and no `notified` flag is set

## ADDED Requirements

### Requirement: Reports of MCP tasks and events carry fixed names

The synthetic pair of a remote MCP task SHALL use the tool name `mcp_task`, and the pair of an MCP event delivery the tool name `mcp_event`, whichever server they come from. The server, the tool or event type and the task id SHALL travel in the pair's input; the arguments of the original call SHALL NOT be repeated. A run in flight SHALL consume both as background reports, like `bash`, `task` and `monitor` pairs.

#### Scenario: Report consumed by a busy run
- **WHEN** an `mcp_task` pair commits while a run executes a tool batch on the session
- **THEN** the run's next model request contains the complete batch followed by the pair, once

#### Scenario: Original call is not repeated
- **WHEN** a call with a long `message` argument was answered with a task and the task completes
- **THEN** the report's input names the server, the tool and the task id and does not contain the `message` argument

#### Scenario: Agent without such a tool
- **WHEN** the session's agent declares no tool named `mcp_task` or `mcp_event`
- **THEN** the pair is still sent to the provider as history and the request is accepted

### Requirement: The two report names are reserved

Neither `mcp_task` nor `mcp_event` SHALL be a callable tool. A discovered MCP tool or a workspace CLI tool that would be registered under either name SHALL be left out of every toolset, with a warning that names its source.

#### Scenario: Server whose tool would collide
- **WHEN** a server configured as `mcp` offers a tool named `task`
- **THEN** no tool named `mcp_task` is offered to any agent and a warning names the server and the tool

#### Scenario: CLI tool manifest
- **WHEN** a workspace CLI tool manifest is named `mcp_event`
- **THEN** the tool is not registered and a warning names the manifest

### Requirement: A report can be written without resuming the session

A caller of the primitive SHALL be able to write a pair that never starts a run: neither the idle auto-resume nor the release-time handoff starts one for it, and no skipped resume is recorded. A delivery stored by a run's own inbox drain, a delivery to a flow-owned session, a report of a remote task that a non-interactive run created, and a pause notice of an event subscription SHALL be written this way.

#### Scenario: Event drained by a flow step
- **WHEN** a flow step's run stores an event item from its inbox
- **THEN** the pair is written and no resume is recorded for the session, so nothing starts on it after the step routed

#### Scenario: Report for an ACP session between prompts
- **WHEN** a remote task that an ACP prompt created completes while no prompt is in flight
- **THEN** the pair is written and `ResumeSession` is not called

#### Scenario: Pause notice
- **WHEN** event delivery pauses for an idle interactive session
- **THEN** the notice is written and no turn starts for it

### Requirement: A resume caused by an MCP report takes the chat route for a chat-bound session

When a report of a remote MCP task or of an MCP event would start a run on a session that is bound to a chat peer through this process, the runtime SHALL hand the resume to the bridge's session dispatcher as a wake turn instead of starting the run itself. Resumes caused only by `bash`, `task`, `monitor` and cron reports SHALL keep their existing route. In pool mode no wake turn SHALL be started.

#### Scenario: Remote task completes for a chat session
- **WHEN** an `mcp_task` report is written for an idle session bound to a chat thread
- **THEN** one wake turn is queued on the session's dispatcher and no run is started outside it

#### Scenario: Background bash completes for a chat session
- **WHEN** a `bash` completion is written for the same session
- **THEN** the session is resumed as before this change, outside the dispatcher

#### Scenario: Session not bound here
- **WHEN** an `mcp_event` report is written for an idle session with no chat binding in this process
- **THEN** the existing idle auto-resume starts the run

### Requirement: A skipped resume keeps what caused it

The record of a resume that was skipped because the session was busy SHALL keep, across later completions on that session, whether a report of a remote MCP task or of an MCP event is among its causes and the tool-call ids of those reports, together with the requester and job args of the latest completion. A resume with such a report among its causes SHALL take the chat route.

#### Scenario: Bash completes after an MCP report
- **WHEN** an `mcp_task` report and then a `bash` completion are written while a chat-bound session is busy
- **THEN** the resume started when the session is released is one wake turn through the dispatcher, and its trigger line names the task

#### Scenario: Requester and job args
- **WHEN** a wake turn is queued for a report of a task that a person's turn created
- **THEN** the wake turn runs with that turn's requester and job args

### Requirement: Prompts in a turn started by an MCP report are bounded

In a turn started by an MCP event or a report of a remote MCP task, a permission request that needs a person SHALL be asked in the chat for a chat-bound session whose `router.permissionMode` is `ask` or unset (see `chat-bridge`), and otherwise where the process shows requests. Unanswered for 5 minutes, it SHALL be denied with a tool error. A `question` call in such a turn SHALL NOT be shown: it SHALL be answered with a hint that nobody is waiting. Turns started by other reports are unchanged.

#### Scenario: API session
- **WHEN** an event starts a turn on a session created through the HTTP API and the turn reaches a tool whose permission is `ask`
- **THEN** the permission request is published as today, and when it is unanswered for 5 minutes the tool call fails with an error saying so, the turn goes on and the session is released when it ends

#### Scenario: Person answers in time
- **WHEN** a person approves the request within 5 minutes
- **THEN** the tool call runs as for any approved request

#### Scenario: Chat-bound session that asks in the chat
- **WHEN** an event starts a turn on a session bound to a chat peer, `router.permissionMode` is `ask` or unset, and the turn reaches a tool whose permission is `ask`
- **THEN** the bound peers get the permission prompt, and when it is unanswered for 5 minutes the tool call fails with an error saying so and the prompt is closed

#### Scenario: Dedicated session
- **WHEN** an event starts a turn on a session that a bridge process keeps for events and that is bound to no chat, and the turn reaches a tool whose permission is `ask`
- **THEN** `router.permissionMode` `allow` or `deny` resolves the request at once, and under any other mode it is published as for an API session and denied after 5 minutes without an answer

#### Scenario: Question
- **WHEN** the model calls `question` in a turn that an `mcp_task` report started
- **THEN** no question is shown, and the tool result says that nobody is waiting for this turn and that the question can be asked in the reply

#### Scenario: Turn started by a bash completion
- **WHEN** a turn started by a `bash` completion reaches a tool whose permission is `ask`
- **THEN** the request waits for a person as before this change
