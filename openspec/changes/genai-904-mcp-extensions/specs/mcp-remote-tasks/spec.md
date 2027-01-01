# Spec Delta

## Purpose

Defines what happens when an MCP server answers a tool call with a task instead of a result (the `io.modelcontextprotocol/tasks` extension): how the task is followed and stopped, and how its result reaches the calling session in every runtime mode, across input requests, error answers, forgotten tasks and process restarts.

## ADDED Requirements

### Requirement: A task answer becomes a background task

When a `tools/call` to a server whose tasks extension is in use is answered with `resultType: "task"`, the client SHALL register a background task of kind `mcp` owned by the calling session and return an acknowledgement as the tool result at once. The acknowledgement SHALL name the background task id, the server, the tool and the task's status message, and SHALL say that the result arrives by itself and is not to be polled for.

#### Scenario: Call answered with a task

- **WHEN** a tool call is answered with a task in status `working`
- **THEN** the tool result is an acknowledgement with a task id matching `^mcp_[A-Z2-7]+$`, and the task is listed by `tasklist` as running

#### Scenario: Call answered with a result

- **WHEN** the same server answers another call with an ordinary result
- **THEN** the result is returned as before this change and no background task is registered

#### Scenario: Task already terminal

- **WHEN** the task in the answer already has status `completed` and carries no result
- **THEN** the client fetches its result with one `tasks/get` and returns it as the tool result, without an acknowledgement

#### Scenario: Server offers tasks and the entry sets nothing

- **WHEN** a server that advertises the tasks extension answers a call with a task, and its entry has no `extensions` block
- **THEN** the task is acknowledged and followed

#### Scenario: The server decides call by call

- **WHEN** a server answers one call of a tool with a task and the next call of the same tool with an ordinary result
- **THEN** the first is acknowledged and followed, and the second is returned as a result

### Requirement: Task results are read by status

Results of `tasks/get`, `tasks/update` and `tasks/cancel` SHALL be dispatched on the task's `status` and SHALL be accepted with `resultType` `complete`, `task` or absent. A task answer or a poll result that is terminal and carries its `result` or `error` inline SHALL be used as it is, with no further request for it.

#### Scenario: Poll result typed as a task

- **WHEN** `tasks/get` returns `status: "completed"` with `resultType: "task"` and an inline result
- **THEN** the report carries that result, exactly as for `resultType: "complete"`

#### Scenario: Inline result in the task answer

- **WHEN** a `tools/call` is answered with `resultType: "task"`, status `completed` and the tool result inline
- **THEN** that result is returned as the tool result and no `tasks/get` is sent

#### Scenario: Inline error in the task answer

- **WHEN** a `tools/call` is answered with `resultType: "task"`, status `failed` and an inline `error`
- **THEN** the tool result is an error stating that code and message, and no `tasks/get` is sent

### Requirement: A task answer outside the extension is an invalid response

A result with `resultType: "task"` on a request that did not declare the tasks extension SHALL be returned to the model as a tool error that says the server sent an invalid response. No task SHALL be followed and the client SHALL stay in use.

#### Scenario: Extension switched off

- **WHEN** a server whose entry sets `extensions.tasks.enabled: false` answers `tools/call` with `resultType: "task"`
- **THEN** the model receives an error result and no `tasks/get` is sent

### Requirement: A followed task is polled within bounds

The client SHALL poll `tasks/get` under the connection identity of the call that created the task, at the interval the server last gave, clamped to between 1 second and 10 minutes, and every 5 seconds when the server gives none. Each poll SHALL be bounded to 30 seconds. A poll that fails in transport SHALL be retried with a backoff of at most 60 seconds. The client SHALL NOT depend on `notifications/tasks`.

#### Scenario: Fast interval

- **WHEN** a task carries `pollIntervalMs: 50`
- **THEN** the client polls once a second

#### Scenario: Slow interval

- **WHEN** a task carries `pollIntervalMs: 300000`
- **THEN** the client polls every five minutes, not sooner

#### Scenario: Interval above the ceiling

