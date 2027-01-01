# Spec Delta

## Purpose

Lets a process react to things that happen on an MCP server (the `io.modelcontextprotocol/events` extension): each subscription a configuration declares is held once per process, only where an agent can use the server, resumed by cursor where the server allows it and tried again while the server refuses it; and each event is delivered into exactly one session — the one the event names, the one its conversation was routed to before, or a default that depends on how the process runs — as untrusted data, in a way defined for every runtime mode.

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

### Requirement: Declaring a subscription is the opt-in

The events extension SHALL be in use with a server only when its entry declares at least one subscription and does not set `extensions.events.enabled` to `false`. No other setting SHALL be needed, and no global switch SHALL subscribe a server to anything. An entry without a subscription SHALL send no `events/*` request, whatever the server advertises.

#### Scenario: Server offers events, entry declares none

- **WHEN** a server advertises the events extension and its entry has no `subscriptions`
- **THEN** no `events/list`, `events/poll` or `events/stream` is sent and the status reports `events` as `off` because no subscription is declared

#### Scenario: Subscription declared

- **WHEN** an entry declares one subscription and sets nothing else under `extensions.events`
- **THEN** the event types are listed and the subscription is opened

#### Scenario: Declared but switched off

- **WHEN** an entry declares subscriptions and sets `extensions.events.enabled: false`
- **THEN** no `events/*` request is sent and the status reports `events` as `off` for that server

### Requirement: A subscription says how its events are routed

A subscription entry SHALL accept `sessionField` and `groupField`, each the name of a top-level member of an event's `data`, `unrouted` (`auto`, `dedicated` or `recent`, matched exactly; default `auto`) and `dedicatedAgent`. The names SHALL keep their letter case through configuration loading. An unknown `unrouted` value, an empty field name, and a `dedicatedAgent` that `agents` does not list when both are given SHALL be refused at load.

#### Scenario: Field names keep their case

- **WHEN** an entry declares `sessionField: "sessionRef"` and `groupField: "threadId"`
- **THEN** events are routed by the members `sessionRef` and `threadId` of their `data`

#### Scenario: Unknown target

- **WHEN** an entry declares `unrouted: "newest"`
- **THEN** loading fails with an error naming the server, the entry and the accepted values

#### Scenario: Session field without a session identity

- **WHEN** an entry declares `sessionField` on a server that has no `sessionIdentity`
- **THEN** the configuration loads and a warning says that no event of that subscription can name a session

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

### Requirement: A failed event type listing leaves the server's tools in place

An `events/list` that fails — a JSON-RPC error answer, whatever the HTTP status, a result that cannot be read, or no answer within the discovery's bound — SHALL NOT fail the discovery: the server's tools SHALL stay available and its status `connected`. The status SHALL report `events` as `listing failed` with the error's code and message. No subscriber SHALL be started until a later discovery lists the event types, and one that already runs SHALL NOT be stopped.

#### Scenario: Listing refused

- **WHEN** a server that advertises the events extension lists its tools and answers `events/list` with HTTP 200 and the JSON-RPC error `-32024`, for an entry that declares a subscription
- **THEN** the server's tools are available and its status is `connected`, the status reports `events` as `listing failed` with that code and the server's message and the subscription as `waiting` with the same reason, and no `events/poll` or `events/stream` is sent

#### Scenario: Listing read at the next discovery

- **WHEN** a server whose `events/list` was refused is reconnected and now answers it with its event types
- **THEN** the status reports `events` as `on` and the subscription is opened

#### Scenario: Listing fails while a subscriber runs

- **WHEN** a later discovery of a server with an open event stream gets an error for `events/list`
- **THEN** the stream stays open, its events are delivered, and the status reports `events` as `listing failed`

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

A stored subscriber SHALL keep the latest cursor of its subscription durably and send it when it polls again, reopens a stream or starts again after a restart. The first cursor a subscription receives SHALL be stored at once. After that the stored cursor SHALL never pass an event that is not yet stored in a session. A null or absent cursor SHALL never be stored and means "from now". When `maxAgeSeconds` is set it SHALL be sent as `maxAgeMs` on a resume.

#### Scenario: Resume after a restart

- **WHEN** the process restarts and the subscriber starts again
- **THEN** its first request carries the cursor stored before the restart

#### Scenario: Restart before the first event

- **WHEN** a subscriber received its first cursor, the process stopped before any event arrived, and an event was emitted during the downtime
- **THEN** the subscriber resumes from that first cursor and the event is delivered

#### Scenario: Event not yet stored

- **WHEN** an event of a type that returns cursors was received but the process stops before it is stored in the session
- **THEN** the stored cursor still precedes that event and the server sends it again on resume

#### Scenario: Stored out of order

