# Spec Delta

## Purpose

Lets a session react to things that happen on an MCP server (the `io.modelcontextprotocol/events` extension): the subscriptions a configuration declares are held per connection identity, resumed by cursor where the server allows it, and each event is delivered into exactly one session as untrusted data, in a way defined for every runtime mode and bounded when no person is present.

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

When the events extension is in use with a server, tool discovery SHALL also call `events/list`, following its pagination for at most 20 pages and 1000 event types, and keep the event types with the tool catalog. A subscription whose event type is not listed, offers neither `push` nor `poll`, or carries invalid `x-mcp-header` annotations SHALL stay inactive with a reported reason. Arguments annotated with `x-mcp-header` SHALL be mirrored into `Mcp-Param-*` headers on HTTP.

#### Scenario: Unknown event type

- **WHEN** a subscription names an event type the server does not list
- **THEN** no `events/poll` or `events/stream` is sent for it and the server's status shows the subscription as inactive with the reason

#### Scenario: Event type on a later page

- **WHEN** the first `events/list` page carries a `nextCursor` and the subscribed event type is on the second page
- **THEN** the second page is fetched and the subscription is active

#### Scenario: Webhook-only event type

- **WHEN** an event type lists only `webhook` delivery
- **THEN** the subscription is inactive and the reason names the missing delivery modes

#### Scenario: Header-annotated argument

- **WHEN** an event type's `inputSchema` marks `region` with `x-mcp-header: "Region"` and the subscription sets `region` to `eu`
- **THEN** each poll or stream request carries `Mcp-Param-Region: eu`

#### Scenario: Header mismatch

- **WHEN** a poll or a stream open is answered with `-32020`
- **THEN** the client calls `events/list` again and retries once with the headers the current `inputSchema` calls for

### Requirement: Push is used where offered, poll otherwise

With `delivery: auto` a subscriber SHALL use `events/stream` when the event type offers `push` and `events/poll` otherwise. `delivery: push` or `poll` SHALL force that mode and leave the subscription inactive when the event type does not offer it. An `auto` subscriber SHALL poll instead, when `poll` is offered, after three consecutive failed attempts to open a stream, and at once when the open is answered with `Unsupported` for the delivery mode. Webhook delivery SHALL never be used.

#### Scenario: Push offered

- **WHEN** an event type lists `["push", "poll"]` and the subscription uses `auto`
- **THEN** the subscriber opens `events/stream` and sends no `events/poll`

#### Scenario: Poll only

- **WHEN** an event type lists `["poll"]`
- **THEN** the subscriber polls

#### Scenario: Stream cannot be opened

- **WHEN** three attempts to open the stream fail and the event type also offers `poll`
- **THEN** the subscriber continues by polling from its cursor

#### Scenario: Push refused

- **WHEN** the first `events/stream` is answered with `Unsupported` naming the delivery mode and the event type also offers `poll`
- **THEN** the subscriber polls from its cursor without a second attempt to open a stream

### Requirement: Polling follows the server's pace within bounds

A polling subscriber SHALL wait the server's `nextPollMs`, clamped to between 1 second and 1 hour, between polls, SHALL poll again at once while `hasMore` is true for at most 10 polls in a row, SHALL ask for at most 20 events per poll, and SHALL bound each poll to 30 seconds. A failed or rate-limited poll SHALL be retried with a backoff of at most 5 minutes.

#### Scenario: Tight loop refused

- **WHEN** the server returns `nextPollMs: 0` and `hasMore: false`
- **THEN** the next poll is sent one second later

#### Scenario: Slow pace kept

- **WHEN** the server returns `nextPollMs: 900000`
- **THEN** the next poll is sent fifteen minutes later, not sooner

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

A subscriber SHALL store the latest cursor of its subscription durably and send it when it polls again, reopens a stream or starts again after a restart. The first cursor a subscription receives SHALL be stored at once. After that a cursor SHALL advance past an event only once that event was stored in its session. A null or absent cursor SHALL never be stored and means "from now". When `maxAgeSeconds` is set it SHALL be sent as `maxAgeMs` on a resume.

#### Scenario: Resume after a restart

- **WHEN** the process restarts and the subscriber starts again
- **THEN** its first request carries the cursor stored before the restart

#### Scenario: Restart before the first event

- **WHEN** a subscriber received its first cursor, the process stopped before any event arrived, and an event was emitted during the downtime
- **THEN** the subscriber resumes from that first cursor and the event is delivered

#### Scenario: Event not yet stored

