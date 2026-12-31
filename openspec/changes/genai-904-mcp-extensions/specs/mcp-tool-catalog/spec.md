# Spec Delta

## Purpose

Says whose tool list an agent is given, how long that list is kept and which sessions get a list that changed: a server's discovery result — its tools and, where the extensions are in use, its event types, its skill listing and its instructions — is fetched under the credentials of the process or of the flow run that uses it, is reused for the time the server allows, and is asked for again by a process that keeps running. A list that changed is used by the sessions that start after it, and a session that is open keeps the toolset it started with.

## ADDED Requirements

### Requirement: A flow run with credentials of its own is listed its own tools

Where a flow run brings an Authorization override for a server, or run secrets that the server's headers reference, the server's discovery result SHALL be fetched under them for that run's agents and SHALL NOT be reused for a run that brings other ones. The reported state of the server SHALL follow the run in the same way. A fetch still in flight when the run changes SHALL be discarded.

#### Scenario: A run that is listed more, then a run that is listed less

- **WHEN** one process runs a flow under token A, for which the server lists `send` and `lookup`, and then a flow under token B, for which it lists `lookup` only
- **THEN** the agents of the second run hold `lookup` and not `send`, and the server received a `tools/list` under token B

#### Scenario: The reverse order

- **WHEN** the run under token B comes first and the run under token A second, within the reuse time of the first run's list
- **THEN** the agents of the second run hold `send` and `lookup`

#### Scenario: Subagent of a run

- **WHEN** a step of the run under token B spawns a subagent
- **THEN** the subagent holds the tools listed under token B

#### Scenario: Within one run

- **WHEN** two steps of one run and a subagent of one of them resolve their toolsets within the reuse time of the list
- **THEN** the server received one `tools/list` under that run's token

#### Scenario: Run secrets in a header

- **WHEN** a server's header takes its value from a run secret and two runs supply different values
- **THEN** each run's agents hold the tools the server lists under that run's value

#### Scenario: Reported state

- **WHEN** `GET /mcp/status` is requested during the second of two runs with different tokens
- **THEN** the server's entry holds the extension states and event types of the discovery made under the second run's token

#### Scenario: Fetch in flight

- **WHEN** a run with another token starts while a discovery under the previous run's token is still in flight
- **THEN** that discovery's result is kept by no agent of the new run

### Requirement: The tool list follows credentials, not the conversation

A chat peer id, a message author id, a job-argument header and a session value SHALL NOT be part of the identity under which a server is discovered. Connections that differ only in them SHALL share one discovery result and SHALL send no `tools/list` of their own.

#### Scenario: Two sessions with session values

- **WHEN** two root sessions of one process call a server that declares a session identity
- **THEN** the server received one `tools/list`, which carried neither session's value, and both sessions' agents hold the same tools

#### Scenario: A call the server refuses to one conversation

- **WHEN** a server lists a tool to the process and refuses a call of it that carries one chat peer's id
- **THEN** the call returns the server's refusal as a tool error, and the tool stays in the agent's toolset

### Requirement: A tool list is reused for the time its server allows

A server's discovery result SHALL be reused for 30 minutes, or for the `ttlMs` of its `tools/list` result when that is shorter, and never for less than 5 minutes. A result without `ttlMs`, which is what a pre-2026 server sends, SHALL be reused for 30 minutes as before this change. A toolset resolved after the reuse time of a result that named a `ttlMs` SHALL be built from a list fetched then, never from the expired one. The `cacheScope` of a result SHALL NOT change how it is reused.

#### Scenario: Zero lifetime

- **WHEN** a server's `tools/list` result carries `ttlMs: 0`, and toolsets are resolved 4 minutes and 6 minutes after the fetch
- **THEN** the first resolution reuses the list and the second fetches it again

#### Scenario: The first resolution after the reuse time

- **WHEN** a server listed `lookup` with `ttlMs: 0`, now lists `lookup` and `send`, and a subagent's toolset is resolved 6 minutes after the fetch
- **THEN** the server receives one `tools/list` before that toolset is built, and the subagent holds `send`

#### Scenario: Pre-2026 server

- **WHEN** a server that speaks only the handshake listed its tools and a toolset is resolved 29 minutes later
- **THEN** the list is reused and no `tools/list` is sent

#### Scenario: Long lifetime

