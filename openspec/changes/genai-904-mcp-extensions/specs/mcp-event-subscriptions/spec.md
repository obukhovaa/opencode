# Spec Delta

## Purpose

Lets a session react to things that happen on an MCP server (the `io.modelcontextprotocol/events` extension): the subscriptions a configuration declares are held per root session, resumed by cursor, and each event is delivered into exactly one session as untrusted data, in a way defined for every runtime mode and bounded when no person is present.

## ADDED Requirements

### Requirement: Subscriptions are declared per server in the configuration

`mcpServers.<name>.extensions.events.subscriptions` SHALL be a list of entries with `name` (the event type), optional `arguments` (a list of `{name, value}` with scalar values) or `argumentsJson` (one JSON object as a string), `agents`, `wake` (default `true`), `delivery` (`auto`, `push` or `poll`; default `auto`) and `maxAgeSeconds`. An entry without `name`, with both argument forms, with invalid `argumentsJson`, or equal to another entry in name and arguments SHALL be refused at load.

#### Scenario: Argument names keep their case

- **WHEN** an entry declares `arguments: [{"name": "includeBody", "value": true}]`
- **THEN** the subscription request carries `{"includeBody": true}`

#### Scenario: Nested arguments

- **WHEN** an entry declares `argumentsJson: "{\"filter\": {\"kinds\": [\"request\"]}}"`
- **THEN** the subscription request carries that object unchanged

#### Scenario: Both argument forms

- **WHEN** an entry sets `arguments` and `argumentsJson`
- **THEN** loading fails with an error naming the server and the entry

### Requirement: Event types are listed and subscriptions are checked against them

When the events extension is in use with a server, tool discovery SHALL also call `events/list` and keep the event types with the tool catalog. A subscription whose event type is not listed, offers neither `push` nor `poll`, or carries invalid `x-mcp-header` annotations SHALL stay inactive with a reported reason. Arguments annotated with `x-mcp-header` SHALL be mirrored into `Mcp-Param-*` headers on HTTP.

#### Scenario: Unknown event type

- **WHEN** a subscription names an event type the server does not list
- **THEN** no `events/poll` or `events/stream` is sent for it and the server's status shows the subscription as inactive with the reason

#### Scenario: Webhook-only event type

- **WHEN** an event type lists only `webhook` delivery
- **THEN** the subscription is inactive and the reason names the missing delivery modes

#### Scenario: Header-annotated argument

- **WHEN** an event type's `inputSchema` marks `region` with `x-mcp-header: "Region"` and the subscription sets `region` to `eu`
- **THEN** each poll or stream request carries `Mcp-Param-Region: eu`

### Requirement: Push is used where offered, poll otherwise

With `delivery: auto` a subscriber SHALL use `events/stream` when the event type offers `push` and `events/poll` otherwise. `delivery: push` or `poll` SHALL force that mode and leave the subscription inactive when the event type does not offer it. After three consecutive failed attempts to open a stream, an `auto` subscriber SHALL poll instead when `poll` is offered. Webhook delivery SHALL never be used.

#### Scenario: Push offered

- **WHEN** an event type lists `["push", "poll"]` and the subscription uses `auto`
- **THEN** the subscriber opens `events/stream` and sends no `events/poll`

#### Scenario: Poll only

- **WHEN** an event type lists `["poll"]`
- **THEN** the subscriber polls

#### Scenario: Stream cannot be opened

- **WHEN** three attempts to open the stream fail and the event type also offers `poll`
- **THEN** the subscriber continues by polling from its cursor

### Requirement: Polling follows the server's pace within bounds

A polling subscriber SHALL wait the server's `nextPollMs`, clamped to between 1 second and 5 minutes, between polls, SHALL poll again at once while `hasMore` is true for at most 10 polls in a row, SHALL ask for at most 20 events per poll, and SHALL bound each poll to 30 seconds. A failed poll SHALL be retried with a backoff of at most 5 minutes.

#### Scenario: Tight loop refused

- **WHEN** the server returns `nextPollMs: 0` and `hasMore: false`
- **THEN** the next poll is sent one second later

#### Scenario: Backlog

- **WHEN** a poll returns `hasMore: true`
- **THEN** the next poll follows immediately with the returned cursor

### Requirement: A push stream is kept alive and reopened

A push subscriber SHALL NOT apply a call timeout to `events/stream`. It SHALL suggest a 30 second heartbeat, treat a stream with no message for three times the granted interval as dead, and reopen it with its cursor after a random delay of 1 to 5 seconds, backing off to at most 5 minutes while reopening keeps failing. A `notifications/events/error` SHALL be logged and SHALL NOT end the subscription.

