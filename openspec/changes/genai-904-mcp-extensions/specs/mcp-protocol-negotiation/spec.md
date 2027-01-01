# Spec Delta

## Purpose

Decides which MCP protocol revision each configured server is spoken to in, which optional extensions are in use with it, what the client declares about itself and how each default is switched off, so that servers of the 2026-07-28 revision and servers of earlier revisions both work from one configuration.

## ADDED Requirements

### Requirement: A server is tried with the 2026-07-28 revision first

When the era setting that applies to a server is `auto`, which is the default, the client SHALL first address a `stdio` or `http` server with a `server/discover` probe in revision 2026-07-28 and SHALL choose the era from the answer: the 2026-07-28 revision when the answer shares a 2026 revision with the client, the pre-2026 `initialize` handshake when the answer shows a pre-2026 server. An `sse` server SHALL always use the handshake.

#### Scenario: Modern server

- **WHEN** a server answers `server/discover` with supported version `2026-07-28`
- **THEN** every later request to it carries its protocol version in `_meta` and no `initialize` is sent

#### Scenario: Pre-2026 stdio server

- **WHEN** a stdio server answers `server/discover` with method-not-found, or does not answer it within the probe's share of the connect budget
- **THEN** the client sends `initialize`, lists the server's tools and calls them as before this change

#### Scenario: Pre-2026 HTTP server

- **WHEN** an HTTP server answers the probe with status 400, 404 or 405 and no JSON-RPC error body, or with a JSON-RPC error that is none of `-32020`, `-32021` and `-32022`
- **THEN** the client falls back to `initialize` on the same URL and the server's tools work as before

#### Scenario: Stdio server that exits on the probe

- **WHEN** a stdio server's process exits when it receives a request before `initialize`
- **THEN** the process is started once more, `initialize` is sent with no probe before it, and the server's tools work as before

#### Scenario: Legacy SSE transport

- **WHEN** a server is configured with `type: "sse"`
- **THEN** no modern request is sent to it

### Requirement: The era is decided from the versions a server lists

When a discovery result, or an unsupported-version error (`-32022`), lists no 2026 revision the client speaks but lists a pre-2026 revision it speaks, the client SHALL send `initialize` on the same transport and use the server as a pre-2026 server. Only when no listed revision is shared SHALL the server be reported as failed.

#### Scenario: Discovery lists only pre-2026 versions

- **WHEN** a server answers `server/discover` with `supportedVersions` that hold `2025-06-18` and no 2026 revision
- **THEN** the client sends `initialize`, the server's tools work as before this change, and a tasks or events extension that the server advertises reports `needs 2026-07-28`

#### Scenario: Version error lists only pre-2026 versions

- **WHEN** a server answers the probe with `-32022` whose `supported` list holds only pre-2026 revisions
- **THEN** the client sends `initialize` on the same transport and the server's tools work as before this change

#### Scenario: No shared version

- **WHEN** the listed versions hold none the client speaks, in either era
- **THEN** the server is reported as failed with the versions it listed, and no `initialize` is sent

#### Scenario: A later request is rejected with pre-2026 versions only

- **WHEN** a server used in revision 2026-07-28 answers a request with `-32022` whose `supported` list holds only pre-2026 revisions
- **THEN** the client forgets the era, connects a new client by the handshake and sends that request once more on it

### Requirement: A probe answer that says nothing about the era is not remembered

A probe answered with HTTP 401, 403, 408 or 429, or ended by a network error or a cancellation, SHALL fail the connect without choosing an era. A probe answered with HTTP 5xx, or not answered over HTTP within its share of the connect budget, SHALL be followed by `initialize` for that client only. In neither case SHALL an era be remembered: the next connect SHALL probe again.

#### Scenario: Probe unauthorized

- **GIVEN** a dual-era server whose discovery at boot is answered with HTTP 401, because the run's credentials do not exist yet
- **WHEN** a later connect carries valid credentials
- **THEN** that connect probes again and the server is used in revision 2026-07-28

#### Scenario: Server error on the probe

- **WHEN** a pre-2026 server answers the probe with HTTP 500 and then answers `initialize`
- **THEN** its tools work for that client, and the next client connected to it probes again