- **WHEN** a result carries `ttlMs` of two hours and a toolset is resolved 31 minutes after the fetch
- **THEN** the list is fetched again

#### Scenario: Scope

- **WHEN** two servers return the same `ttlMs`, one with `cacheScope: "public"` and one with `"private"`
- **THEN** both lists are reused for the same time and under the same rules

### Requirement: A long-lived process asks again for a list that went stale

In a long-lived process — the TUI, or a server process that is neither a flow process nor a pool process — when a turn starts on a root session after the reuse time of a server whose `tools/list` result named a `ttlMs`, the client SHALL fetch that server's discovery again without delaying the turn. A server whose result named no `ttlMs` SHALL be fetched again only as before this change. An idle process SHALL send no such request.

#### Scenario: Turn after the reuse time

- **WHEN** a server's result named `ttlMs: 0` and a person starts a turn 6 minutes after the last fetch
- **THEN** the server receives one `tools/list`, and the turn's first model request was not held back for it

#### Scenario: Turn within the reuse time

- **WHEN** a turn starts 3 minutes after the last fetch
- **THEN** no `tools/list` is sent

#### Scenario: Pre-2026 server

- **WHEN** a turn starts two hours after a pre-2026 server listed its tools, and no toolset was resolved in between
- **THEN** no `tools/list` is sent because of that turn

#### Scenario: Idle process

- **WHEN** for two hours no turn starts and no toolset is resolved, and no subscription of the server was accepted in that time or in the 30 minutes before it
- **THEN** the server receives no `tools/list` in that time

### Requirement: The tool list is fetched when a subscription is accepted, before its events are delivered

When an open of a subscription is accepted after a refusal, the client SHALL fetch the server's discovery again at once, whatever the list's reuse time. The subscriber SHALL hand no event on for delivery until that fetch has ended, with a list or with an error, within the bound of one fetch, and SHALL go on reading meanwhile.

#### Scenario: Open after a refusal

**Background for all scenarios in this requirement**

In a long-lived process — the TUI, or a server process that is neither a flow process nor a pool process — the first accepted open of a subscriber since the process started SHALL start the same fetch, whether or not a refusal came before. A reopen of a stream or of a poll loop that broke, with no refusal in between, SHALL start no such fetch.

**Example**

- **WHEN** a subscription's open is answered with `Forbidden` and the next open is accepted, 2 minutes after the last fetch of a list whose result named `ttlMs` of ten minutes
- **THEN** the server receives one `tools/list` after the accepted open

#### Scenario: First open since the process started

- **WHEN** a daemon starts, its discovery of a server returns `lookup`, the first open of its subscription is accepted, and the server lists `lookup` and `send` from then on, as when the discovery was answered by a replica that had not learned of a grant
- **THEN** the server receives one `tools/list` after the accepted open, and the dedicated session that the first event starts holds `send`

#### Scenario: Event before the fetch has ended

- **WHEN** the server emits an event right after it accepted the open, while the `tools/list` that the open started is not answered yet
- **THEN** the event is delivered only after that answer, and the session it starts holds the tools of the list fetched then

#### Scenario: Fetch fails

- **WHEN** the `tools/list` that follows the accepted open is answered with an error, or not at all within the bound of one fetch
- **THEN** an event for a session that exists is delivered no later than that bound after the open, an event that would create a dedicated session is delivered after one more `tools/list`, and the list is asked for again as a list found unchanged is (next requirement)

#### Scenario: Stream reopened

- **WHEN** the stream of an accepted subscription breaks and is opened again from its cursor, with no refusal in between
- **THEN** no `tools/list` is sent because of that open, and no delivery waits for one

#### Scenario: Flow process

- **WHEN** the subscriber of a flow run in a flow process has its first open accepted with no refusal before it
- **THEN** no `tools/list` is sent because of that open

### Requirement: A list found unchanged when a subscription is accepted is asked for again

When the fetch that an accepted open started returns the tool list the process already held, or fails, the client SHALL fetch it again each time the list's reuse time has passed, without waiting for a turn, until a fetch returns another list, the subscription is refused again or stops, or 30 minutes have passed since the accepted open. A list that differs SHALL be used as any changed list is (next requirement).

#### Scenario: Another replica answers the list

**Background for all scenarios in this requirement**

A fetch that fails, with an error or with no answer within the bound of one fetch, SHALL count as one that returned the list the process holds, and the next fetch SHALL follow one reuse time of that list after the failed request.

