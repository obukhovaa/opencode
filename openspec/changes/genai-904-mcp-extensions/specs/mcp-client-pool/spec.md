# Spec Delta

## MODIFIED Requirements

### Requirement: MCP clients are reused across calls

The MCP registry SHALL keep a connected client, negotiated by the 2026-07-28 discovery exchange or by the pre-2026 handshake, per MCP server and connection identity and SHALL use it for every request made to that server under that identity — tool calls, tool discovery, task follow-up, event polls, skill and resource requests — rather than starting, negotiating and closing a client per request.

#### Scenario: A stdio server is spawned once

**Background for all scenarios in this requirement**

The connection identity SHALL be the server name and its launch configuration (type, command, arguments, environment, URL), and for HTTP servers also the full set of resolved request headers — static headers, the context-scoped Authorization override, the `peerHeader` value, the `peerAuthorHeader` value, the `flowArgHeaders` values and the session label header (see `mcp-session-identity`). Calls with different resolved headers SHALL NOT share an HTTP client. A stdio server receives no per-call input, so one stdio client SHALL serve every session, agent, bridge peer and flow run; calls to it are multiplexed on its one process.

For an HTTP server, an open `events/stream` SHALL use a second client of its identity, kept for event streams (see "An open event stream holds its client").

SSE servers SHALL NOT be pooled: each call SHALL get its own client, whose event stream lives for the whole call, because a dropped SSE event stream cannot be detected on a pooled client.

Connecting SHALL run under the registry's own lifetime, not a caller's context: a caller that stops waiting SHALL NOT fail the connect for other callers, and concurrent first callers of one identity SHALL share a single connect.

Connecting a client on a 2026-07-28 connection SHALL send one `server/discover`, and at most two when that connect also probes the server's era. Connecting on a pre-2026 connection SHALL send one `initialize`.

**Example**

- **WHEN** an agent calls tools of a stdio MCP server three times in a session
- **THEN** the server process is spawned once and negotiated once

#### Scenario: A warm HTTP client sends only the call

- **GIVEN** a streamable-HTTP MCP server whose client is already connected
- **WHEN** a tool of that server is called
- **THEN** the server receives exactly one request, the `tools/call`

#### Scenario: Discovery warms the client for the first call

- **WHEN** tool discovery has listed a server's tools and an agent then calls one of them under the same headers
- **THEN** the call reuses the discovery client without negotiating again

#### Scenario: Different identities do not share a session

- **WHEN** two calls to the same HTTP server carry different Authorization overrides, different bridge peers or different session labels
- **THEN** each is sent on its own client (and, on a pre-2026 connection, its own session), with its own headers

#### Scenario: SSE calls get their own client

- **WHEN** a tool of an SSE server is called twice
- **THEN** each call connects its own client, keeps its event stream until it completes, and succeeds

#### Scenario: A 2026-07-28 client holds no session

- **GIVEN** a warm HTTP client of a server spoken to in revision 2026-07-28
- **WHEN** a tool of that server is called
- **THEN** the server receives exactly one request, the `tools/call`, and it carries no session id

#### Scenario: Follow-up requests reuse the call's client

- **WHEN** a call is answered with a task and the task is polled
- **THEN** each `tasks/get` is sent on the client of the call's connection identity, without negotiating again

#### Scenario: A client of another identity on a known 2026-07-28 server

- **GIVEN** a server already remembered as a 2026-07-28 server
- **WHEN** a call under another Authorization override connects a new client
- **THEN** that client sends one `server/discover` and no `tools/list` before the call

### Requirement: Clients whose session or process is gone are replaced

A call on a pre-2026 connection that fails because the server terminated its session (HTTP 404, `ErrSessionTerminated`), and a call on any connection whose request could not be written to a stdio server that has exited, SHALL evict that client and SHALL be retried once on a freshly connected client, because the request provably did not execute.

#### Scenario: Session terminated by the server

**Background for all scenarios in this requirement**