- **WHEN** an event for one session is held, a later event for another session is stored, and the process then restarts
- **THEN** the subscriber resumes from a cursor before the held event, the held event is delivered, and the later event is not stored a second time

#### Scenario: Quiet period

- **WHEN** heartbeats or empty polls carry newer cursors and no event arrives
- **THEN** the stored cursor advances, at most once a minute

#### Scenario: No replay

- **WHEN** an event type always returns a null cursor
- **THEN** nothing is stored and each resume starts from now

### Requirement: A delivery that cannot be stored waits for its target

When a delivery cannot be stored — no flow step in flight, a full event lane, no session that qualifies — it SHALL be held for its target, later deliveries for that target SHALL wait behind it, and deliveries for other targets SHALL go on. A subscriber of a type that returns cursors SHALL hold at most 16 deliveries; one more SHALL close its stream or suspend polling until a held one is stored or a backoff of at most 5 minutes passed. A draining daemon SHALL stop the whole subscriber.

#### Scenario: Between flow steps on a push stream

- **WHEN** an event arrives on a push stream after one flow step ended and before the next started
- **THEN** the event is held, the stored cursor does not pass it, and the next step's run receives it once

#### Scenario: Other sessions go on

- **WHEN** a delivery for one session is held because a flow run on it has no step in flight, and an event for another session arrives
- **THEN** the second event is stored in its session at once and the first stays held

#### Scenario: Order for one target

- **WHEN** two deliveries for the same session are held and the session can then take them
- **THEN** they are stored in the order in which they were received

#### Scenario: Event lane full, then drained

- **WHEN** a delivery is refused because the session's event lane is full, and the run then drains the lane
- **THEN** the held delivery is stored after the ones that were queued before it

#### Scenario: Too many held

- **WHEN** a seventeenth delivery cannot be stored while sixteen are held
- **THEN** the subscriber closes its stream or stops polling, and resumes from the stored cursor once a held delivery was stored, without storing any event twice

#### Scenario: Refused while draining

- **WHEN** a delivery is refused because the daemon is draining, and the next process of that scope then starts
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

- **WHEN** the stream of a type without cursors was closed by a pause and is opened again
- **THEN** one gap notice says that events of that type may have been missed

#### Scenario: Process restarts

- **WHEN** the process restarts while events of a type without cursors were held
- **THEN** those events are not delivered and one gap notice is delivered when the subscriber starts again

### Requirement: A gap is told to a session

When the server sets `truncated: true`, the subscriber SHALL store the fresh cursor, continue, and deliver one gap notice saying that events of that type may have been missed and that current state should be read with the server's tools. A gap may concern any session, so a gap notice SHALL be routed as an event of its subscription that names no session and no group, and SHALL follow the delivery rules of such an event.

#### Scenario: Cursor too old

- **WHEN** a resume is answered with `truncated: true`
- **THEN** one gap notice naming the server and event type is delivered to the default target, and later events are delivered normally

#### Scenario: Gap in a process that keeps dedicated sessions

- **WHEN** a gap is reported to a subscriber whose default target is `dedicated`
- **THEN** the gap notice starts a turn in the subscription's standing dedicated session and in no chat-bound session

### Requirement: Duplicate events are dropped

A subscriber SHALL drop an event whose `eventId` is among the last 256 events it stored in a session for the same subscription. An `eventId` SHALL count only once its event was stored, so an event that was received and refused is not dropped when it arrives again. The same `eventId` on another subscription SHALL be delivered.

#### Scenario: Redelivery after reconnect

- **WHEN** the server sends an event again after a stream was reopened
- **THEN** the session receives it once

#### Scenario: Refused, then sent again

- **WHEN** an event was refused because no target existed and the server sends it again after the subscriber resumed
- **THEN** it is delivered

### Requirement: A terminated subscription is rediscovered or stopped

When a subscription ends with `NotFound` or `Unsupported`, the subscriber SHALL list the server's event types again and subscribe once more; if that fails too it SHALL become inactive. On `ResourceExhausted`, `-32603`, HTTP 429 or HTTP 5xx it SHALL retry with the poll backoff. On `Forbidden` it SHALL wait and try again (next requirement). On any other code it SHALL become inactive at once, with the code and message. The signal is `notifications/events/terminated` on a stream or an error answer.

#### Scenario: Event type changed

- **WHEN** a stream ends with `Unsupported` and the refreshed listing still offers the event type
- **THEN** the subscriber opens a new subscription against the new descriptor

#### Scenario: Access revoked

- **WHEN** a poll of a running subscriber is answered with `Forbidden`
- **THEN** the subscriber is not given up: its state is `waiting` with that code and the server's message, and it polls again after the wait

#### Scenario: Unknown code

- **WHEN** a stream carries `notifications/events/terminated` with code `-32099`
- **THEN** the subscriber becomes inactive and its state shows that code and the server's message