- **WHEN** an event of a type that returns cursors was received but the process stops before it is stored in the session
- **THEN** the stored cursor still precedes that event and the server sends it again on resume

#### Scenario: Quiet period

- **WHEN** heartbeats or empty polls carry newer cursors and no event arrives
- **THEN** the stored cursor advances, at most once a minute

#### Scenario: No replay

- **WHEN** an event type always returns a null cursor
- **THEN** nothing is stored and each resume starts from now

### Requirement: A delivery that cannot be stored stops a replayable subscription

When a delivery of a subscription whose event type returns cursors cannot be stored — no flow step in flight, a full event lane, a draining daemon, a paused budget, an agent that does not qualify — the subscriber SHALL hold at most that one delivery, close its stream or suspend polling, and resume from the stored cursor when a target appears or after a backoff of at most 5 minutes. Events SHALL be delivered in the order received.

#### Scenario: Between flow steps on a push stream

- **WHEN** an event arrives on a push stream after one flow step ended and before the next started
- **THEN** the stream is closed, the cursor does not pass the event, and when the next step starts the stream is reopened from the stored cursor and that step's run receives the event once

#### Scenario: Event lane full, then drained

- **WHEN** a delivery is refused because the session's event lane is full, and the run then drains the lane
- **THEN** the subscriber resumes and the refused delivery is stored after the ones that were queued before it

#### Scenario: Refused while draining

- **WHEN** a delivery is refused because the daemon is draining, and another process then serves the session
- **THEN** that process resumes from the stored cursor and delivers the event

### Requirement: Events of a type without cursors are held within a bound

For an event type that returns null cursors, events received and not yet stored SHALL be held in memory, at most 64 per subscriber, and the oldest SHALL be dropped when more arrive. Whenever events were dropped, or the subscription was reopened or resumed after a pause, a restart or a lost connection, the subscriber SHALL deliver one gap notice made by the client, because the server cannot report such a gap.

#### Scenario: Target appears later

- **WHEN** three events of a type without cursors arrive while no flow step is in flight under the root, and a step then starts
- **THEN** that step's run receives the three events in order

#### Scenario: Too many held

- **WHEN** a sixty-fifth event arrives while sixty-four are held
- **THEN** the oldest is dropped and the next delivery is preceded by one gap notice

#### Scenario: Stream reopened

- **WHEN** the stream of a type without cursors is closed for a budget pause and opened again
- **THEN** the session receives one gap notice saying that events of that type may have been missed

#### Scenario: Process restarts

- **WHEN** the process restarts while events of a type without cursors were held
- **THEN** those events are not delivered and the session receives one gap notice when the subscriber starts again

### Requirement: A gap is told to the session

When the server sets `truncated: true`, the subscriber SHALL store the fresh cursor, continue, and deliver one notice to the session saying that events of that type may have been missed and that current state should be read with the server's tools. The notice SHALL follow the delivery rules of an event of that subscription.

#### Scenario: Cursor too old

- **WHEN** a resume is answered with `truncated: true`
- **THEN** the session receives one gap notice naming the server and event type, and later events are delivered normally

### Requirement: Duplicate events are dropped

A subscriber SHALL drop an event whose `eventId` is among the last 256 events it stored in a session for the same subscription. An `eventId` SHALL count only once its event was stored, so an event that was received and refused is not dropped when it arrives again. The same `eventId` on another subscription SHALL be delivered.

#### Scenario: Redelivery after reconnect

- **WHEN** the server sends an event again after a stream was reopened
- **THEN** the session receives it once

#### Scenario: Refused, then sent again

- **WHEN** an event was refused because no target existed and the server sends it again after the subscriber resumed
- **THEN** it is delivered

### Requirement: A terminated subscription is rediscovered or stopped

When a subscription ends with `NotFound` or `Unsupported`, the subscriber SHALL list the server's event types again and subscribe once more; if that fails too it SHALL become inactive. On `ResourceExhausted`, `-32603`, HTTP 429 or HTTP 5xx it SHALL retry with the poll backoff. On any other code it SHALL become inactive at once, with the code and message. The signal is `notifications/events/terminated` on a stream and an error answer on a poll or a stream open.

#### Scenario: Event type changed

- **WHEN** a stream ends with `Unsupported` and the refreshed listing still offers the event type
- **THEN** the subscriber opens a new subscription against the new descriptor

#### Scenario: Access revoked

- **WHEN** a poll is answered with `Forbidden`
- **THEN** no further poll is sent for that subscriber and its state shows the reason