### Requirement: The protocol era can be pinned per server

`mcpServers.<name>.protocol` SHALL accept `auto`, `modern` and `legacy`, matched exactly. `modern` SHALL never send `initialize`: a server that does not speak 2026-07-28 is reported as failed. `legacy` SHALL never send a modern request. Any other value SHALL be refused when the configuration loads. `modern` on an `sse` server SHALL be refused at load. An entry that leaves `protocol` unset SHALL take the global era setting.

#### Scenario: Pinned legacy

- **WHEN** a dual-era server is configured with `protocol: "legacy"`
- **THEN** the client sends `initialize` and no `server/discover`

#### Scenario: Pinned modern against an old server

- **WHEN** a server that only speaks the handshake, or one that lists only pre-2026 versions, is configured with `protocol: "modern"`
- **THEN** the server contributes no tools, no `initialize` is sent and its status names the protocol mismatch

#### Scenario: Unknown value

- **WHEN** the configuration sets `protocol: "2026"`
- **THEN** loading fails with an error naming the server and the accepted values

### Requirement: Probing can be switched off for every server

The global era setting SHALL be the environment variable `OPENCODE_MCP_PROTOCOL` when it is set, else the top-level key `mcp.protocol`, else `auto`. It SHALL accept `auto` and `legacy`, matched exactly, and any other value SHALL be refused when the configuration loads. It SHALL apply to every server whose entry leaves `protocol` unset; an entry that sets `protocol` SHALL keep its own value.

#### Scenario: Variable set to legacy

- **WHEN** a process starts with `OPENCODE_MCP_PROTOCOL=legacy` and two entries that set no `protocol`
- **THEN** both servers receive `initialize` and neither receives `server/discover`

#### Scenario: Variable wins over the key

- **WHEN** the configuration sets `mcp.protocol: "legacy"` and the process starts with `OPENCODE_MCP_PROTOCOL=auto`
- **THEN** servers whose entries set no `protocol` are probed

#### Scenario: Entry keeps its own value

- **WHEN** the global setting is `legacy` and one entry sets `protocol: "modern"`
- **THEN** that server is spoken to in revision 2026-07-28 and no `initialize` is sent to it

#### Scenario: Unknown global value

- **WHEN** the configuration sets `mcp.protocol: "modern"`, or the variable holds a value other than `auto` and `legacy`
- **THEN** loading fails with an error naming the setting and the accepted values

### Requirement: A stdio server that reacts badly to the probe is not asked again for 7 days

When a `stdio` server did not answer the probe within its share of the connect budget, or its process exited on the probe, and the handshake then succeeded, the client SHALL store that result in the data directory, keyed by the server's name and launch configuration. For 7 days a connect to that server SHALL send `initialize` with no probe. The stored result SHALL NOT be used for an entry that sets `protocol`, and SHALL be removed by a reconnect and by a discovery result that arrives late.

#### Scenario: Next start

- **WHEN** a stdio server ignored the probe in one process, and a new process connects to it a day later
- **THEN** the new process sends `initialize` at once, with no probe before it

#### Scenario: After 7 days

- **WHEN** a new process connects to that server eight days after the result was stored
- **THEN** the server is probed again

#### Scenario: Entry asks for a probe

- **WHEN** the entry of that server sets `protocol: "auto"`
- **THEN** the server is probed in every process, whatever is stored

#### Scenario: Reconnect

- **WHEN** the server is reconnected from the MCP view after it was upgraded
- **THEN** the stored result is removed, the server is probed, and it is used in revision 2026-07-28

#### Scenario: Launch configuration changed

- **WHEN** the entry's `command` or `args` change
- **THEN** the stored result does not apply and the server is probed

#### Scenario: Probe answered at once

- **WHEN** a stdio server answers the probe with method-not-found
- **THEN** nothing is stored and the next process probes again

#### Scenario: HTTP server

- **WHEN** an HTTP server does not answer the probe within its share
- **THEN** nothing is stored

### Requirement: The era of a server is remembered

The era SHALL be remembered for a server only after the first exchange in that era succeeded, and SHALL then be reused for every later connection to that server in the process, under any connection identity, without probing again. The memory SHALL be dropped when the server is reconnected or reconfigured, and when an answer shows the remembered era is wrong.