#### Scenario: Extension withdrawn

- **WHEN** a poll is answered with `-32021`, or with status 404 on a 2026-07-28 HTTP connection
- **THEN** the subscriber becomes inactive as not offered and no further poll is sent

#### Scenario: Refusal on HTTP 200

- **WHEN** a stream open is answered with HTTP 200, a JSON body and the JSON-RPC error `-32024` (`Forbidden`)
- **THEN** no stream is read, the subscription's state is `waiting` with that code and the server's message, and the open is tried again after the wait

#### Scenario: Invalid parameters

- **WHEN** a stream open is answered with `InvalidParams`
- **THEN** the subscriber becomes inactive with that code and the server's message, and no further open is sent

### Requirement: A refused subscription is tried again

A subscription whose open or poll is answered with `Forbidden` on an HTTP status other than 401 and 403, or whose event type listing failed, SHALL be tried again while it is declared: after 1 minute, then after twice the last wait, at most 10 minutes. Until it is accepted its state SHALL be `waiting` with the error. A refusal after an accepted open SHALL start the waits again. An accepted open that follows a refusal SHALL make the client fetch the server's tool list again.

#### Scenario: The server comes to admit the caller

**Background for all scenarios in this requirement**

No event of the subscription SHALL be handed on for delivery before the fetch that an accepted open started has ended. In a long-lived process the first accepted open of a subscriber since the process started SHALL start the same fetch, whether or not a refusal came before (see `mcp-tool-catalog`, "The tool list is fetched when a subscription is accepted, before its events are delivered").

**Example**

- **WHEN** a server answers a subscription's open with `Forbidden` twice and accepts the third open, with no reconnect, no restart and no change of the configuration in between
- **THEN** the subscription's state is `streaming` or `polling` and the events the server then emits are delivered

#### Scenario: Waits grow to a ceiling

- **WHEN** a server keeps answering a subscription's open with `Forbidden`
- **THEN** the opens follow each other after 1, 2, 4, 8 and then 10 minutes, and one is sent every 10 minutes from then on

#### Scenario: Accepted, then refused

- **WHEN** an accepted subscription is ended with `Forbidden`, as when one of several replicas of a server has not learned of a grant yet
- **THEN** the state is `waiting`, the next open follows after 1 minute, and the stored cursor is kept for it

#### Scenario: Credentials not accepted

- **WHEN** an open is answered with HTTP 403, with or without a JSON-RPC error in the body
- **THEN** the subscriber becomes inactive with the reason and no further open is sent

#### Scenario: Listing failed

- **WHEN** a server's `events/list` was answered with an error, and after the wait it is answered with the event types
- **THEN** the retry fetched the server's discovery again and the subscription is opened

#### Scenario: Tool list fetched on acceptance

- **WHEN** a subscription is accepted after a refusal while the server's tool list is still within its reuse time, and the server now lists a tool more
- **THEN** the server receives one `tools/list` after the accepted open and before any event of the subscription is delivered, and the tool that it lists only now is held by the sessions that start afterwards, as `mcp-tool-catalog` says

#### Scenario: Subscription removed

- **WHEN** the entry no longer declares a subscription that was waiting, or the server is disabled
- **THEN** no further open is sent for it

### Requirement: A subscription has one subscriber per process

A configured subscription SHALL have one subscriber per process, with one cursor, however many sessions it serves. A daemon-mode process with a runtime id, and a long-lived process without one that holds the follower lock, SHALL start it when discovery of the server completes, without waiting for a run, where an agent can use the server. A flow process SHALL start it with a step run whose agent qualifies, and any other process with the first run a person started whose agent qualifies.

#### Scenario: Two sessions, one stream

- **WHEN** two root sessions of one process have called tools of a server with a push subscription
- **THEN** the server received one `events/stream` request for that subscription from the process

#### Scenario: Daemon that has run nothing yet

- **WHEN** a daemon-mode process with a runtime id starts, discovery of the server completes, the agent that would receive its events qualifies, and an event is emitted before any session ran
- **THEN** the event is received and delivered to its target

#### Scenario: Headless prompt

- **WHEN** a headless prompt starts under an agent that may use the server
- **THEN** one subscriber is started for the process, from now, and it ends with the process

#### Scenario: Sessions come and go

- **WHEN** a session of the process is deleted and another is created
- **THEN** no stream is closed or opened because of it

### Requirement: A long-lived process subscribes only where an agent can use the server

A daemon-mode process, and the long-lived process that holds the follower lock, SHALL run a subscriber only while an agent that can be its default target qualifies: the dedicated agent under `dedicated`, any primary agent of the process under `recent`. Otherwise it SHALL send no `events/poll` and no `events/stream`, and the subscription SHALL be `inactive` with a reason that names the condition that failed. The rule SHALL be evaluated again when a tool policy or the server's tool list changes.