The client SHALL be evicted without retrying when a call fails with any other transport error, with its per-call timeout (enforced even while the transport is blocked writing the request), or — for an HTTP client on a pre-2026 connection — with a JSON-RPC error whose code is not one of the standard method-not-found, invalid-params, internal-error, request-interrupted or resource-not-found codes, which is how a server rejects a session it no longer knows. A stdio client SHALL also be evicted when its caller abandons a call mid-flight, so the server stops working on the abandoned request once its other calls finish. An evicted client SHALL NOT be handed to new callers; calls already running on it SHALL complete, and it SHALL be closed when the last of them finishes.

A 2026-07-28 connection has no session to lose. On it a JSON-RPC error answer SHALL never evict the client, and an HTTP 404 SHALL be the server's method-not-found answer: the caller receives it as that error, the client stays pooled and the request SHALL NOT be sent again.

Tool discovery (`tools/list`) on a pooled client SHALL follow the same eviction rules, judged against the registry's lifetime rather than the fetch's own budget, so a fetch that times out evicts the client. Because `tools/list` has no side effects, a discovery fetch whose client is evicted SHALL be retried once on a fresh client while its budget lasts.

**Example**

- **GIVEN** a warm HTTP client on a pre-2026 connection whose session the server has dropped
- **WHEN** a tool is called and the server answers 404
- **THEN** a new client is initialized, the call is sent once more, and its result is returned

#### Scenario: Stdio server died between calls

- **GIVEN** a pooled stdio server whose process has exited
- **WHEN** one of its tools is called
- **THEN** the call is sent to a newly spawned process and succeeds

#### Scenario: A timed-out call is not retried

- **WHEN** a tool call exceeds its per-call timeout
- **THEN** the agent receives the timeout error, the client is evicted, and the call is not sent again

#### Scenario: An unknown session reported as a JSON-RPC error

- **GIVEN** an HTTP server on a pre-2026 connection that answers requests on a session it no longer knows with HTTP 400 and a JSON-RPC error with code -32000
- **WHEN** a tool is called on the stale client
- **THEN** the agent receives the error, the client is evicted, and the next call connects a new session

#### Scenario: An abandoned stdio call stops the server's work

- **WHEN** the agent abandons a call to a stdio server mid-flight
- **THEN** the client is evicted and the server process is stopped once no other call is using it

#### Scenario: Discovery on a stale client

- **GIVEN** a pooled client whose stdio process has exited or whose HTTP session the server has dropped
- **WHEN** an agent's tool-set resolution lists that server's tools
- **THEN** the listing is retried once on a fresh client and the server's tools are returned

#### Scenario: An error answer on a 2026-07-28 connection

- **GIVEN** a server spoken to in revision 2026-07-28
- **WHEN** it answers a call with JSON-RPC error `-32000`
- **THEN** the caller receives the error and the client stays pooled

#### Scenario: An unknown method on a 2026-07-28 HTTP connection

- **GIVEN** a server spoken to in revision 2026-07-28 over HTTP
- **WHEN** it answers a request with status 404 and JSON-RPC error `-32601`
- **THEN** the caller receives a method-not-found error, the client stays pooled, and the server received that request once

## ADDED Requirements

### Requirement: An open event stream holds its client

An open `events/stream` request to an HTTP server SHALL run on a pooled client kept for event streams of its connection identity and SHALL count as a request in progress on it, so that the client is not closed as idle and a tool call's timeout never ends the stream. When the server is reconnected, or the stream's client is replaced, the stream SHALL be ended and opened again on a fresh client. At shutdown every stream SHALL end within the shutdown budget.

#### Scenario: Idle sweep

- **GIVEN** a client whose only activity for longer than its idle timeout is an open event stream
- **WHEN** the pool looks for idle clients
- **THEN** the client is kept

#### Scenario: A tool call times out

- **WHEN** a tool call to an HTTP server times out and its client is evicted while an event stream of the same identity is open
- **THEN** the stream stays open and no `events/stream` request is sent because of the timeout

#### Scenario: Stdio server replaced

- **WHEN** the one process of a stdio server is stopped because a call was abandoned, while an event stream is open on it
- **THEN** the stream is opened again on the newly spawned process, from its cursor

#### Scenario: Server reconnected

- **WHEN** a server with an open event stream is reconnected
- **THEN** the stream is closed, and a new `events/stream` with the last cursor is sent on a newly connected client

#### Scenario: Shutdown

- **WHEN** the application shuts down with open streams
- **THEN** every stream is closed and its client closes within the shutdown budget