#### Scenario: Second identity

- **WHEN** a server was found to be pre-2026 and a call under another Authorization override connects a new client
- **THEN** that client sends `initialize` without a modern probe first

#### Scenario: Server upgraded in place

- **WHEN** a server remembered as pre-2026 is reconnected from the MCP view after it was upgraded
- **THEN** it is probed again and used in the 2026-07-28 revision

#### Scenario: Probe answered late

- **GIVEN** a dual-era stdio server that is still starting when the probe's share of the connect budget ends, so the client sent `initialize`
- **WHEN** the server's discovery result arrives afterwards
- **THEN** the server is remembered as a 2026-07-28 server, the handshake client is retired once its calls finished, and the next client uses revision 2026-07-28

### Requirement: A version mismatch is renegotiated once

When a modern server answers a request with `UnsupportedProtocolVersionError` (`-32022`) and lists a 2026 revision the client also speaks, the client SHALL retry that request once at the highest such revision and use it for later requests, with the `MCP-Protocol-Version` header and the `_meta` version equal. A second such answer to the same request SHALL be returned as the error.

#### Scenario: Common version exists

- **GIVEN** a test that makes the client and the server share a second 2026 revision
- **WHEN** the error lists that revision
- **THEN** the request is sent once more with it, in `_meta` and in the header alike, and later requests use it

#### Scenario: Repeated mismatch

- **WHEN** the retried request is answered with `-32022` again
- **THEN** the caller receives that error and no third request is sent

### Requirement: Modern requests describe the client

Every request on a modern connection SHALL carry the protocol version, the client name `opencode` with its version, and the client capabilities in `_meta`. Over HTTP it SHALL also carry `MCP-Protocol-Version` and `Mcp-Method`, and `Mcp-Name` on `tools/call` (the tool name), `resources/read` (the URI), `tasks/get`, `tasks/update` and `tasks/cancel` (the task id), and `events/poll` and `events/stream` (the event name). No request SHALL carry a session id.

#### Scenario: Tool call over HTTP

- **WHEN** a tool `lookup` of a modern HTTP server is called
- **THEN** the request has `Mcp-Method: tools/call`, `Mcp-Name: lookup`, the three `_meta` entries and no `Mcp-Session-Id`

#### Scenario: Skill file read

- **WHEN** a file of a served skill is read from a modern HTTP server
- **THEN** the `resources/read` request carries the file's URI in `Mcp-Name`

#### Scenario: Task poll

- **WHEN** a followed task is polled on a modern HTTP server
- **THEN** the `tasks/get` request carries the task id in `Mcp-Name`

### Requirement: Every request names the client the same way

The `server/discover` probe SHALL carry the same client name, version and capabilities in `_meta` as every other request on a 2026-07-28 connection. Every HTTP request, in either era, SHALL carry a `User-Agent` header whose first product is `opencode/<version>`, unless the entry's `headers` set a `User-Agent`. A server SHALL thus see one client name from a process, whichever era each of its connections ends in.

#### Scenario: Probe

- **WHEN** the client probes a server
- **THEN** the `server/discover` request carries the client name `opencode` in `_meta`

#### Scenario: Handshake over HTTP

- **WHEN** the client connects to a pre-2026 HTTP server
- **THEN** `initialize` and every later request carry `User-Agent: opencode/<version>`

#### Scenario: Mixed eras in one process

- **WHEN** one client of a process ends on the handshake after a probe answered with HTTP 500, and another client of the same process is connected in revision 2026-07-28
- **THEN** the server reads the name `opencode` from the `User-Agent` of the first and from `_meta` of the second

#### Scenario: Header set by the entry

- **WHEN** the entry's `headers` set `User-Agent`
- **THEN** that value is sent unchanged

#### Scenario: Request that ends a session

- **WHEN** a client of a pre-2026 HTTP server is closed
- **THEN** the request that ends its session carries the session id, the revision and the same `User-Agent` as the client's other requests, and no other header of the entry, as before this change

### Requirement: Header values are encoded as the transport requires