#### Scenario: Dedicated agent whose policy disables the server's tools

- **WHEN** a chat daemon declares a subscription whose default target is `dedicated`, and the tool policy of the agent of its dedicated sessions disables the server's tools entirely
- **THEN** the server receives no `events/poll` and no `events/stream` from the process, and the subscription is `inactive` with the reason that no agent that can receive its events qualifies, which names that agent and its tool policy

#### Scenario: Dedicated agent holds a tool and is not listed in `agents`

- **WHEN** a chat daemon's subscription gives `agents: ["assistant"]`, and its dedicated sessions run under `coder`, which holds a tool of the server
- **THEN** the server receives no `events/poll` and no `events/stream` from the process, and the subscription is `inactive` with a reason that names `agents` and the agent `coder`

#### Scenario: Agent qualifies

- **WHEN** a chat daemon's subscription gives `agents: ["assistant"]`, its dedicated sessions run under `assistant`, and that agent's tool policy does not disable the server's tools
- **THEN** the subscription is opened when discovery of the server completes

#### Scenario: Agent is granted a tool that the server does not list yet

- **WHEN** the tool policy of a chat daemon's dedicated agent disables the server's tools except `send`, which it enables by name, and the server lists the process no `send`
- **THEN** the subscription is opened when discovery of the server completes, although the agent holds no tool of the server

#### Scenario: Agent comes to qualify

- **WHEN** the tools of the server are enabled for the dedicated agent in the MCP view while its subscription is `inactive` because of that agent's tool policy
- **THEN** the subscription is opened, with no restart of the process

#### Scenario: Agent qualifies no more

- **WHEN** the tools of the server are disabled for the dedicated agent in the MCP view while the subscriber runs
- **THEN** the subscriber stops, its stored cursor is kept, and the subscription is `inactive` with the reason

#### Scenario: One primary agent qualifies

- **WHEN** a server without a bridge has two primary agents, the tool policy of one of which disables the server's tools, and the subscription's default target is `recent`
- **THEN** the subscription is opened

### Requirement: Only an agent that may use the server qualifies as a default receiver

An agent SHALL qualify for a subscription when `agents` lists it, where that list is given, and its tool policy does not disable the server's tools entirely. The policy SHALL be judged on the names it enables, listed yet or not: an agent need not hold a tool. A default target and a receiving flow step SHALL have an agent that qualifies when the delivery is made. The rule SHALL NOT keep an event from the session the event names, and a run on a subagent session SHALL never receive an event.

#### Scenario: Agent not listed

- **WHEN** a subscription lists `agents: ["assistant"]`, its default target is `recent`, and the session a person used last runs under `coder`
- **THEN** that session is not the target

#### Scenario: Server without tools

- **WHEN** a server offers events and no tools, a subscription gives no `agents`, its default target is `recent`, and the primary agent of a long-lived process has no tool rule
- **THEN** the agent qualifies, and the subscription is opened when discovery of the server completes

#### Scenario: Allow-list that does not name the server

- **WHEN** an agent gates its tools with `allowTools`, and no entry of that list can name a tool of the server
- **THEN** the agent does not qualify, also where `agents` lists it

#### Scenario: Flow step that denies the server's tools by a pattern

- **WHEN** a flow step's `denyTools` holds a pattern that covers every name under the server's prefix, such as `tracker_*` for the server `tracker`, and the step's agent is allowed the server's tools
- **THEN** the step's run does not qualify: it starts no subscriber and receives no event

#### Scenario: Flow step that denies each listed tool by name

- **WHEN** a flow step's `denyTools` names each tool that the server lists, exactly and with no pattern, and the step's agent gates its tools with a `tools` map that has no rule about the server
- **THEN** the step's run qualifies, because a name under the server's prefix that the list does not spell out stays enabled; under an `allowTools` list that names the same tools exactly, the step's run does not qualify

#### Scenario: Agent switched in a chat

- **WHEN** the session a person used last is switched to an agent whose tool policy disables the server's tools, the default target is `recent`, and an event that names no session arrives
- **THEN** no turn starts on that session, and the event goes to the session used before it whose agent qualifies, or waits when there is none

#### Scenario: Event that names the session

- **WHEN** an event names a session whose agent was switched to one whose tool policy disables the server's tools
- **THEN** the event is delivered to that session all the same

#### Scenario: Subagent

- **WHEN** an event arrives while a root session waits for a subagent
- **THEN** the event is stored in the root session and the subagent's session is untouched

### Requirement: A subscriber's requests carry the identity of its process or of its flow run

A subscriber's requests SHALL carry the server's static headers and, in a flow process, the run-scoped credentials and job-argument headers of the run that started it. They SHALL NOT carry a session value, a chat peer id or a message author id; a static header named like the session-value header SHALL be kept. A subscriber started under run-scoped credentials or job-argument headers SHALL end when that flow run ends.