While these fetches go on, a delivery that would create a dedicated session SHALL first fetch the list once more, within the bound of one fetch, so that the session starts with the newest list the server gives. When that fetch fails, the session SHALL be created with the tools the process holds. Outside that time no fetch SHALL be made because a session is created.

**Example**

- **WHEN** a subscription is accepted after a refusal, the `tools/list` that follows returns the list the process holds, as from a replica of the server that has not learned of the grant, its result names `ttlMs: 0`, and no turn starts
- **THEN** the server receives a second `tools/list` 5 minutes after the first

#### Scenario: First open since the process started, list unchanged

- **WHEN** a daemon's subscription is accepted at its first open, with no refusal before it, and the `tools/list` that follows returns the list its discovery returned
- **THEN** the list is fetched again at each reuse time, as after an open that followed a refusal

#### Scenario: The list differs at the second fetch

- **WHEN** the list fetched at the accepted open was unchanged, and the `tools/list` sent one reuse time later returns `send` as well
- **THEN** a session that starts afterwards holds `send`, and no further `tools/list` is sent because of the accepted open

#### Scenario: The list differs at once

- **WHEN** the `tools/list` that follows the accepted open already returns another list
- **THEN** the sessions that start afterwards hold that list, and the accepted open causes no further `tools/list`

#### Scenario: The list never differs

- **WHEN** every `tools/list` after the accepted open returns the list the process holds, each result names `ttlMs: 0`, and no dedicated session is created
- **THEN** the server receives six `tools/list` because of that open, at the open and 5, 10, 15, 20 and 25 minutes after it, and from then on the list is asked for again only when a turn starts or a toolset is resolved after its reuse time

#### Scenario: The fetch at the accepted open fails

- **WHEN** the `tools/list` that follows the accepted open is answered with an error, the list the process holds named `ttlMs: 0`, the server answers again and lists `send` from 2 minutes after the open, no turn starts and no dedicated session is created
- **THEN** the server receives the next `tools/list` 5 minutes after the failed one, and a session that starts afterwards holds `send`

#### Scenario: Dedicated session created after a fetch that failed

- **WHEN** the `tools/list` that follows the accepted open is answered with an error, the server answers every later `tools/list` and lists `send` in it, and 1 minute after the open an event arrives that names no session and whose group value no session is remembered for
- **THEN** the server receives one `tools/list` before the dedicated session is created, and that session holds `send`

#### Scenario: Refused again

- **WHEN** the subscription is ended with `Forbidden` 7 minutes after the accepted open, while the list was still unchanged
- **THEN** no further `tools/list` is sent because of that open, and the next accepted open starts the fetches again

#### Scenario: Dedicated session created while the list is asked for again

- **WHEN** the list fetched at the accepted open was unchanged, the server lists `send` from 2 minutes after the open, and 3 minutes after the open an event arrives that names no session and whose group value no session is remembered for
- **THEN** the server receives one `tools/list` before the dedicated session is created, and that session holds `send`

#### Scenario: List still unchanged when the session is created

- **WHEN** that `tools/list` still returns the list the process holds, or is answered with an error, and the server lists `send` only later
- **THEN** the dedicated session is created with the tools the process holds and does not come to hold `send`, and a later event of its group that names no session is delivered to that same session

#### Scenario: Dedicated session created after the 30 minutes

- **WHEN** an event that starts a new dedicated session arrives 40 minutes after the accepted open, the list having stayed unchanged
- **THEN** no `tools/list` is sent before the session is created

### Requirement: A changed tool list reaches the sessions that start after it

A session SHALL keep the toolset it resolved first for as long as it lives in the process. When a fetched tool list differs from the one a primary agent's toolset was built from for that server, the client SHALL build that agent a new toolset as part of the fetch, and every root session whose first run under that agent starts afterwards SHALL hold it. An unchanged list SHALL change nothing. A list fetched under a flow run's credentials SHALL NOT be given to a primary agent.

#### Scenario: Newly listed tool

**Background for all scenarios in this requirement**

A tool list that a later fetch returns SHALL NOT change the tool definitions, the `skill` listing or the instructions of a session that already holds a toolset. The new toolset SHALL be built without waiting for a moment without a run, and SHALL differ from the earlier one in that server's part only: the tools of other servers and unrelated descriptions SHALL keep their bytes.