#### Scenario: Unknown code

- **WHEN** a stream carries `notifications/events/terminated` with code `-32099`
- **THEN** the subscriber becomes inactive and its state shows that code and the server's message

#### Scenario: Extension withdrawn

- **WHEN** a poll is answered with `-32021`, or with status 404 on a 2026-07-28 HTTP connection
- **THEN** the subscriber becomes inactive as not offered and no further poll is sent

### Requirement: A subscriber belongs to one connection identity

A configured subscription SHALL have one subscriber per connection identity. On a server with a session identity each root session has its own identity, subscriber and cursor. On a server without one, sessions whose subscriber requests carry the same headers SHALL share one subscriber and cursor, and each of its events SHALL go to one receiving session: the attached root session a person used last.

#### Scenario: Two root sessions with a label

- **WHEN** two root sessions of the same agent have run against a server that declares a session identity
- **THEN** each has its own subscriber with its own cursor

#### Scenario: Two root sessions without a label

- **WHEN** two root sessions have run against a server without a session identity and an event is emitted
- **THEN** one stream or poll loop serves both, and the event is delivered once, to the session a person used last

#### Scenario: Receiving session changes

- **WHEN** a person then sends a message to the other of the two sessions
- **THEN** later events go to that session, from the same cursor

#### Scenario: Subscriptions without a session identity

- **WHEN** an `http` server entry declares subscriptions and no `sessionIdentity`
- **THEN** the configuration loads and a warning says that the server's events reach one session per connection identity

### Requirement: A root session attaches when its own agent may use the server

A root session SHALL attach to a subscription when a run starts on that session itself — or, under a flow, on a step session of that root — whose agent has at least one tool of the server in its toolset and, when `agents` is given, is listed there. A subscription to a server that offers no tools SHALL need `agents`. A run on a subagent session SHALL never attach and SHALL never be a subscriber of its own.

#### Scenario: First run of a session

- **WHEN** a session whose agent may use the server starts its first run
- **THEN** the session is attached to each configured subscription

#### Scenario: Agent not listed

- **WHEN** a subscription lists `agents: ["assistant"]` and a session runs under `coder`
- **THEN** that session is not attached

#### Scenario: Subagent

- **WHEN** a root session's agent has no tool of the server and its subagent, whose agent has, calls the server's tools
- **THEN** the root session is not attached and no subscriber is started

#### Scenario: Server without tools

- **WHEN** a server offers events and no tools, and a subscription gives no `agents`
- **THEN** the subscription is inactive and its reason says that `agents` is needed

### Requirement: Eligibility is checked again at delivery

Before a delivery the client SHALL check the agent of the session that would receive it: the root session's current agent, or under a flow the agent of the receiving step. While that agent does not qualify, the delivery SHALL wait as one that cannot be stored does, no turn SHALL start, and the subscriber's state SHALL report the reason.

#### Scenario: Agent switched in a chat

- **WHEN** a chat session attached under `assistant` is switched to an agent that has no tool of the server, and an event arrives
- **THEN** no turn starts, the event waits, and the subscriber's state names the agent as the reason

#### Scenario: Switched back

- **WHEN** the session is switched back to `assistant` and a run starts on it
- **THEN** the waiting event is delivered

### Requirement: A subscriber's requests carry the identity of the run that attached it

A subscriber's requests SHALL carry the server's static headers, the session label when the server declares a session identity, and the run-scoped credentials and job-argument headers of the run that attached it. They SHALL NOT carry a chat peer id or a message author id. A subscriber attached under run-scoped credentials or job-argument headers SHALL end when that run ends.

#### Scenario: Session label

- **WHEN** the server declares a session identity and two root sessions subscribe
- **THEN** each subscriber's requests carry its own session's label

#### Scenario: Run ends

- **WHEN** a flow run that supplied an Authorization override for the server ends
- **THEN** its subscribers close their streams and stop polling

#### Scenario: Job-argument header

- **WHEN** a session attaches in a turn whose job arguments map to a header of the server
- **THEN** the subscriber's requests carry that header, and the subscriber ends with that run

### Requirement: Sessions are detached when they stop being served

A root session SHALL detach when it is deleted, when it loses its last chat binding, when no person started a run under it for `idleDetachSeconds` (default 86400; `0` disables this), when the server is disabled or the extension is no longer in use, and at shutdown. At most `maxAttachedSessions` root sessions (default 16) SHALL be attached per server; the one a person used least recently is detached first. A subscriber SHALL stop when no session is attached to it.