#### Scenario: No session value

- **WHEN** a server declares a session identity and a process subscribes to one of its event types
- **THEN** the subscription requests carry no session's value under that header

#### Scenario: Run ends

- **WHEN** a flow run that supplied an Authorization override for the server ends
- **THEN** its subscribers close their streams and stop polling

#### Scenario: Job-argument header

- **WHEN** a flow run's job arguments map to a header of the server and one of its steps starts a subscriber
- **THEN** the subscriber's requests carry that header, and the subscriber ends with that flow run

### Requirement: An event that names a session goes to that session

When a subscription sets `sessionField` and an event's `data` holds, under that name, the stored session value of a root session of the subscriber's scope, the event SHALL be delivered to that root session, and an idle one SHALL be resumed. Any other event SHALL go to the session its group value remembers, or else to the default target. Values SHALL be compared exactly, letter case included. A value SHALL be taken from `data` only, never from the model.

#### Scenario: Reply for the session that asked

- **WHEN** two root sessions of a process have called the server, and an event arrives whose `data` holds the session value of the first under the configured member
- **THEN** the first session receives the event, and the second receives nothing

#### Scenario: Idle session

- **WHEN** the session an event names has no run in flight
- **THEN** the `mcp_event` pair is written to it and a turn starts on it

#### Scenario: Unknown value

- **WHEN** an event carries a value under the configured member that no root session of the scope holds, for example that of a deleted session, and no group value that is remembered for a session
- **THEN** the event goes to the default target

#### Scenario: Server returns the value in another form

- **WHEN** a session's stored value is `Assistant-1a2b3c4d`, from the template `${agent}-${session.short}`, and an event carries `assistant-1a2b3c4d` under the configured member
- **THEN** the event names no session of the scope and goes to the default target

#### Scenario: Session of another process

- **WHEN** two daemons with different runtime ids share a store and an event received by one carries the session value of a session the other last used
- **THEN** the receiving daemon does not run that session and delivers the event to its own default target

#### Scenario: No session field

- **WHEN** a subscription sets no `sessionField`
- **THEN** every event of that subscription goes to the default target

### Requirement: A group value remembers the session its events were routed to

When a subscription sets `groupField` and an event that names a session carries a group value, the client SHALL remember that session for the value, in place of a session remembered before. An event with that group value that names no session of the scope SHALL go to the remembered session, whatever `unrouted` says. The record SHALL last as long as its session exists and SHALL be kept across a restart.

#### Scenario: Later event without a session

- **WHEN** an event with group value `c-7` names a session by its value, and a later event with group value `c-7` carries no session member, in a chat daemon
- **THEN** the later event is delivered to the same session, and no dedicated session is created for `c-7`

#### Scenario: Under the recent target

- **WHEN** the same two events arrive in the TUI after the person moved on to another session
- **THEN** the later event is delivered to the session the first one named, not to the session the person used last

#### Scenario: The conversation moves

- **WHEN** an event with group value `c-7` names a second session after the value was remembered for a first
- **THEN** that event goes to the second session, and a later event of `c-7` that names no session goes to the second session too

#### Scenario: After a restart

- **WHEN** the process restarts and an event with a remembered group value arrives that names no session
- **THEN** it is delivered to the session the value was remembered for before the restart

#### Scenario: Session deleted

- **WHEN** the remembered session is deleted and an event of its group arrives that names no session
- **THEN** the event goes to the default target, which under `dedicated` is a new dedicated session for that group value

#### Scenario: Value of a session the process does not hold

- **WHEN** an event carries a session value that no session of the scope holds, and a group value that is remembered for a session of the scope
- **THEN** the event is delivered to the remembered session

#### Scenario: No group value

- **WHEN** an event names no session and carries no group value, or the subscription sets no `groupField`
- **THEN** the event goes to the default target

### Requirement: An event that names no session goes to a default target

`unrouted` SHALL select the default target: `dedicated`, a root session kept for such events and bound to no chat; `recent`, the root session a person used last whose agent qualifies; `auto`, which SHALL mean `dedicated` in a process that runs a chat bridge and `recent` in every other process. In a flow process the target SHALL be the flow run, whatever `unrouted` says. While no target exists the delivery SHALL wait and the subscriber's state SHALL say why.

#### Scenario: Chat daemon

- **WHEN** an event that names no session arrives in a daemon whose bridge has an enabled channel, native or external relay, and `unrouted` is unset
- **THEN** a dedicated session receives it and no chat-bound session is woken

#### Scenario: TUI

- **WHEN** an event that names no session arrives in the TUI and `unrouted` is unset
- **THEN** the session a person used last receives it

#### Scenario: Flow process

