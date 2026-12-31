# Spec Delta

## Purpose

Says whose tool list an agent is given and how long that list is kept: a server's discovery result — its tools and, where the extensions are in use, its event types, its skill listing and its instructions — is fetched under the credentials of the process or of the flow run that uses it, is reused for the time the server allows, and reaches a running process again when it changed.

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

- **WHEN** no turn starts, no toolset is resolved and no subscription of the server is accepted for two hours
- **THEN** the server receives no `tools/list` in that time

### Requirement: A list found unchanged when a subscription is accepted is asked for again

When a subscription of a server is accepted after a refusal and the discovery fetched then returns the tool list the process already held, the client SHALL fetch it again each time the list's reuse time has passed, without waiting for a turn, until a fetch returns another list, the subscription is refused again or stops, or 30 minutes have passed since the accepted open. A list that differs SHALL reach the agents as any changed list does.

#### Scenario: Another replica answers the list

- **WHEN** a subscription is accepted after a refusal, the `tools/list` that follows returns the list the agents hold, as from a replica of the server that has not learned of the grant, its result names `ttlMs: 0`, and no turn starts
- **THEN** the server receives a second `tools/list` 5 minutes after the first

#### Scenario: The list differs at the second fetch

- **WHEN** the list fetched at the accepted open was unchanged, the `tools/list` sent one reuse time later returns `send` as well, and no run is in flight
- **THEN** the agent's next turn holds `send`, and no further `tools/list` is sent because of the accepted open

#### Scenario: The list differs at once

- **WHEN** the `tools/list` that follows the accepted open already returns another list
- **THEN** that list reaches the agents, and the accepted open causes no further `tools/list`

#### Scenario: The list never differs

- **WHEN** every `tools/list` after the accepted open returns the list the agents hold
- **THEN** the last one that the accepted open caused is sent no later than 30 minutes after it, and from then on the list is asked for again only when a turn starts or a toolset is resolved after its reuse time

#### Scenario: Refused again

- **WHEN** the subscription is ended with `Forbidden` 7 minutes after the accepted open, while the list was still unchanged
- **THEN** no further `tools/list` is sent because of that open, and the next accepted open starts the fetches again

### Requirement: A changed tool list reaches a running process's agents

When a fetched tool list differs from the one a primary agent holds for that server, the client SHALL replace that server's part of the agent's toolset at the first moment at which no run is in flight in the process. The tools of other servers and unrelated descriptions SHALL keep their bytes, and an unchanged list SHALL change nothing. A list fetched under a flow run's credentials SHALL NOT be applied to a primary agent.

#### Scenario: Newly listed tool

- **WHEN** a server starts to list `send` to a daemon that keeps running, the list is fetched again, and no run is in flight
- **THEN** the next turn of the agent holds `send`, in a session that starts then and in one that existed, with no reconnect and no restart

#### Scenario: Tool no longer listed

- **WHEN** a later fetch no longer lists a tool the agent holds
- **THEN** the agent's next turn does not hold it

#### Scenario: Unchanged list

- **WHEN** a list is fetched again and equals the one the agent holds
- **THEN** the tool definitions of the agent's next request are byte-identical to those of its last one

#### Scenario: Other servers

- **WHEN** one of two servers lists a new tool and its part of the toolset is replaced
- **THEN** the definitions of the other server's tools, and the description of `router_send`, are byte-identical before and after

#### Scenario: Run in flight

- **WHEN** a changed list arrives while a run is in flight in the process
- **THEN** that run finishes with the toolset it started with, and the list is applied once no run is in flight

#### Scenario: Pre-2026 server changes its list

- **WHEN** a pre-2026 server starts to list another tool while a daemon runs
- **THEN** the daemon's primary agents hold the old list until the server is reconnected or the process restarts, as before this change

#### Scenario: List of a flow run

- **WHEN** a long-lived process runs a flow under an Authorization override for the server, and the server lists that run a tool it does not list the process
- **THEN** the process's primary agents do not come to hold that tool