#### Scenario: Idle session

- **WHEN** no person started a run under an attached session for longer than `idleDetachSeconds`
- **THEN** its subscribers stop, and its next run starts them again from the stored cursors

#### Scenario: Turns that events started do not count

- **WHEN** an attached session's only runs for `idleDetachSeconds` were started by events
- **THEN** the session is detached

#### Scenario: Too many sessions

- **WHEN** a seventeenth root session attaches with the default limit
- **THEN** the session a person used least recently is detached

#### Scenario: Session deleted

- **WHEN** an attached session is deleted
- **THEN** its subscribers stop and their stored cursors are removed

#### Scenario: Chat reset

- **WHEN** a chat peer sends `/reset` or `/new` in a conversation whose session is attached
- **THEN** the old session's subscribers stop and start no further run on it, and the fresh session attaches at its first run, on a labelled server under a label of its own

#### Scenario: Binding moved

- **WHEN** a chat peer moves its binding to another session with `/session`
- **THEN** the session that lost its last binding is detached and keeps its stored cursor

### Requirement: An event is delivered to one root session or to a flow step under it

An event SHALL be delivered to the receiving root session of its subscriber, never to a subagent session and never to another root session. While a flow run is active on that root, the event SHALL go instead to the inbox of the earliest-started step run in flight under it whose agent qualifies, and SHALL wait while there is none. This SHALL hold for a root that is also bound to a chat peer.

#### Scenario: Subagent running

- **WHEN** an event arrives while the root session waits for a subagent
- **THEN** the event is stored in the root session and the subagent's session is untouched

#### Scenario: Between flow steps

- **WHEN** an event arrives after one flow step ended and before the next started
- **THEN** it is not delivered, the cursor does not pass it, and the next step's run receives it

#### Scenario: Parallel flow steps

- **WHEN** two steps of one flow are in flight and both agents qualify
- **THEN** the event is delivered once, to the step that started first

#### Scenario: First step's agent does not qualify

- **WHEN** two steps are in flight and only the later-started one runs an agent that may use the server
- **THEN** the event is delivered to that step

#### Scenario: Chat conversation with a flow in progress

- **WHEN** an event arrives for a chat-bound root while a flow run is active on it
- **THEN** no wake turn starts: the event goes to the flow step in flight or waits, and the chat rule applies again once the flow run ended

### Requirement: A flow-owned subscriber lives only inside its flow run

A subscriber attached by a flow step's run SHALL be stored as flow-owned. It SHALL be started only by a step run of that flow, never because a process holds a lock or a matching runtime id. It SHALL deliver only to step inboxes, never start a turn, and SHALL be detached when the flow run ends.

#### Scenario: Finished flow after a restart

- **WHEN** a long-lived process restarts and holds the follower lock of a store with the stored subscriber of a flow that has ended
- **THEN** it starts no subscriber for that root and no turn on any of the flow's sessions

#### Scenario: Flow run ends

- **WHEN** a flow run with an open event stream ends
- **THEN** the stream is closed and the subscriber is detached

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

### Requirement: Event data keeps its values

The `data` of an event SHALL reach the model with the JSON values the server sent, whether the event came by poll or by push over HTTP: no number SHALL be rounded or rewritten in another notation.

#### Scenario: Large integer

- **WHEN** an event whose data holds the integer 9007199254740993 is delivered once by `events/poll` and once by `events/stream` over HTTP
- **THEN** the two `mcp_event` results carry the same JSON for it, with that integer unchanged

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

While a non-interactive run (a flow step, a headless prompt, an ACP prompt) is in flight on the receiving session, a delivery SHALL be queued in the event lane of that session's inbox and stored at the run's next drain: at its start, after tool results, or when a wait wakes. A subscription SHALL NOT keep such a run open and SHALL NOT start a turn on a flow-owned session or in an ACP process.

#### Scenario: Event during a flow step's tool call

- **WHEN** an event arrives while a flow step's tool call runs
- **THEN** the next model request of that step ends with the tool result followed by the `mcp_event` pair

#### Scenario: Step waiting on a background task

- **WHEN** an event arrives while a flow step waits for a pending task
- **THEN** the step's run wakes and the model is called with the event

#### Scenario: Nothing else pending

- **WHEN** a headless run's model ends its turn with no pending task and no queued reviewer input, while an event item is queued
- **THEN** the run ends with the answer it gave, and the event is offered to the next run under that root session