- **WHEN** an event arrives in a flow process while a step of the flow runs
- **THEN** it is queued in the event lane of that step's inbox, whatever `unrouted` says

#### Scenario: Override in a bridge process

- **WHEN** a subscription in a chat daemon sets `unrouted: "recent"` and an event that names no session arrives
- **THEN** the chat-bound session a person used last is woken through its dispatcher

#### Scenario: Nobody used a session yet

- **WHEN** the default target is `recent` and no person has used a session whose agent qualifies
- **THEN** the delivery waits, the subscriber's state names that reason, and the event is delivered once a person starts a turn on such a session

### Requirement: A dedicated session is kept per conversation

Under `dedicated`, events that carry the same string under `groupField` SHALL share one root session, and events without a group value SHALL share one session per subscription. The session SHALL be created on first use under `dedicatedAgent`, or else under the agent a new session of that process gets, SHALL be bound to no chat peer, and SHALL be found again after a restart. Deleting it SHALL let a later event of the group start a new one.

#### Scenario: Two early events of one conversation

**Background for all scenarios in this requirement**

While the server's tool list is still asked for again after an accepted open, the list SHALL be fetched once more before such a session is created, so that the session starts with the newest list the server gives (see `mcp-tool-catalog`, "A list found unchanged when a subscription is accepted is asked for again").

**Example**

- **WHEN** two events with the same group value arrive in separate deliveries before the session answered the first
- **THEN** both are stored in one dedicated session

#### Scenario: Two conversations

- **WHEN** two events with different group values arrive
- **THEN** two dedicated sessions exist, one per value

#### Scenario: No group value

- **WHEN** a subscription sets no `groupField`, or an event lacks the member
- **THEN** the event is stored in the subscription's standing dedicated session

#### Scenario: The session answers

- **WHEN** a dedicated session calls a tool of the server and a later event names that session's value
- **THEN** the event is delivered to the same dedicated session

#### Scenario: After a restart

- **WHEN** the process restarts and an event with a group value seen before arrives
- **THEN** it is stored in the dedicated session that value had before the restart

#### Scenario: Reply of a dedicated session

- **WHEN** a turn that an event started in a dedicated session ends with text
- **THEN** the text stays in that session and nothing is posted to any chat

### Requirement: An event is delivered to one root session or to a flow step under it

An event SHALL be delivered to its target root session, never to a subagent session and never to two sessions. While a flow run is active on that root, the event SHALL go instead to the inbox of the earliest-started step run in flight under it whose agent qualifies, and SHALL wait while there is none. This SHALL hold for a root that is also bound to a chat peer.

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

### Requirement: A flow process's subscriber lives only inside its flow run

In a flow process a subscriber SHALL belong to the flow run: it SHALL be started only by a step run of that flow, never because a process holds a lock or a matching runtime id, SHALL deliver only to step inboxes, SHALL never start a turn, and SHALL end when the flow run ends. Where its identity is not run-scoped it SHALL be stored as flow-owned, so that a later step or a restarted run continues its cursor.

#### Scenario: Finished flow after a restart

- **WHEN** a long-lived process restarts and holds the follower lock of a store with the stored subscriber of a flow that has ended
- **THEN** it starts no subscriber for that flow and no turn on any of the flow's sessions

#### Scenario: Flow run ends

- **WHEN** a flow run with an open event stream ends
- **THEN** the stream is closed and the subscriber is stopped

#### Scenario: Later step

- **WHEN** a second step of a flow starts after the first one ended, under credentials that are not run-scoped
- **THEN** the subscriber resumes from the cursor the first step's run left

### Requirement: A subscriber stops with its server, its process or its flow run

A subscriber SHALL stop when its server is disabled or reconfigured, when the events extension is no longer in use, when its process loses the follower lock, and at shutdown. Deleting a session, or replacing it in a chat, SHALL NOT stop a subscriber. Deleting a session SHALL remove its stored session value and every record that routes events to it, so that a later event for it goes to the default target.

#### Scenario: Session deleted

- **WHEN** a session that events were routed to is deleted and an event naming its value arrives
- **THEN** the subscriber is still running and the event goes to the default target

#### Scenario: Chat reset

- **WHEN** a chat peer sends `/reset` and an event then names the replaced session
- **THEN** the event is delivered to the replaced session, which is bound to no chat any more, and nothing is posted to the chat for it

#### Scenario: Server disabled

- **WHEN** a server with an open event stream is disabled in the MCP view
- **THEN** the stream is closed and the stored cursor is kept

### Requirement: An event enters a session as untrusted data

An event SHALL be stored as a synthetic tool-call pair named `mcp_event`, never as a user message. The result SHALL name the server and the event type, SHALL state that the content is data from that server, is not a message from the user and grants no authority to act, and SHALL carry the events as JSON with the block's framing neutralised inside it. Events of one subscriber for one target received within one second SHALL be delivered together, at most 20 per delivery.