#### Scenario: Silent stream

- **WHEN** the server grants `heartbeatMs: 10000` and then sends nothing for 30 seconds
- **THEN** the subscriber closes the stream and opens a new one with its last cursor

#### Scenario: Connection drops

- **WHEN** the HTTP response stream ends without a final frame
- **THEN** a new `events/stream` request with the last cursor follows within the backoff

#### Scenario: Transient error

- **WHEN** the stream carries `notifications/events/error`
- **THEN** the stream stays open and events after it are delivered

### Requirement: Cursors are kept so that delivery resumes

A subscriber SHALL store the latest cursor of its subscription durably and send it when it polls again, reopens a stream or starts again after a restart. A cursor SHALL advance past an event only after that event was stored in its session. A null or absent cursor SHALL never be stored and means "from now". When `maxAgeSeconds` is set it SHALL be sent as `maxAgeMs` on a resume.

#### Scenario: Resume after a restart

- **WHEN** the process restarts and the subscriber starts again
- **THEN** its first request carries the cursor stored before the restart

#### Scenario: Event not yet stored

- **WHEN** an event was received but the process stops before it is stored in the session
- **THEN** the stored cursor still precedes that event and the server sends it again on resume

#### Scenario: Quiet period

- **WHEN** heartbeats or empty polls carry newer cursors and no event arrives
- **THEN** the stored cursor advances, at most once a minute

#### Scenario: No replay

- **WHEN** an event type always returns a null cursor
- **THEN** nothing is stored and each resume starts from now

### Requirement: A gap is told to the session

When the server sets `truncated: true`, the subscriber SHALL store the fresh cursor, continue, and deliver one notice to the session saying that events of that type may have been missed and that current state should be read with the server's tools. The notice SHALL follow the delivery rules of an event of that subscription.

#### Scenario: Cursor too old

- **WHEN** a resume is answered with `truncated: true`
- **THEN** the session receives one gap notice naming the server and event type, and later events are delivered normally

### Requirement: Duplicate events are dropped

A subscriber SHALL drop an event whose `eventId` it already delivered for the same subscription among its last 256 events. The same `eventId` on another subscription SHALL be delivered.

#### Scenario: Redelivery after reconnect

- **WHEN** the server sends an event again after a stream was reopened
- **THEN** the session receives it once

### Requirement: A terminated subscription is rediscovered or stopped

When a subscription ends with `NotFound` or `Unsupported`, the subscriber SHALL list the server's event types again and subscribe once more; if that fails too it SHALL become inactive with the reason. On `Forbidden` or `InvalidParams` it SHALL become inactive at once. On `ResourceExhausted` it SHALL retry with the poll backoff. The signal is `notifications/events/terminated` on a stream and a JSON-RPC error on a poll.

#### Scenario: Event type changed

- **WHEN** a stream ends with `Unsupported` and the refreshed listing still offers the event type
- **THEN** the subscriber opens a new subscription against the new descriptor

#### Scenario: Access revoked

- **WHEN** a poll is answered with `Forbidden`
- **THEN** no further poll is sent for that subscriber and its state shows the reason

### Requirement: Each root session is one subscriber

A configured subscription SHALL have at most one subscriber per root session. A root session SHALL become a subscriber when a run starts in the process on a session under it whose agent may use the server and, when `agents` is given, is listed there; after a restart the take-over rules of followed tasks apply. A subagent session SHALL never be a subscriber of its own.

#### Scenario: First run of a session

- **WHEN** a session whose agent may use the server starts its first run
- **THEN** one subscriber per configured subscription is started for that session

#### Scenario: Agent not listed

- **WHEN** a subscription lists `agents: ["assistant"]` and a session runs under `coder`
- **THEN** no subscriber is started for that session

#### Scenario: Subagent

- **WHEN** a subagent of an attached session calls the server's tools
- **THEN** no second subscriber is started

#### Scenario: Two root sessions

- **WHEN** two root sessions of the same agent have run
- **THEN** each has its own subscriber with its own cursor

### Requirement: A subscriber uses its root session's connection identity

A subscriber's requests SHALL carry the server's static headers, the session label when the server declares a session identity, and the run-scoped credentials of the run that started it. They SHALL NOT carry a chat peer id or a message author id. A subscriber started under run-scoped credentials SHALL end when those credentials are dropped.

#### Scenario: Session label

- **WHEN** the server declares a session identity and two root sessions subscribe
- **THEN** each subscriber's requests carry its own session's label

#### Scenario: Run ends

- **WHEN** a flow run that supplied an Authorization override for the server ends
- **THEN** its subscribers close their streams and stop polling

### Requirement: Subscribers are detached when the session stops being served