- **WHEN** a task carries `pollIntervalMs: 3600000`
- **THEN** the client polls every ten minutes

#### Scenario: Interval changes

- **WHEN** a later `tasks/get` result carries a different `pollIntervalMs`
- **THEN** the next poll uses the new value within the same bounds

#### Scenario: Server unreachable for a while

- **WHEN** three polls fail to connect and the fourth succeeds
- **THEN** the task is still followed and no report was delivered for the failures

### Requirement: An error answer to a poll backs off or ends the task

A `tasks/get` answered with `-32603`, `-32025`, HTTP 429 or HTTP 5xx SHALL be retried with the transport backoff. A `tasks/get` answered three times in a row with `-32021`, `-32601`, `-32022`, HTTP 401, HTTP 403 or any other JSON-RPC error except `-32602` SHALL end the task with a failed report that names the code.

#### Scenario: Rate limited

- **WHEN** two polls are answered with HTTP 429 and the third with `working`
- **THEN** the task is still followed and the polls after a 429 were spaced by the backoff

#### Scenario: Extension withdrawn

- **WHEN** three consecutive polls are answered with `-32021`
- **THEN** the session gets one failed report naming `-32021` and no further poll is sent

#### Scenario: Method no longer offered

- **WHEN** three consecutive polls on a 2026-07-28 HTTP connection are answered with status 404
- **THEN** the session gets one failed report saying the server no longer offers the method, and the client stays pooled

#### Scenario: Credentials rejected

- **WHEN** three consecutive polls are answered with HTTP 403
- **THEN** the session gets one failed report naming the status

### Requirement: A terminal task delivers one report

When a poll returns a terminal status the client SHALL deliver exactly one report to the owning session through the completion primitive and end the background task. `completed` SHALL deliver the tool result rendered as a synchronous result would be, with an `isError` result still marked as an error; `failed` SHALL deliver the JSON-RPC error's code and message as a failed report; `cancelled` SHALL deliver a killed report.

#### Scenario: Completed

- **WHEN** `tasks/get` returns `completed` with a text result
- **THEN** the session gets one report naming the server, the tool and the task id, followed by that text, and the task is `completed`

#### Scenario: Tool-level error

- **WHEN** the completed result has `isError: true`
- **THEN** the report is an error result and the task is still `completed`

#### Scenario: Protocol failure

- **WHEN** `tasks/get` returns `failed` with error code `-32603`
- **THEN** the report states the code and message and the task is `failed`

#### Scenario: Cancelled by the server

- **WHEN** `tasks/get` returns `cancelled` for a task nobody stopped locally
- **THEN** the task is `killed` and one report says the server cancelled it

### Requirement: A running task shows its remote status

While a task runs, its latest remote status and status message SHALL be shown by `tasklist` and the TUI. A change of status or status message alone SHALL NOT write a message into the session or start a turn.

#### Scenario: Status message changes

- **WHEN** a poll returns `working` with a new `statusMessage`
- **THEN** `tasklist` shows the new message and the session's history is unchanged

### Requirement: Stopping a task asks the server to cancel it

Stopping the background task SHALL end the local task at once and stop polling. Its follower SHALL then send `tasks/cancel` once, bounded to 10 seconds, and deliver a killed report that says whether the server confirmed. A result the server produces afterwards SHALL NOT be delivered. Deleting the owning session SHALL stop its tasks the same way, without a report.

#### Scenario: Stop while working

- **WHEN** the task is stopped while the server reports `working`
- **THEN** the server receives one `tasks/cancel`, the session gets one killed report and no further `tasks/get` is sent

#### Scenario: Server cannot be reached

- **WHEN** the task is stopped and `tasks/cancel` gets no answer within 10 seconds
- **THEN** the task is `killed` and the report says the server did not confirm the cancellation

#### Scenario: Stop races with completion

- **WHEN** the task completes on the server while it is being stopped
- **THEN** exactly one report is delivered

#### Scenario: Stop from a chat command

- **WHEN** a chat peer sends `/stop` while two remote tasks of the session are `working`
- **THEN** the command is answered without waiting for the server, and each task's `tasks/cancel` and killed report follow