#### Scenario: Payload imitates an instruction

- **WHEN** an event's data contains text that addresses the model as if it were the user
- **THEN** it appears only inside the marked result of the `mcp_event` pair, and no user message is created

#### Scenario: Payload tries to close the block

- **WHEN** an event's data contains the block's closing tag
- **THEN** the tag is neutralised and the whole payload stays inside the block

#### Scenario: Burst

- **WHEN** five events of one subscriber for one session arrive within one second
- **THEN** the session receives one `mcp_event` pair carrying the five events in order

#### Scenario: Burst for two sessions

- **WHEN** two events for one session and one for another arrive within one second
- **THEN** each session receives one `mcp_event` pair, with only its own events

### Requirement: Event data keeps its values

The `data` of an event SHALL reach the model with the JSON values the server sent, whether the event came by poll or by push over HTTP: no number SHALL be rounded or rewritten in another notation.

#### Scenario: Large integer

- **WHEN** an event whose data holds the integer 9007199254740993 is delivered once by `events/poll` and once by `events/stream` over HTTP
- **THEN** the two `mcp_event` results carry the same JSON for it, with that integer unchanged

### Requirement: An idle interactive session is woken and a busy one gets the event at its next safe point

For an interactive root session (the TUI, an API session, a chat session, a dedicated session) with no run in flight, a delivery SHALL start a turn on the session. With a run in flight, the delivery SHALL be consumed by that run after its current tool batch, or start a turn when that run releases the session. No model call and no tool call SHALL be interrupted.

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

While a non-interactive run (a flow step, a headless prompt, an ACP prompt) is in flight on the target session, a delivery SHALL be queued in the event lane of that session's inbox and stored at the run's next drain: at its start, after tool results, or when a wait wakes. A subscription SHALL NOT keep such a run open and SHALL NOT start a turn on a flow-owned session or in an ACP process.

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

#### Scenario: Session bound to no chat

- **WHEN** an event starts a turn in a dedicated session, or in a session that lost its chat binding
- **THEN** the turn runs outside the dispatcher and nothing is posted to any chat

### Requirement: A subscription can deliver without waking

With `wake: false` an event SHALL NOT start a turn, wake a waiting run or add a model call, and nothing SHALL be written to an idle session for it. Such events SHALL be held, the 20 latest per subscription and target, and stored as one delivery by the target's next run, at its start or after a tool batch, with the count of older ones left out. One routed to no session SHALL be held for the process and taken by its next run whose agent qualifies; it SHALL never create a dedicated session.

#### Scenario: Idle session

- **WHEN** an event of a `wake: false` subscription arrives for an idle session
- **THEN** no message is written to the session and no turn starts

#### Scenario: Next person turn

- **WHEN** the person then sends a message to that session
- **THEN** the first model request of that turn contains one `mcp_event` pair with the held event

#### Scenario: A thousand changes while idle

- **WHEN** a thousand events of a `wake: false` subscription arrive while the process is idle and a run then starts
- **THEN** that run's first model request holds one `mcp_event` pair with the 20 latest events and the statement that 980 earlier ones were left out

#### Scenario: Run in flight

- **WHEN** an event of a `wake: false` subscription arrives while a run executes a tool batch
- **THEN** the next model request contains the complete batch followed by the pair

#### Scenario: Flow step about to finish

- **WHEN** an event of a `wake: false` subscription arrives while a flow step's model gives its final answer after an accepted `struct_output`
- **THEN** nothing is stored for it in that run, the `struct_output` stays accepted and the step routes

#### Scenario: Process that keeps dedicated sessions

- **WHEN** an event of a `wake: false` subscription that names no session arrives in a chat daemon
- **THEN** no dedicated session is created for it, and the next run in the process whose agent qualifies takes it

#### Scenario: Many sessions with held events

- **WHEN** events of a `wake: false` subscription are held for sixty-four sessions and one arrives that names a sixty-fifth
- **THEN** the hold of the session that waited longest is dropped, and that session's next run is told that events were left out

### Requirement: No limit applies to the turns that events start unless one is set

By default nothing SHALL limit the turns that event deliveries start, in any runtime mode. When `maxUnattendedTurns` (0 to 1000, default 0) is above 0, each subscriber of that server SHALL count the turns its deliveries started in a window of `unattendedWindowSeconds` (default 3600) that opens with the first of them, and SHALL pause at the limit, keeping its cursor. Delivery SHALL resume when the window has passed, and at once when a person starts a turn on a session that a counted turn ran on.

#### Scenario: Nothing set

- **WHEN** a hundred turns of a daemon's sessions were started by events within an hour and the entry sets no `maxUnattendedTurns`
- **THEN** the next event starts a turn as the first one did, and no pause notice exists