#### Scenario: Step ends first

- **WHEN** a step ends while an event item is still in its inbox
- **THEN** the item goes back to its subscriber and the event is offered to the next run under that root session

#### Scenario: ACP session between prompts

- **WHEN** an event arrives for a session of an ACP process while no prompt is in flight
- **THEN** no run starts, and the next prompt's first model request contains the `mcp_event` pair

### Requirement: A chat-bound session's event turn is relayed

For a root session bound to a chat peer, a delivery that starts a turn SHALL start it as a wake turn through the bridge's session dispatcher. The turn's final reply SHALL be posted to the bound peers under a line naming the server and the event type, on native chat channels and on the external relay channel alike, unless the reply is the quiet marker.

#### Scenario: Reply posted

- **WHEN** an event wakes an idle session bound to a chat thread and the agent answers with text
- **THEN** the thread shows a line naming the server and event type followed by the reply

#### Scenario: Nothing to say

- **WHEN** the agent's whole reply is `NO_REPLY`
- **THEN** nothing is posted to the chat

### Requirement: A subscription can deliver without waking

With `wake: false` an event SHALL NOT start a turn, wake a waiting run or add a model call to a run, and nothing SHALL be written to an idle session for it. Such events SHALL be held, the 20 latest per subscription, and stored as one delivery by the next run of the receiving session, at its start or after a tool batch, together with the number of older events that were left out.

#### Scenario: Idle session

- **WHEN** an event of a `wake: false` subscription arrives for an idle session
- **THEN** no message is written to the session and no turn starts

#### Scenario: Next person turn

- **WHEN** the person then sends a message to that session
- **THEN** the first model request of that turn contains one `mcp_event` pair with the held event

#### Scenario: A thousand changes while idle

- **WHEN** a thousand events of a `wake: false` subscription arrive while the session is idle and a run then starts
- **THEN** that run's first model request holds one `mcp_event` pair with the 20 latest events and the statement that 980 earlier ones were left out

#### Scenario: Run in flight

- **WHEN** an event of a `wake: false` subscription arrives while a run executes a tool batch
- **THEN** the next model request contains the complete batch followed by the pair

#### Scenario: Flow step about to finish

- **WHEN** an event of a `wake: false` subscription arrives while a flow step's model gives its final answer after an accepted `struct_output`
- **THEN** nothing is stored for it in that run, the `struct_output` stays accepted and the step routes

### Requirement: Turns started by events are bounded without a person

For each root session and server the runtime SHALL count the turns that server's event deliveries started, in a window of `unattendedWindowSeconds` (default 3600) that opens with the first of them. When the count reaches `maxUnattendedTurns` (default 10; `0` means no limit), that server's subscribers for the session SHALL pause, keeping their cursors, and one notice is stored. Delivery SHALL resume when the window has passed, and at once when a person starts a turn.

#### Scenario: Budget reached

- **WHEN** ten turns of a session were started by events within an hour, with the defaults
- **THEN** the eleventh event starts no turn, the subscribers stop, and the session holds one notice that event delivery is paused

#### Scenario: Window passes

- **WHEN** an hour has passed since the first counted turn and no person wrote
- **THEN** the subscribers resume by themselves from their stored cursors and the count starts again

#### Scenario: Person returns

- **WHEN** a person sends a message to the paused session
- **THEN** the count is zero again and the subscribers resume from their stored cursors

#### Scenario: Other wake-ups

- **WHEN** a turn is started by a background task report, a cron job or a heartbeat
- **THEN** the count is neither raised nor reset

#### Scenario: No limit

- **WHEN** a server entry sets `maxUnattendedTurns: 0`
- **THEN** event deliveries of that server never pause for the budget

#### Scenario: Restart

- **WHEN** the process restarts while a session's count is at eight
- **THEN** the count is still eight afterwards

### Requirement: A pause is seen by others only as absence

While delivery is paused for a session the client SHALL hold no stream and send no poll for that session's subscribers, and SHALL send the server nothing else about the pause. The pause notice SHALL name the server, the limit that was reached and when delivery resumes, and SHALL be posted once to the bound peers of a chat session.

#### Scenario: Pause notice

- **WHEN** delivery pauses for a session
- **THEN** the notice names the server, the limit, the time at which delivery resumes by itself, and that a message from a person resumes it at once

#### Scenario: Chat session

- **WHEN** the budget is reached for a session bound to a chat peer
- **THEN** the bound peers get one line saying that event delivery is paused and when it resumes