A value placed in `Mcp-Name` or in an `Mcp-Param-*` header SHALL be rendered from the request body value — a string as it is, an integer in decimal, a boolean as `true` or `false` — and SHALL use the Base64 sentinel form when it holds a character outside printable ASCII, begins or ends with whitespace, or itself looks like the sentinel form. A null or absent argument SHALL send no header.

#### Scenario: Name outside ASCII

- **WHEN** a resource URI with a non-ASCII character is read
- **THEN** `Mcp-Name` carries it as `=?base64?…?=` and the server's comparison with the body succeeds

#### Scenario: Value that looks like the sentinel

- **WHEN** an annotated argument's value starts with `=?base64?` and ends with `?=`
- **THEN** the header carries that value Base64-encoded in the sentinel form

#### Scenario: Null argument

- **WHEN** an annotated argument is null or absent from the call
- **THEN** the request carries no header for it

### Requirement: Tool arguments annotated for headers are mirrored

On a modern HTTP connection every `tools/call` SHALL mirror the arguments its tool's input schema annotates with `x-mcp-header` into `Mcp-Param-*` headers, under whichever connection identity the call is made. A tool whose annotations are invalid SHALL be left out of the catalog with a warning. A call rejected with `-32020` SHALL make the client list the server's tools again and retry the call once.

#### Scenario: Annotated argument

- **WHEN** a tool's input schema marks `region` with `x-mcp-header: "Region"` and the call sets `region` to `eu`
- **THEN** the request carries `Mcp-Param-Region: eu`

#### Scenario: Call under another identity

- **WHEN** that tool is called under an Authorization override, on a client that never listed the server's tools
- **THEN** the request carries the same `Mcp-Param-Region` header

#### Scenario: Invalid annotation

- **WHEN** a tool definition annotates an object-typed property with `x-mcp-header`
- **THEN** that tool is not offered to any agent and a warning names it

#### Scenario: Header mismatch

- **WHEN** a call is answered with `-32020` because the server's schema changed
- **THEN** the client sends `tools/list` once, retries the call once with headers from the new schema, and the agent's tool definitions stay as they were

### Requirement: Tasks and skills are used where a server offers them

The tasks and the skills extension SHALL be used with a server that advertises the extension's identifier with a `revision` the client knows, unless a switch turns it off: `mcpServers.<name>.extensions.<ext>.enabled`, or `mcp.extensions.<ext>` for an entry that does not set `enabled`. The tasks extension SHALL also need a 2026-07-28 connection; the skills extension SHALL NOT. The events extension SHALL be used only for an entry that declares a subscription (see `mcp-event-subscriptions`).

#### Scenario: Server offers tasks, entry sets nothing

- **WHEN** a 2026-07-28 server advertises `io.modelcontextprotocol/tasks` and its entry has no `extensions` block
- **THEN** its `tools/call` requests declare the extension and the status reports `tasks` as `on`

#### Scenario: Not advertised

- **WHEN** a server's capabilities do not list the tasks extension
- **THEN** no request to it declares the extension, no `tasks/*` request is sent and the status reports `tasks` as `not offered`

#### Scenario: Switched off for one server

- **WHEN** an entry sets `extensions.tasks.enabled: false` for a server that advertises tasks
- **THEN** no request to it declares the extension and the status reports `tasks` as `off`, switched off for the server

#### Scenario: Switched off for all servers

- **WHEN** the configuration sets `mcp.extensions.tasks: false`, one entry sets `extensions.tasks.enabled: true` and another sets nothing
- **THEN** the tasks extension is in use with the first server only

#### Scenario: Tasks advertised on a pre-2026 connection

- **WHEN** a server that speaks only the handshake lists the tasks extension in the capabilities of its `initialize` result
- **THEN** its tools work as before and the status reports that the extension needs revision 2026-07-28

#### Scenario: Skills on a pre-2026 server

- **WHEN** a server lists the skills extension in the capabilities of its `initialize` result and no switch turns skills off
- **THEN** the status reports `skills` as `on`, and the server's skills are listed and can be loaded

#### Scenario: Events without a subscription

- **WHEN** a server advertises the events extension and its entry declares no subscription
- **THEN** no `events/*` request is sent and the status reports `events` as `off`, with the reason that no subscription is declared

### Requirement: An unknown extension revision disables that extension