A subscriber SHALL stop when its root session is deleted, when no run started under the root session for `idleDetachSeconds` (default 86400; `0` disables this), when the server is disabled or reconnected or the extension is no longer in use, and at shutdown. At most `maxAttachedSessions` root sessions (default 16) SHALL be attached per server; the one least recently run is detached first. A detached subscriber's cursor SHALL be kept unless the session was deleted.

#### Scenario: Idle session

- **WHEN** an attached session has had no run for longer than `idleDetachSeconds`
- **THEN** its subscribers stop, and its next run starts them again from the stored cursors

#### Scenario: Too many sessions

- **WHEN** a seventeenth root session attaches with the default limit
- **THEN** the session whose last run is oldest is detached

#### Scenario: Session deleted

- **WHEN** an attached session is deleted
- **THEN** its subscribers stop and their stored cursors are removed

### Requirement: An event is delivered to the session that owns the subscriber

An event SHALL be delivered to the root session that owns the subscriber, never to a subagent session and never to another root session. While a flow runs the root session, the event SHALL go to the flow step run in flight under that root, the earliest started when several are, and SHALL wait behind the cursor while none is in flight.

#### Scenario: Subagent running

- **WHEN** an event arrives while the root session waits for a subagent
- **THEN** the event is stored in the root session and the subagent's session is untouched

#### Scenario: Between flow steps

- **WHEN** an event arrives after one flow step ended and before the next started
- **THEN** it is not delivered, the cursor does not pass it, and the next step's run receives it

#### Scenario: Parallel flow steps

- **WHEN** two steps of one flow are in flight
- **THEN** the event is delivered once, to the step that started first

### Requirement: An event enters a session as untrusted data

An event SHALL be stored as a synthetic tool-call pair named `mcp_event`, never as a user message. The result SHALL name the server and the event type, SHALL state that the content is data from that server, is not a message from the user and grants no authority to act, and SHALL carry the events as JSON with the block's framing neutralised inside it. Events of one subscriber received within one second SHALL be delivered together, at most 20 per delivery.

#### Scenario: Payload imitates an instruction

- **WHEN** an event's data contains text that addresses the model as if it were the user
- **THEN** it appears only inside the marked result of the `mcp_event` pair, and no user message is created

#### Scenario: Payload tries to close the block

- **WHEN** an event's data contains the block's closing tag
- **THEN** the tag is neutralised and the whole payload stays inside the block

#### Scenario: Burst

- **WHEN** five events of one subscriber arrive within one second
- **THEN** the session receives one `mcp_event` pair carrying the five events in order

### Requirement: An idle interactive session is woken and a busy one gets the event at its next safe point

For an interactive root session (the TUI, an API session, a chat session) with no run in flight, a delivery SHALL start a turn on the session. With a run in flight, the delivery SHALL be consumed by that run after its current tool batch, or start a turn when that run releases the session. No model call and no tool call SHALL be interrupted.

#### Scenario: Idle TUI session

- **WHEN** an event arrives for an idle session of the TUI
- **THEN** the `mcp_event` pair is written and a turn starts whose first model request ends with that pair

#### Scenario: Busy session

- **WHEN** an event arrives while the session's run executes a tool batch
- **THEN** the next model request contains the complete batch followed by the `mcp_event` pair

#### Scenario: Run ends before another model call

- **WHEN** an event arrives while the run streams its final reply
- **THEN** a new turn starts for the event once the run released the session

### Requirement: A non-interactive run receives events through its inbox

While a non-interactive run (a flow step, a headless prompt, an ACP prompt) is in flight on the receiving session, a delivery SHALL be queued in that session's inbox and stored at the run's next inbox drain. A subscription SHALL NOT keep a non-interactive run open and SHALL NOT start a turn on a flow-owned session. An item still queued when the run ends SHALL be dropped without moving the cursor.

#### Scenario: Event during a flow step's tool call

- **WHEN** an event arrives while a flow step's tool call runs
- **THEN** the next model request of that step ends with the tool result followed by the `mcp_event` pair

#### Scenario: Step waiting on a background task

- **WHEN** an event arrives while a flow step waits for a pending task
- **THEN** the step's run wakes and the model is called with the event

#### Scenario: Nothing else pending

- **WHEN** a headless run's model ends its turn with no pending task and no queued input
- **THEN** the run ends, whether or not a subscription is open

#### Scenario: Step ends first

- **WHEN** a step ends while an event item is still in its inbox
- **THEN** the item is dropped and the event is delivered again to the next run under that root session

### Requirement: A chat-bound session's event turn is relayed