### Requirement: Interactive runs continue and are resumed by the report

In an interactive run (the TUI, an API session, a chat turn) the acknowledgement SHALL let the turn continue and end, releasing the session. A report for an idle session SHALL start a turn on it. A report for a busy session SHALL be consumed by the run in flight after its current tool batch, or start a turn when that run releases the session.

#### Scenario: TUI session idle at completion

- **WHEN** a remote task completes while its TUI session is idle
- **THEN** the report is written, a turn starts on the session and its reply appears in the transcript

#### Scenario: API session idle at completion

- **WHEN** a remote task completes for a session created through the HTTP API and no run is in flight
- **THEN** a turn starts on the session and its messages reach the session's event stream; a prompt posted meanwhile is refused as busy, as today

#### Scenario: Session busy at completion

- **WHEN** the report is written while the session's run is executing a tool batch
- **THEN** the next model request of that run contains the complete batch followed by the report, and no second run starts

### Requirement: Non-interactive runs wait for the report

In a non-interactive run (a headless prompt, an ACP prompt, a flow step) a pending remote task SHALL hold the run open like any pending background task: the run waits for the report, continues with it and cannot return successfully while the task is pending. Only the run's own deadline bounds the wait. A report of a task that such a run created SHALL never start a turn by itself.

#### Scenario: Headless prompt

- **WHEN** a headless run's model ends its turn while a remote task it started is pending
- **THEN** the process keeps running, the model is called again when the report arrives, and the final answer reflects the result

#### Scenario: Flow step with an early struct_output

- **WHEN** a flow step emits `struct_output` while its remote task is pending
- **THEN** the step does not route until the report was consumed and the model answered after it

#### Scenario: Deadline first

- **WHEN** the run's deadline passes while the task is pending
- **THEN** the wait-timeout note lists the task with its kind `mcp`, and the run does not claim the task succeeded

#### Scenario: ACP session between prompts

- **GIVEN** an ACP prompt whose deadline passed while its remote task was pending
- **WHEN** the task completes while no prompt is in flight
- **THEN** the report is written, no run starts, and the next prompt's first model request contains the report

### Requirement: A flow step's task ends with the step

A remote task started under a flow step SHALL never start a turn by itself. When the step's run ends with the task still pending, the client SHALL send `tasks/cancel` and deliver a failed report that names the end of the step.

#### Scenario: Step times out

- **WHEN** a flow step reaches its timeout while its remote task is `working`
- **THEN** the server receives `tasks/cancel`, the step's session gets a failed report and no turn starts on it

### Requirement: A subagent's call waits for the task

A call made in a session that has a parent session SHALL NOT be acknowledged. The client SHALL follow the task inside the call and return its final result as the tool result, within the server's per-call timeout. When that timeout passes or the call is cancelled, the client SHALL send `tasks/cancel` and return the error. The task SHALL be listed and stoppable from the parent session meanwhile.

#### Scenario: Subagent receives the final result

- **WHEN** a subagent's tool call is answered with a task that completes after 20 seconds
- **THEN** the call returns the task's result after 20 seconds and the subagent's answer to its parent can use it

#### Scenario: Task outlives the call timeout

- **WHEN** the task is still `working` when the server's per-call timeout elapses
- **THEN** the call returns the timeout error and the server receives `tasks/cancel`

#### Scenario: Call cancelled

- **WHEN** the parent session's run is aborted while the subagent's call follows a task
- **THEN** the call ends with the cancellation and the server receives `tasks/cancel`

### Requirement: A chat-bound session is woken through the bridge

For a session bound to a chat peer, a report that would start a turn SHALL start it as a wake turn through the bridge's session dispatcher, so that the turn's reply is relayed to the bound peers. This SHALL hold for native chat channels and for the external relay channel.

#### Scenario: Native chat channel

- **WHEN** a remote task completes for an idle session bound to a chat thread
- **THEN** the turn runs through the session's dispatcher and its reply is posted in the thread under a line naming the server and tool

#### Scenario: External relay channel