When a server's settings for an extension that no switch turned off carry a `revision` the client does not know, the client SHALL NOT use that extension with that server, SHALL keep using the server's tools and its other extensions, and SHALL report the extension as disabled with the revision it saw.

#### Scenario: Newer events revision

- **WHEN** a server advertises the events extension with `revision: "2"` and the client knows only the initial revision
- **THEN** no subscription is opened for that server, its tools stay available, and its status reports `events` as `unknown revision`, naming revision `2`

#### Scenario: Absent revision

- **WHEN** the settings object carries no `revision`
- **THEN** it is treated as the initial revision and the extension is used

### Requirement: An extension is declared only on requests that use it

On a 2026-07-28 connection the client SHALL declare an extension in a request's client capabilities only as follows: the tasks extension on `tools/call` requests other than composition children while it is in use, and on every `tasks/*` request for a task the client follows; the events extension on `events/*` requests; the skills extension on `skills/*` requests and on the resource reads of a skill load. On a pre-2026 connection no request SHALL carry a declaration.

#### Scenario: Tool call to a server without tasks

- **WHEN** a tool is called on a server whose tasks extension is not in use
- **THEN** the request's client capabilities list no extension and the server cannot answer with a task

#### Scenario: Discovery

- **WHEN** the client lists a server's tools
- **THEN** that request declares no extension

#### Scenario: Extension switched off during a follow-up

- **WHEN** an entry's `extensions.tasks.enabled` is set to `false` while a task of that server is followed
- **THEN** the remaining `tasks/get` and `tasks/cancel` requests for that task still declare the tasks extension

### Requirement: The client offers no elicitation, sampling or roots

The client SHALL NOT declare the elicitation, sampling or roots capabilities in either era. A request whose result is `resultType: "input_required"` SHALL be sent exactly once and SHALL be returned as an error that says the server asked for input this client does not provide.

#### Scenario: Server asks for input on a plain call

- **WHEN** a modern server answers `tools/call` with `resultType: "input_required"`
- **THEN** the model receives an error result naming the tool, and the server received exactly one `tools/call`

#### Scenario: Server asks for input on a skill file read

- **WHEN** a modern server answers the `resources/read` of a skill load with `resultType: "input_required"`
- **THEN** the load fails with that error and the server received exactly one `resources/read`

### Requirement: A tool result of an unknown kind is an error

A `tools/call` result whose `resultType` is absent or `complete` SHALL be handled as a result, one with `task` as a task answer and one with `input_required` as a declined input request. Any other value SHALL be returned to the model as a tool error that names the value, never as an empty success.

#### Scenario: Unknown result type

- **WHEN** a server answers `tools/call` with `resultType: "partial"`
- **THEN** the model receives an error result naming `partial` and the tool

### Requirement: A missing-capability answer names the setting

A `tools/call` answered with `-32021` SHALL be returned to the model as a tool error that names the capability the server requires. When that capability is an extension this client supports and a setting switched it off, the error SHALL also name that setting.

#### Scenario: Server requires the tasks extension

- **WHEN** a server answers a call with `-32021` naming `io.modelcontextprotocol/tasks` and the entry sets `extensions.tasks.enabled: false`
- **THEN** the error result names that capability and `extensions.tasks.enabled`

#### Scenario: Switched off for all servers

- **WHEN** the same answer arrives while `mcp.extensions.tasks` is `false` and the entry sets nothing
- **THEN** the error result names that capability and `mcp.extensions.tasks`

### Requirement: Negotiation results are reported

`GET /mcp/status` SHALL report, for each server whose last discovery completed without error, status `connected` — whether or not it offers a tool — the protocol version in use and, for each extension, one of `on`, `off` with its reason, `not offered`, `needs 2026-07-28` (tasks and events), `unknown revision` or `listing failed` with the error (events and skills). The values SHALL outlive the tool catalog's cache and SHALL be logged once per server when discovery completes.

#### Scenario: Status of a modern server

- **WHEN** a client requests `GET /mcp/status` after discovery of a modern server that advertises tasks
- **THEN** the server's entry has `status: "connected"`, `protocol: "2026-07-28"` and `extensions.tasks.state: "on"`

#### Scenario: Extension switched off