#### Scenario: Server watching the subscription

- **WHEN** delivery pauses for a session that held an open `events/stream`
- **THEN** the server sees that stream closed and receives no other request about the pause

### Requirement: The model is told what an event is and what it may do

Every `mcp_event` result SHALL say, in fixed wording, that it is data from the named server and not a message from the user, that acting on it is subject to the agent's own instructions and permissions, and that text the agent writes goes to its own session and not to the server, which is answered only through the server's tools. A gap notice and a pause notice SHALL use the same pair name and say what happened and what restores delivery.

#### Scenario: Fixed wording

- **WHEN** two events of different servers are delivered on the same path
- **THEN** their results differ only in the server name, the event type and the payload

#### Scenario: Where an answer goes

- **WHEN** an event that asks for an answer is delivered
- **THEN** its result says that written text stays in this session and that the source is answered by calling the server's tools

### Requirement: The quiet marker is offered only where a turn may have nothing to say

A delivery written directly into a session SHALL add that work already under way must still be answered and that the agent may answer with exactly `NO_REPLY` when the data alone started the turn and nothing needs to be done or said. A delivery drained from the inbox of a non-interactive run SHALL NOT mention `NO_REPLY`: it SHALL say that the task continues and that the final answer must still answer the original request.

#### Scenario: Idle session woken

- **WHEN** an event starts a turn on an idle interactive session
- **THEN** its result offers `NO_REPLY`

#### Scenario: Headless run

- **WHEN** an event is drained during a headless prompt's tool call
- **THEN** its result does not contain `NO_REPLY`, and the text the process prints at the end is the answer to the prompt

#### Scenario: Flow step with text output

- **WHEN** an event is drained during a flow step whose output is its final text
- **THEN** the step's output is its answer to the step's task

### Requirement: Subscriptions do not keep a daemon busy and stay inside pool rules

An open subscription SHALL NOT count as work that prevents a daemon from being reserved. A delivery refused because the daemon is draining SHALL leave the cursor where it was. In pool mode a delivery SHALL reach only the inbox of a live flow step and SHALL never start a turn.

#### Scenario: Reserve with open streams

- **WHEN** a daemon's only activity is open event streams
- **THEN** it reports idle and can be reserved

#### Scenario: Pool process

- **WHEN** an event arrives in a pool process while no step is in flight under its root session
- **THEN** nothing is delivered and the cursor stays

### Requirement: Subscribers resume after a restart in one process only

Each subscriber that can be started again SHALL be stored with its receiving root session, agent and cursor. After a restart it SHALL be started by a process that serves that root session, under the rules by which a followed task is taken over, and never by two processes at once. A subscriber attached under run-scoped credentials or job-argument headers SHALL NOT be stored or started again.

#### Scenario: Chat daemon restarts

- **WHEN** a daemon restarts and holds the chat identity of an attached session
- **THEN** it starts that session's subscribers from their stored cursors without waiting for a message

#### Scenario: Mediated daemon restarts

- **WHEN** a daemon whose chat adapter takes no identity lock restarts with the runtime id its stored subscribers carry
- **THEN** it starts those subscribers again without waiting for a message

#### Scenario: External relay daemon restarts

- **WHEN** a daemon that serves sessions bound to `external` peers restarts with the runtime id its stored subscribers carry
- **THEN** it starts those subscribers again, and an event's wake turn reply reaches the relay

#### Scenario: Server on a MySQL store restarts with an idle API session

- **WHEN** a server process on a MySQL store restarts while an attached session created through its API is idle and has no chat binding
- **THEN** the server, holding the project's follower lock, starts that session's subscribers from their stored cursors

#### Scenario: Second process

- **WHEN** another process sharing the store starts a run on a session whose subscriber is live elsewhere
- **THEN** it starts no second subscriber for that session

### Requirement: Event types and subscriptions are reported

`GET /mcp` SHALL list, for a server whose events extension is in use, its event types with their delivery modes and, per configured subscription, the number of attached sessions and the state of each subscriber: `streaming`, `polling`, `paused`, `waiting` with what it waits for, `inactive` with its reason, or `detached`.

#### Scenario: Status after discovery

- **WHEN** a client requests `GET /mcp` for a server with one active push subscription and one attached session
- **THEN** the entry lists the event type and one subscriber in state `streaming`

#### Scenario: Delivery held back

- **WHEN** a subscriber holds a delivery because no flow step is in flight under its root
- **THEN** its state is `waiting` and names that reason
