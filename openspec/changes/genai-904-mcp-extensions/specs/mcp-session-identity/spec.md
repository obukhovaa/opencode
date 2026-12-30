# Spec Delta

## Purpose

Lets an MCP server tell OpenCode sessions apart: a server entry can ask for one connection identity per root session and receive a stable value for that session in a request header that the deployment names, so that a server which keeps state per session can tell which session a request belongs to, and can name that session in what it sends back.

## ADDED Requirements

### Requirement: A server entry can ask for a session identity

`mcpServers.<name>.sessionIdentity` SHALL accept `header` (required) and `value` (default `${session.short}`) on `sse` and `http` servers. It SHALL be refused at load on a `stdio` server, when `header` is `Authorization`, an `Mcp-`-prefixed or protocol header, or the server's `peerHeader`, `peerAuthorHeader` or a `flowArgHeaders` name, when `value` holds a token other than `${agent}`, `${session.short}` and `${session.id}`, and when it holds neither of the two session tokens.

#### Scenario: Valid entry

- **WHEN** an `http` server declares `sessionIdentity: {"header": "X-Session-Id"}`
- **THEN** the configuration loads and the default value template applies

#### Scenario: Stdio server

- **WHEN** a `stdio` server declares `sessionIdentity`
- **THEN** loading fails with an error naming the server

#### Scenario: Reserved header

- **WHEN** `header` is `Authorization`
- **THEN** loading fails

#### Scenario: Value that names no session

- **WHEN** `value` is `${agent}` or a fixed string
- **THEN** loading fails with an error saying that the value must hold `${session.short}` or `${session.id}`

### Requirement: The session value is fixed per root session

The session value SHALL be rendered once per server and root session, when a run under that root first needs the server, and SHALL be stored and reused for every later run, after a restart and after the session's agent changes. `${session.id}` is the root session id, `${session.short}` the first eight lower-case hexadecimal characters of its SHA-256. `${agent}` is the agent recorded for the root session at that moment, or that of the run that needs the value when the root session records none.

#### Scenario: Same session, later run

- **WHEN** a session calls the server in two runs separated by a restart
- **THEN** both calls carry the same session value

#### Scenario: Two sessions of one agent

- **WHEN** two root sessions of agent `assistant` call a server whose template is `${agent}-${session.short}`
- **THEN** their values start with `assistant-` and differ

#### Scenario: Subagent is the first to need the server

- **WHEN** a root session runs under `coder`, its subagent, running under `explorer`, makes the first call to the server, and the template holds `${agent}`
- **THEN** the value holds `coder`

#### Scenario: Flow run

- **WHEN** three steps of one flow run, under different agents, call the server
- **THEN** all three carry the value rendered for the first of them

#### Scenario: Flow started at a later step

- **WHEN** a flow is started at its third step, so that no session exists under the flow's root session id
- **THEN** the value is rendered for that root session id, stored, and carried by the later steps

#### Scenario: Short form

- **WHEN** a session value is rendered from the default template
- **THEN** it is eight characters long and holds only digits and the letters `a` to `f`

### Requirement: A session value names one session

Two root sessions of one project SHALL never hold the same session value for a server, because an event that carries the value is routed by it. When the rendered value is already held by another root session, `${session.short}` SHALL be lengthened by two characters of the same digest at a time until the value is unique. The stored record SHALL also hold the runtime id of the process that last sent the value.

#### Scenario: Short forms collide

- **WHEN** the first eight digest characters of a new root session equal those of a root session that already holds a value for the server
- **THEN** the new session's value uses ten characters, and each of the two values still finds its own session

#### Scenario: Lookup by value

- **WHEN** an event subscription's event carries a stored session value
- **THEN** the runtime finds the one root session that holds it for that server

### Requirement: Subagent sessions use their root session's identity

A request made for a session that has a parent SHALL carry the session value of its root session and use the root session's connection identity.

#### Scenario: Nested subagent

- **WHEN** a subagent of a subagent calls the server
- **THEN** the request carries the same session value as the root session's own calls

### Requirement: The session value is sent on every request made for a session

The header SHALL be sent on tool calls, task follow-up requests, and skill and resource requests made for a session, replacing a static header of the same name in any letter case. Requests that belong to no session — discovery, and every request of an event subscriber — SHALL carry no session's value: they SHALL carry the entry's static header of that name when one is configured, and no such header otherwise.

#### Scenario: Task follow-up

- **WHEN** a call that carried the session value `1a2b3c4d` is answered with a task
- **THEN** every `tasks/get` for it carries the same value

#### Scenario: Skill requests

- **WHEN** a session loads a served skill and reads one of its files
- **THEN** the `skills/get` and `resources/read` requests carry that session's value

#### Scenario: Discovery without a static value

- **WHEN** the server's tools are listed and the entry's `headers` set no header of the configured name
- **THEN** the discovery requests have no header of that name

#### Scenario: Discovery with a static value

- **GIVEN** a server that refuses every request without the header, and an entry whose `headers` set that header to `discovery`
- **WHEN** the server's tools, event types and skills are listed
- **THEN** each discovery request carries `discovery` under that header and succeeds, and a session's calls carry that session's value instead

#### Scenario: Event subscription

- **WHEN** a process holds an event subscription on the server and two of its sessions have called the server
- **THEN** the `events/stream` or `events/poll` requests carry neither session's value

### Requirement: Each root session has its own connection identity

On a server with a session identity, requests of different root sessions SHALL NOT share a client, and a request that belongs to no session SHALL NOT be sent on a client connected under a session's value.

#### Scenario: Two sessions

- **WHEN** two root sessions call the same server
- **THEN** each call is sent on a client connected with its own session's value

#### Scenario: Event stream

- **WHEN** an event stream is open while a session calls the server
- **THEN** the stream runs on a client connected without a session value

### Requirement: The session value never comes from the model and is never sent malformed

The session value SHALL be built only from the configured template and the runtime's own session and agent ids. When the rendered value is empty or is not a valid header value, the request SHALL fail with a tool error that names the server's `sessionIdentity` setting, and SHALL NOT be sent without the header.

#### Scenario: Unusable value

- **WHEN** the rendered value contains a control character
- **THEN** the call returns a tool error and the server receives nothing

### Requirement: A session value ends with the session

Deleting a root session SHALL remove its stored session values and retire the clients connected under them. A session that replaces another in a chat conversation SHALL get a value of its own; the replaced session keeps its value for as long as it exists.

#### Scenario: Session deleted

- **WHEN** a root session with a stored session value is deleted
- **THEN** the record is gone and its client is closed once no request uses it

#### Scenario: Chat reset

- **WHEN** a chat peer sends `/reset` and then a message, which starts a fresh session
- **THEN** the fresh session's calls carry a value that differs from the replaced session's