Where an agent defers tools, the tool search of a session SHALL search the toolset that the session holds and no other. On a model without server-side tool search, a deferred tool that a session loads SHALL be declared after every tool that the session's requests already declare, in a session that holds the new toolset as in one that holds the earlier one.

A subagent session SHALL hold the toolset resolved for the `task` call that runs it, and a flow-step session the toolset its step agent resolved for the flow run. In a flow run that a conversation generated, a step that runs under the conversation's agent SHALL hold the toolset of that conversation's session.

A control of the MCP view — reconnect, enable, disable, defer — SHALL keep replacing the toolset of every session of the agent it is used on, as before this change.

**Example**

- **WHEN** a server starts to list `send` to a daemon that keeps running, and the list is fetched again
- **THEN** a root session that has its first run afterwards holds `send`, with no reconnect and no restart

#### Scenario: Session that was open

- **WHEN** a session ran a turn before that fetch and runs another after it
- **THEN** the tool definitions of the second turn's requests are byte-identical to those of the first, and the session does not hold `send`

#### Scenario: Runs in flight

- **WHEN** the changed list is fetched while runs are in flight in the process
- **THEN** a session whose first run starts right after the fetch holds the new list although those runs are still in flight, and each of them finishes with the toolset it started with

#### Scenario: Tool no longer listed

- **WHEN** a later fetch no longer lists a tool
- **THEN** a session that starts afterwards does not hold it, and a session that was open still holds it and gets the server's answer when it calls it

#### Scenario: Unchanged list

- **WHEN** a list is fetched again and equals the one the agent's toolset was built from
- **THEN** no toolset is built, and a session that starts afterwards sends tool definitions byte-identical to those of a session that started before

#### Scenario: Other servers

- **WHEN** one of two servers lists a new tool and the agent's toolset is built anew
- **THEN** in a session that starts afterwards the definitions of the other server's tools, and the description of `router_send`, are byte-identical to those of a session that started before

#### Scenario: Deferred tools with the client-side tool search

- **WHEN** an agent defers the tools of two servers and runs on a model without server-side tool search, a session loads a tool of the first server with `toolsearch`, the second server then starts to list `send` and the list is fetched, a session that has its first run afterwards loads the same tool of the first server and then `send`, and the session that was open searches for `send`
- **THEN** every later request of the new session declares `send` after the tool it loaded first, and the search of the session that was open finds no `send` and its requests declare none

#### Scenario: Dedicated session of a subscription

- **WHEN** an event that names no session and carries a group value no session is remembered for arrives after the fetch, and another event carries a group value remembered for a dedicated session that was created before the fetch
- **THEN** the first event starts a dedicated session that holds `send`, and the second is delivered to the earlier session, which does not hold `send`

#### Scenario: Subagent of a session that was open

- **WHEN** a session that holds the earlier list spawns a subagent after the fetch
- **THEN** the subagent's session holds `send`

#### Scenario: Subagent session that is resumed

- **WHEN** a `task` call resumes a subagent session that first ran before the fetch
- **THEN** the agent built for that call resolves its toolset again, as before this change, and holds the list the process holds then

#### Scenario: Flow step

- **WHEN** the list changes while a flow run is under way in a long-lived process, under the process's own credentials
- **THEN** a step that already ran in that flow run reads the same toolset at its next pass

#### Scenario: Flow run that a conversation generated

- **WHEN** a conversation that holds the earlier list generates a flow run after the fetch
- **THEN** the steps of that run which run under the conversation's agent send tool definitions byte-identical to the conversation's, and do not hold `send`

#### Scenario: Reconnect from the MCP view

- **WHEN** a person reconnects the server from the MCP view while no run is in flight, after the server started to list `send`
- **THEN** every session of the selected agent holds `send` from its next turn, a session that was open included, as before this change

#### Scenario: After a restart

- **WHEN** the process restarts and a session that existed before it runs again
- **THEN** the session holds the toolset its agent resolved in the new process

#### Scenario: Pre-2026 server changes its list

- **WHEN** a pre-2026 server starts to list another tool while a daemon runs
- **THEN** the daemon's primary agents, and with them its new root sessions, hold the old list until the server is reconnected or the process restarts, as before this change

#### Scenario: List of a flow run

- **WHEN** a long-lived process runs a flow under an Authorization override for the server, and the server lists that run a tool it does not list the process
- **THEN** the process's primary agents do not come to hold that tool