- **WHEN** the session is bound to an `external` peer
- **THEN** the relay receives the reply as a text frame for that peer, as for any bridge-dispatched run

### Requirement: Input requests of a task are declined

When a task reports `input_required`, the client SHALL answer each outstanding `elicitation/create` request once with `action: "decline"` through `tasks/update`, show the status as `input_required` and keep polling. If an outstanding request is of another kind, the client SHALL send `tasks/cancel` and deliver a failed report saying the server asked for input this client cannot give. No person SHALL be prompted in any mode.

#### Scenario: Elicitation

- **WHEN** two consecutive polls return `input_required` with the same elicitation request key
- **THEN** one `tasks/update` declines it and the second poll sends no further `tasks/update`

#### Scenario: Other input request

- **WHEN** a poll returns `input_required` with a `sampling/createMessage` request
- **THEN** the server receives `tasks/cancel` and the session gets one failed report

### Requirement: A task the server forgot ends as failed

When `tasks/get` answers `-32602` for a followed task, the client SHALL keep polling for 5 minutes and then deliver a failed report saying the server no longer knows the task and its result cannot be retrieved. When the task's latest `ttlMs`, counted from the moment the client received the task answer, has elapsed, the report SHALL be delivered at the first such answer.

#### Scenario: Forgotten before its time to live

- **WHEN** the server answers `-32602` for a task received one minute ago with `ttlMs` of one hour, and keeps doing so
- **THEN** the failed report is delivered five minutes after the first such answer

#### Scenario: Expired

- **WHEN** the server answers `-32602` after the task's `ttlMs` has elapsed
- **THEN** the failed report is delivered at once and says the task expired

#### Scenario: Time to live changed

- **WHEN** a poll result carries a longer `ttlMs` than the task answer did, and the server answers `-32602` after the first value elapsed and before the second
- **THEN** the task is not treated as expired

#### Scenario: Known again

- **WHEN** the server answers `-32602` once and then `working`
- **THEN** the task is still followed

### Requirement: Following a task is time-limited

`mcpServers.<name>.extensions.tasks.maxFollowSeconds` SHALL bound how long one task is followed (default 86400, minimum 60; a lower value is refused at load). A task still not terminal at the limit SHALL be cancelled with `tasks/cancel` and ended with a failed report naming the limit.

#### Scenario: Limit reached

- **WHEN** a task is still `working` after `maxFollowSeconds`
- **THEN** the server receives `tasks/cancel` and the session gets a failed report naming the limit

### Requirement: A followed task survives a restart

The client SHALL store a record of each followed task before it returns the acknowledgement. The report and the record's delivered mark SHALL commit together, and the record SHALL be removed afterwards. After a restart the task SHALL be followed again and its report delivered exactly once, also when two processes share the store and when a process stops right after the report.

#### Scenario: Process restarts while a task runs

- **WHEN** the process stops while a TUI session's remote task is `working`, starts again, and the task then completes
- **THEN** the session gets one report with the result

#### Scenario: Task completed while the process was down

- **WHEN** the task completed on the server during the downtime
- **THEN** the first poll after the restart delivers the report

#### Scenario: Two processes

- **WHEN** two processes share one store and one of them follows a task
- **THEN** the other does not poll it and no second report is written

#### Scenario: Process stops right after the report

- **WHEN** the process stops after the report committed and before the record was removed
- **THEN** the next process that owns the record removes it, sends no `tasks/get` and writes no second report

### Requirement: A stored task is taken over only by a process that serves its session

A stored task whose follower stopped SHALL be taken over only by a process that serves its root session: one that starts a run under it; the long-lived process with the runtime id the record stores; the holder of the lock of a chat identity the session is bound to; or, for a record without a runtime id whose session has no chat binding, the holder of the store's follower lock. A task with a live follower SHALL NOT be taken over.

#### Scenario: Chat daemon restarts

- **WHEN** a daemon restarts and holds the chat identity of a session with a stored task
- **THEN** it follows the task again without waiting for a message in that chat

#### Scenario: Mediated daemon restarts