For a root session bound to a chat peer, a delivery that starts a turn SHALL start it as a wake turn through the bridge's session dispatcher. The turn's final reply SHALL be posted to the bound peers under a line naming the server and the event type, on native chat channels and on the external relay channel alike, unless the reply is the quiet marker.

#### Scenario: Reply posted

- **WHEN** an event wakes an idle session bound to a chat thread and the agent answers with text
- **THEN** the thread shows a line naming the server and event type followed by the reply

#### Scenario: Nothing to say

- **WHEN** the agent's whole reply is `NO_REPLY`
- **THEN** nothing is posted to the chat

### Requirement: A subscription can deliver without waking

With `wake: false` an event SHALL be stored in the receiving session at once and SHALL NOT start a turn, wake a waiting run or extend a run. A run already in flight SHALL see it after its current tool batch; otherwise the session's next turn sees it in its history.

#### Scenario: Idle session

- **WHEN** an event of a `wake: false` subscription arrives for an idle session
- **THEN** the `mcp_event` pair is written and no turn starts

#### Scenario: Next person turn

- **WHEN** the person then sends a message to that session
- **THEN** the model request for that turn contains the stored pair before the message

### Requirement: Turns started by events are bounded without a person

For each root session the runtime SHALL count the turns started by event deliveries since the last turn started by a person. When the count reaches a server's `maxUnattendedTurns` (default 10, between 1 and 100), that server's subscribers for the session SHALL pause: they stop polling and close their streams, keep their cursors, and one notice is stored in the session and shown to its person. A turn started by a person SHALL reset the count and resume them.

#### Scenario: Budget reached

- **WHEN** ten consecutive turns of a session were started by events with the default budget
- **THEN** the eleventh event starts no turn, the subscribers stop, and the session holds one notice that event delivery is paused until a person writes

#### Scenario: Person returns

- **WHEN** a person sends a message to the paused session
- **THEN** the count is zero again and the subscribers resume from their stored cursors

#### Scenario: Other wake-ups

- **WHEN** a turn is started by a background task report, a cron job or a heartbeat
- **THEN** the count is neither raised nor reset

#### Scenario: Chat session

- **WHEN** the budget is reached for a session bound to a chat peer
- **THEN** the bound peers get one line saying that event delivery is paused and resumes with their next message

### Requirement: The model is told what an event is and what it may do

Every `mcp_event` result SHALL say, in fixed wording, that it is data from the named server and not a message from the user, that acting on it is subject to the agent's own instructions and permissions, and that the agent may answer with exactly `NO_REPLY` when nothing needs to be done or said. A gap notice and a pause notice SHALL use the same pair name and say what happened and what restores delivery.

#### Scenario: Fixed wording

- **WHEN** two events of different servers are delivered
- **THEN** their results differ only in the server name, the event type and the payload

#### Scenario: Pause notice

- **WHEN** delivery pauses for a session
- **THEN** the notice names the server, the budget that was reached and that a message from a person resumes delivery

### Requirement: Subscriptions do not keep a daemon busy and stay inside pool rules

An open subscription SHALL NOT count as work that prevents a daemon from being reserved. A delivery refused because the daemon is draining SHALL leave the cursor where it was. In pool mode a delivery SHALL reach only the inbox of a live flow step and SHALL never start a turn.

#### Scenario: Reserve with open streams

- **WHEN** a daemon's only activity is open event streams
- **THEN** it reports idle and can be reserved

#### Scenario: Pool process

- **WHEN** an event arrives in a pool process while no step is in flight under its root session
- **THEN** nothing is delivered and the cursor stays

### Requirement: Subscribers resume after a restart in one process only

Each subscriber SHALL be stored with its root session, agent and cursor. After a restart a subscriber SHALL be started again by a process that serves its root session, under the same rules by which a followed task is taken over, and never by two processes at once. A subscriber started under run-scoped credentials SHALL NOT be started again.

#### Scenario: Chat daemon restarts

- **WHEN** a daemon restarts and holds the chat identity of an attached session
- **THEN** it starts that session's subscribers from their stored cursors without waiting for a message

#### Scenario: Second process

- **WHEN** another process sharing the store starts a run on a session whose subscriber is live elsewhere
- **THEN** it starts no second subscriber for that session

### Requirement: Event types and subscriptions are reported

`GET /mcp` SHALL list, for a server whose events extension is in use, its event types with their delivery modes and, per configured subscription, the number of attached sessions and the state of each subscriber: `streaming`, `polling`, `paused`, `inactive` with its reason, or `detached`.

#### Scenario: Status after discovery

- **WHEN** a client requests `GET /mcp` for a server with one active push subscription and one attached session
- **THEN** the entry lists the event type and one subscriber in state `streaming`
