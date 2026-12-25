# Spec Delta

## Purpose

Lets an MCP server tell OpenCode sessions apart: a server entry can ask for one connection identity per root session and receive a stable, per-session label in a request header, so that a server which registers or addresses clients can address one session.

## ADDED Requirements

### Requirement: A server entry can ask for a session identity

`mcpServers.<name>.sessionIdentity` SHALL accept `header` (required) and `value` (default `${agent}-${session.short}`) on `sse` and `http` servers. It SHALL be refused at load on a `stdio` server, when `header` is `Authorization`, an `Mcp-`-prefixed or protocol header, or the server's `peerHeader`, `peerAuthorHeader` or a `flowArgHeaders` name, and when `value` holds a token other than `${agent}`, `${session.short}` and `${session.id}`.

#### Scenario: Valid entry

- **WHEN** an `http` server declares `sessionIdentity: {"header": "X-Session-Label"}`
- **THEN** the configuration loads and the default value template applies

#### Scenario: Stdio server

- **WHEN** a `stdio` server declares `sessionIdentity`
- **THEN** loading fails with an error naming the server

#### Scenario: Reserved header

- **WHEN** `header` is `Authorization`
- **THEN** loading fails

### Requirement: The label is fixed per root session

The label SHALL be rendered once per server and root session, when a run under that root first needs the server. `${agent}` is the agent running the root session then (in a flow run, the agent of the step that first needed the server), `${session.id}` the root session id and `${session.short}` the first eight hexadecimal characters of its SHA-256. The label SHALL be stored and reused for every later run, after a restart and after the session's agent changes.

#### Scenario: Same session, later run

- **WHEN** a session calls the server in two runs separated by a restart
- **THEN** both calls carry the same label

#### Scenario: Two sessions of one agent

- **WHEN** two root sessions of agent `assistant` call the server
- **THEN** their labels start with `assistant-` and differ

#### Scenario: Flow run

- **WHEN** three steps of one flow run, under different agents, call the server
- **THEN** all three carry the label rendered for the first of them

### Requirement: Subagent sessions use their root session's identity

A request made for a session that has a parent SHALL carry the label of its root session and use the root session's connection identity.

#### Scenario: Nested subagent

- **WHEN** a subagent of a subagent calls the server
- **THEN** the request carries the same label as the root session's own calls

### Requirement: The label is sent on every request made for a session

The label header SHALL be sent on tool calls, task follow-up requests, event subscription requests, and skill and resource requests made for a session. It SHALL replace a static header of the same name in any letter case. Tool discovery, which belongs to no session, SHALL send no value under that header, the static one included.

#### Scenario: Task follow-up

- **WHEN** a call that carried label `assistant-1a2b3c4d` is answered with a task
- **THEN** every `tasks/get` for it carries the same label

#### Scenario: Discovery

- **WHEN** the server's tools are listed
- **THEN** the request has no header of the configured name, even when the entry's `headers` set one

### Requirement: Each root session has its own connection identity

On a server with a session identity, requests of different root sessions SHALL NOT share a client, and a long-lived stream opened for one root session SHALL never carry another session's requests.

#### Scenario: Two sessions

- **WHEN** two root sessions call the same server
- **THEN** each call is sent on a client connected with its own session's label

### Requirement: The label never comes from the model and is never sent malformed

The label SHALL be built only from the configured template and the runtime's own session and agent ids. When the rendered label is empty or is not a valid header value, the request SHALL fail with a tool error that names the server's `sessionIdentity` setting, and SHALL NOT be sent without the header.

#### Scenario: Unusable label

- **WHEN** the rendered label contains a control character
- **THEN** the call returns a tool error and the server receives nothing

### Requirement: A session's label ends with the session

Deleting a root session SHALL remove its stored labels and retire the clients connected under them.

#### Scenario: Session deleted

- **WHEN** a root session with a stored label is deleted
- **THEN** the label record is gone and its client is closed once no request uses it
