# Spec Delta

## Purpose

Decides which MCP protocol revision each configured server is spoken to in, which optional extensions are in use with it, and what the client declares about itself, so that servers of the 2026-07-28 revision and servers of earlier revisions both work from one configuration.

## ADDED Requirements

### Requirement: A server is tried with the 2026-07-28 revision first

With `protocol` unset or `auto`, the client SHALL first address a `stdio` or `http` server with revision 2026-07-28 and SHALL fall back to the pre-2026 `initialize` handshake when the server does not answer as a 2026-07-28 server. A recognised 2026-07-28 error SHALL keep the connection modern. An `sse` server SHALL always use the handshake.

#### Scenario: Modern server

- **WHEN** a server answers `server/discover` with supported version `2026-07-28`
- **THEN** every later request to it carries its protocol version in `_meta` and no `initialize` is sent

#### Scenario: Pre-2026 stdio server

- **WHEN** a stdio server answers `server/discover` with method-not-found, or does not answer it within the probe's share of the connect budget
- **THEN** the client sends `initialize`, lists the server's tools and calls them as before this change

#### Scenario: Pre-2026 HTTP server

- **WHEN** an HTTP server answers the first modern request with a 4xx that carries no recognised 2026-07-28 error
- **THEN** the client falls back to `initialize` on the same URL and the server's tools work as before

#### Scenario: Legacy SSE transport

- **WHEN** a server is configured with `type: "sse"`
- **THEN** no modern request is sent to it

### Requirement: The protocol era can be pinned per server

`mcpServers.<name>.protocol` SHALL accept `auto`, `modern` and `legacy`, matched exactly. `modern` SHALL never send `initialize`: a server that does not speak 2026-07-28 is reported as failed. `legacy` SHALL never send a modern request. Any other value SHALL be refused when the configuration loads. `modern` on an `sse` server SHALL be refused at load.

#### Scenario: Pinned legacy

- **WHEN** a dual-era server is configured with `protocol: "legacy"`
- **THEN** the client sends `initialize` and no `server/discover`

#### Scenario: Pinned modern against an old server

- **WHEN** a server that only speaks the handshake is configured with `protocol: "modern"`
- **THEN** the server contributes no tools and its status names the protocol mismatch

#### Scenario: Unknown value

- **WHEN** the configuration sets `protocol: "2026"`
- **THEN** loading fails with an error naming the server and the accepted values

### Requirement: The era of a server is remembered

The era found for a server SHALL be reused for every later connection to that server in the process, under any connection identity, without probing again. The memory SHALL be dropped when the server is reconnected or reconfigured, and when a request shows the remembered era is wrong.

#### Scenario: Second identity

- **WHEN** a server was found to be pre-2026 and a call under another Authorization override connects a new client
- **THEN** that client sends `initialize` without a modern probe first

#### Scenario: Server upgraded in place

- **WHEN** a server remembered as pre-2026 is reconnected from the MCP view after it was upgraded
- **THEN** it is probed again and used in the 2026-07-28 revision

### Requirement: A version mismatch is renegotiated once

When a modern server answers a request with `UnsupportedProtocolVersionError` (`-32022`), the client SHALL retry that request once with the highest version both sides support. With no common modern version the client SHALL report the server as failed and SHALL NOT switch to the handshake.

#### Scenario: Common version exists

- **WHEN** the error lists a supported version the client also supports
- **THEN** the request is sent once more with that version and later requests use it

#### Scenario: No common version

- **WHEN** the error lists only versions the client does not support
- **THEN** the call returns a tool error naming the versions and no `initialize` is sent

### Requirement: Modern requests describe the client

Every request on a modern connection SHALL carry the protocol version, the client name `opencode` with its version, and the client capabilities in `_meta`. Over HTTP it SHALL also carry the `MCP-Protocol-Version` and `Mcp-Method` headers, and `Mcp-Name` for a request that names a tool, a task or an event. No request SHALL carry a session id.

#### Scenario: Tool call over HTTP

- **WHEN** a tool `lookup` of a modern HTTP server is called
- **THEN** the request has `Mcp-Method: tools/call`, `Mcp-Name: lookup`, the three `_meta` entries and no `Mcp-Session-Id`

### Requirement: Extensions are off unless the server entry enables them

`mcpServers.<name>.extensions` SHALL hold three optional blocks, `tasks`, `events` and `skills`, each with `enabled` (default `false`). An extension SHALL be used with a server only when its block is enabled, the connection is modern, the server advertises the extension's identifier in its capabilities, and the advertised `revision` is one the client knows.

#### Scenario: Not enabled