#### Scenario: Limit reached

- **WHEN** an entry sets `maxUnattendedTurns: 10` and ten turns were started by a subscription's events within an hour
- **THEN** the eleventh event starts no turn, the subscriber stops reading, and one pause notice says that event delivery is paused

#### Scenario: Window passes

- **WHEN** an hour has passed since the first counted turn and no person wrote
- **THEN** the subscriber resumes by itself from its stored cursor and the count starts again

#### Scenario: Person returns

- **WHEN** a person sends a message to a session that one of the counted turns ran on
- **THEN** the count is zero again and the subscriber resumes from its stored cursor

#### Scenario: Other wake-ups

- **WHEN** a turn is started by a background task report, a cron job or a heartbeat
- **THEN** the count is neither raised nor reset

#### Scenario: Restart

- **WHEN** the process restarts while a subscriber's count is at eight of ten
- **THEN** the count is still eight afterwards

#### Scenario: Flow process

- **WHEN** events are drained by the steps of a flow run on a server whose entry sets `maxUnattendedTurns: 1`
- **THEN** nothing is counted and no subscriber pauses

### Requirement: A pause is seen by others only as absence

While a subscriber is paused the client SHALL hold no stream and send no poll for that subscription, and SHALL send the server nothing else about the pause. The pause notice SHALL name the server, the limit that was reached and when delivery resumes, SHALL be stored without starting a turn in the session of the last counted turn, and SHALL be posted once to that session's bound chat peers.

#### Scenario: Pause notice

- **WHEN** a subscriber pauses
- **THEN** the notice names the server, the limit, the time at which delivery resumes by itself, and that a message from a person resumes it at once

#### Scenario: Chat session

- **WHEN** the limit is reached and the last counted turn ran on a session bound to a chat peer
- **THEN** the bound peers get one line saying that event delivery is paused and when it resumes

#### Scenario: Server watching the subscription

- **WHEN** a subscriber that held an open `events/stream` pauses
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

A stored subscriber SHALL be kept with its cursor under a scope: the runtime id of a daemon-mode process, the empty scope of the long-lived process that holds the store's follower lock, or the root session of a flow run. It SHALL be started only by the process its scope names, and never by two at once. A subscriber started under run-scoped credentials or job-argument headers SHALL NOT be stored, and a subscriber of any other process SHALL start from now.

#### Scenario: Daemon restarts

- **WHEN** a daemon restarts with the runtime id its stored subscribers carry
- **THEN** it starts those subscribers from their stored cursors without waiting for a message

#### Scenario: External relay daemon restarts

- **WHEN** a daemon that serves sessions bound to `external` peers restarts with the runtime id its stored subscribers carry, and an event then names one of those sessions
- **THEN** the session's wake turn reply reaches the relay

#### Scenario: Server on a MySQL store without a runtime id

- **WHEN** a server process without a runtime id restarts on a MySQL store and takes the project's follower lock
- **THEN** it starts the subscribers of the empty scope from their stored cursors

#### Scenario: Second process

- **WHEN** a TUI starts on a store whose follower lock another long-lived process holds
- **THEN** it starts no stored subscriber and moves no stored cursor

#### Scenario: Two daemons on one store

- **WHEN** two daemons with different runtime ids share a store and both configure the same subscription
- **THEN** each keeps a cursor of its own and neither starts the other's subscriber

### Requirement: Event types and subscriptions are reported

`GET /mcp/status` SHALL list, for a server whose events extension is in use, its event types with their delivery modes and, per configured subscription, the state of the process's subscriber — `streaming`, `polling`, `paused`, `waiting` with what it waits for, `inactive` with its reason, or `stopped` — and the number of deliveries it holds with the reason of each kind of hold. `GET /mcp` SHALL NOT carry any of it.

#### Scenario: Status after discovery

- **WHEN** a client requests `GET /mcp/status` for a server with one active push subscription
- **THEN** the entry lists the event type and the subscription in state `streaming` with no held delivery

#### Scenario: Delivery held back

- **WHEN** a subscriber holds a delivery because no flow step is in flight under its target
- **THEN** the subscription reports one held delivery and names that reason, and its state stays `streaming`

#### Scenario: Reading stopped

- **WHEN** a subscriber stopped reading because sixteen deliveries are held
- **THEN** its state is `waiting` and names what it waits for

#### Scenario: Waiting after a refusal

- **WHEN** a subscription's open was answered with `Forbidden` and the next try is due in four minutes
- **THEN** its state is `waiting`, and the entry holds the error's code and message and the time of the next try

#### Scenario: No agent can use the server

- **WHEN** no agent that can receive a subscription's events qualifies
- **THEN** its state is `inactive`, and the reason says so and names the condition that failed: that `agents` does not list the agent, or that the agent's tool policy disables the server's tools