- **GIVEN** a daemon whose chat adapter receives messages through an orchestrator and takes no identity lock
- **WHEN** it restarts with the runtime id its stored tasks carry
- **THEN** it follows those tasks again without waiting for a message, and a report wakes the bound session through its dispatcher

#### Scenario: External relay daemon restarts

- **WHEN** a daemon that serves sessions bound to `external` peers restarts with the runtime id its stored tasks carry
- **THEN** it follows those tasks again and the relay receives the wake turn's reply

#### Scenario: Session continued later

- **WHEN** a session with a stored task is prompted again in a new process
- **THEN** that process follows the task from the start of the run

#### Scenario: Unrelated process

- **WHEN** a process that shares a MySQL store has another runtime id and serves neither the task's session nor its chat identity
- **THEN** it does not follow the task

#### Scenario: Headless one-shot process

- **WHEN** a process started for one headless prompt shares a store with pending tasks of other sessions
- **THEN** it takes over only the tasks of the session it runs

### Requirement: Sessions without a chat binding are served by the holder of the follower lock

The follower lock SHALL be a file lock in the data directory on a SQLite store and a named lock per project on a MySQL store. At most one process SHALL hold it, and never a pool process or a process started for one headless prompt. Its holder SHALL take over only records that store no runtime id and whose root session is bound to no chat peer.

#### Scenario: TUI restarted on a SQLite store

- **WHEN** the TUI is started again in a workspace whose SQLite store holds a pending task of a session that is not opened
- **THEN** the TUI, holding the follower lock, follows the task and its report resumes that session

#### Scenario: Server on a MySQL store restarts with an idle API session

- **WHEN** a server process on a MySQL store restarts while a session created through its API has a stored task and no chat binding
- **THEN** the server, holding the project's follower lock, follows the task and its report starts a turn on that session

#### Scenario: TUI next to a chat daemon

- **WHEN** a TUI holds the follower lock of a store that also holds a stored task of a session bound to a chat peer
- **THEN** the TUI does not take that task over

### Requirement: A task that cannot be followed again ends with a report

A stored task that was started under a flow step, or under credentials or job-argument headers that exist only for one run, SHALL NOT be followed after a restart: the process that next serves its session SHALL end it with one failed report that says the process restarted while the task ran and names the server and the remote task id. Any stored task whose follow limit passed with no live follower SHALL be ended the same way by any process sharing the store, without starting a turn.

#### Scenario: Flow step task after a restart

- **WHEN** a pool process restarts mid-step and the step's session is run again
- **THEN** the session gets one failed report for the earlier task and no `tasks/get` is sent for it

#### Scenario: Call that carried a job-argument header

- **WHEN** a task was created by a call that carried a header mapped from a job argument, and the process restarts
- **THEN** the session gets one failed report for the task and no `tasks/get` is sent under other headers

#### Scenario: Nobody serves the session again

- **WHEN** a stored task's follow limit passes while no process serves its session
- **THEN** the next sweep of any process sharing the store writes the failed report, removes the record and starts no turn

### Requirement: A running task does not keep a daemon busy

A running remote task SHALL NOT count as work that prevents a daemon from being reserved for a restart. A report that cannot be written because the daemon is draining SHALL leave the task stored and pending for the next process.

#### Scenario: Reserve with a task pending

- **WHEN** a daemon's only activity is a remote task in status `working`
- **THEN** the daemon reports idle and can be reserved

#### Scenario: Completion during the drain

- **WHEN** the task completes after the daemon was reserved
- **THEN** no report is written by that process and the next process delivers it

### Requirement: The stored record holds no secret

The stored record SHALL hold the server name, the remote task id, the owning and root session, the tool name, the runtime id of the storing process and the non-secret identity inputs of the call (session value, chat peer id, message author id). It SHALL hold no header value taken from the configuration, the environment or a run, and no job-argument value. Reports and error texts SHALL be redacted like a synchronous tool result.

#### Scenario: Authorization header

- **WHEN** a task is created by a call that sent an `Authorization` header
- **THEN** the stored record contains neither the header value nor the variable's value it was expanded from