- **WHEN** the configuration sets `mcp.extensions.skills: false` and a server advertises skills
- **THEN** the entry reports `skills` as `off` with the reason that it is switched off for all servers

#### Scenario: Catalog cache expired

- **WHEN** `GET /mcp/status` is requested after a server's tool catalog expired from the cache and before it was fetched again
- **THEN** the entry still reports the protocol version and extension states of the last discovery

#### Scenario: Listing failed

- **WHEN** `GET /mcp/status` is requested for a server whose discovery listed its tools and got a JSON-RPC error for `events/list`
- **THEN** the entry has `status: "connected"` and `extensions.events.state: "listing failed"`, with a reason that holds the error's code and message, and `GET /mcp` reports the server as `connected`

### Requirement: `GET /mcp` keeps its response shape

`GET /mcp` SHALL answer, as before this change, with one object per configured server that holds the single member `status`, a string with one of the values `connected`, `disabled` and `failed`. No member SHALL be added to it. A server whose last discovery completed without error SHALL report `connected` whether or not it offers a tool.

#### Scenario: Existing consumers

- **WHEN** a consumer decodes `GET /mcp` as a map of server names to maps of strings, with servers that use the 2026-07-28 revision and extensions among them
- **THEN** decoding succeeds and each entry holds `status` and nothing else

#### Scenario: Server without tools

- **WHEN** discovery of a server that offers events and no tools completed without error
- **THEN** its status is `connected` on both paths and it can be reconnected from the MCP view

### Requirement: Existing server entries keep working

A server entry that sets none of `protocol`, `instructions`, `extensions` and `sessionIdentity` SHALL keep its tools, tool names, timeouts, output cap, header layering and client reuse. A pre-2026 server SHALL receive the same requests as before this change apart from the `User-Agent` header, with `initialize` still asking for version `2025-06-18`, preceded by a discovery probe only while its era is neither remembered nor stored.

#### Scenario: Pre-2026 server, unchanged entry

- **WHEN** an unchanged entry points at a server that speaks only the handshake
- **THEN** its tools are listed and called as before, and it receives one `server/discover` probe followed by an `initialize` that asks for `2025-06-18`

#### Scenario: Second connection to the same server

- **WHEN** a second client is connected to that server later in the process
- **THEN** it sends `initialize` with no probe before it

#### Scenario: Server that answers the probe with pre-2026 versions

- **WHEN** an unchanged entry points at a server that answers a 2026-07-28 request by listing only pre-2026 versions
- **THEN** its tools are listed and called as before this change

#### Scenario: Server that refuses with a JSON-RPC error on HTTP 200

- **WHEN** a server answers the probe and the handshake that follows with HTTP 200 and a JSON-RPC error that says why the request is refused
- **THEN** the server is reported as failed with that error's code and message, and no era is remembered for it

#### Scenario: Server that starts to offer tasks

- **WHEN** a 2026-07-28 server behind an unchanged entry starts to advertise the tasks extension and answers a call with a task
- **THEN** the call returns an acknowledgement and the task is followed, with no change to the entry

### Requirement: The published schema describes every MCP server field

The configuration schema SHALL list `stdio`, `sse` and `http` for `mcpServers.<name>.type`, SHALL require `command` only for a `stdio` server and `url` for an `sse` or `http` server, and SHALL describe `protocol`, `instructions`, `extensions`, `sessionIdentity` and the top-level `mcp` block with their types, defaults and accepted values. The loader SHALL keep running an entry with an unrecognised `type` as a `stdio` server, as before this change, and SHALL log a warning naming the server.

#### Scenario: HTTP entry validates

- **WHEN** a configuration with `{"type": "http", "url": "https://mcp.example.invalid/mcp"}` and no `command` is checked against the schema
- **THEN** it is valid

#### Scenario: Schema and loader agree

- **WHEN** the schema tests probe `mcpServers.<name>.protocol`, `mcp.protocol` and a subscription's `unrouted` with values outside their enums
- **THEN** every value the loader accepts is in the enum and every enum value is accepted

#### Scenario: Unrecognised type

- **WHEN** an existing entry sets `type: "local"` with a `command`
- **THEN** the configuration loads, the server runs over stdio as before, and a warning names the server and the value