- **WHEN** a server advertises `io.modelcontextprotocol/tasks` and its entry has no `extensions` block
- **THEN** no request to it declares the extension and no `tasks/*`, `events/*` or `skills/*` request is sent

#### Scenario: Enabled but not advertised

- **WHEN** `extensions.events.enabled` is `true` and the server's capabilities do not list the events extension
- **THEN** no `events/*` request is sent and the server's status reports the extension as not offered

#### Scenario: Enabled on a pre-2026 server

- **WHEN** `extensions.tasks.enabled` is `true` and the server speaks only the handshake
- **THEN** its tools work as before and the status reports that the extension needs revision 2026-07-28

### Requirement: An unknown extension revision disables that extension

When a server's settings for an enabled extension carry a `revision` the client does not know, the client SHALL NOT use that extension with that server, SHALL keep using the server's tools and its other extensions, and SHALL report the extension as disabled with the revision it saw.

#### Scenario: Newer events revision

- **WHEN** a server advertises the events extension with `revision: "2"` and the client knows only the initial revision
- **THEN** no subscription is opened for that server, its tools stay available, and its status reports `events` as `unknown revision`, naming revision `2`

#### Scenario: Absent revision

- **WHEN** the settings object carries no `revision`
- **THEN** it is treated as the initial revision and the extension is used

### Requirement: An extension is declared only on requests that use it

The client SHALL declare an extension in the per-request client capabilities of a request only when that extension is in use with the server. The tasks extension SHALL be declared on `tasks/*` requests and on `tools/call` requests other than composition children, the events extension on `events/*` requests, and the skills extension on `skills/*` requests and on the resource reads of a skill load.

#### Scenario: Tool call to a server without tasks

- **WHEN** a tool is called on a server whose tasks extension is not in use
- **THEN** the request's client capabilities list no extension and the server cannot answer with a task

#### Scenario: Discovery

- **WHEN** the client lists a server's tools
- **THEN** that request declares no extension

### Requirement: The client offers no elicitation, sampling or roots

The client SHALL NOT declare the elicitation, sampling or roots capabilities in either era. A tool call whose result is `resultType: "input_required"` SHALL be returned to the model as a tool error that says the server asked for input this client does not provide, without retrying the call.

#### Scenario: Server asks for input on a plain call

- **WHEN** a modern server answers `tools/call` with `resultType: "input_required"`
- **THEN** the model receives an error result naming the tool, and the call is not sent again

### Requirement: Negotiation results are reported

`GET /mcp` SHALL report, for each connected server, the protocol version in use and, for each of the three extensions, one of `on`, `off` (not enabled), `not offered`, `needs 2026-07-28` or `unknown revision`, in addition to the existing `status`. The same values SHALL be logged once per server when discovery completes.

#### Scenario: Status of a modern server

- **WHEN** a client requests `GET /mcp` after discovery of a modern server with tasks enabled and advertised
- **THEN** the server's entry has `status: "connected"`, `protocol: "2026-07-28"` and `extensions.tasks: "on"`

#### Scenario: Existing consumers

- **WHEN** a consumer reads only `status` from `GET /mcp`
- **THEN** it sees the same values as before this change

### Requirement: Existing server entries keep working

A server entry that sets none of `protocol`, `instructions`, `extensions` and `sessionIdentity` SHALL keep its tools, tool names, timeouts, output cap, header layering and client reuse. A pre-2026 server SHALL receive the same requests as before this change, with `initialize` still asking for version `2025-06-18`, preceded by a discovery probe only while its era is not yet remembered.

#### Scenario: Pre-2026 server, unchanged entry

- **WHEN** an unchanged entry points at a server that speaks only the handshake
- **THEN** its tools are listed and called as before, and it receives one `server/discover` probe followed by an `initialize` that asks for `2025-06-18`

#### Scenario: Second connection to the same server

- **WHEN** a second client is connected to that server later in the process
- **THEN** it sends `initialize` with no probe before it

### Requirement: The published schema describes every MCP server field

The configuration schema SHALL list `stdio`, `sse` and `http` for `mcpServers.<name>.type`, SHALL require `command` only for a `stdio` server and `url` for an `sse` or `http` server, and SHALL describe `protocol`, `instructions`, `extensions` and `sessionIdentity` with their types, defaults and accepted values.

#### Scenario: HTTP entry validates

- **WHEN** a configuration with `{"type": "http", "url": "https://mcp.example.invalid/mcp"}` and no `command` is checked against the schema
- **THEN** it is valid

#### Scenario: Schema and loader agree

- **WHEN** the schema tests probe `protocol` and `type` with values outside their enums
- **THEN** every value the loader accepts is in the enum and every enum value is accepted
