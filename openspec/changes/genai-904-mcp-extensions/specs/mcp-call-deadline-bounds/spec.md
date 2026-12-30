# Spec Delta

## MODIFIED Requirements

### Requirement: The MCP handshake is bounded

When connecting an MCP client — on its first use for a connection identity, or after the previous client was evicted — the system SHALL bound the protocol handshake
(discovery probe plus `Initialize`) with an explicit deadline of `mcpInitTimeout`, independent of and
in addition to the per-call tool-invocation budget (`callToolTimeoutSeconds` /
`mcpCallToolTimeout`). The handshake deadline SHALL NOT be configurable per server. A call on an already-connected client performs no handshake.

#### Scenario: Handshake that never returns fails within the budget

**Background for all scenarios in this requirement**

On handshake deadline expiry the system SHALL return a tool error — not a Go error —
whose text names the tool, states that the MCP server did not complete its handshake,
names the elapsed budget, and advises trying a different approach or skipping the step.
The response MUST NOT terminate the agent turn.

When the surrounding context is already cancelled, the returned error SHALL reflect
that upstream cause rather than attributing the failure to the handshake budget.

**Example**

- **GIVEN** an MCP server whose transport starts successfully but which never responds
  to `Initialize`
- **WHEN** an agent invokes one of that server's tools
- **THEN** the tool call fails within `mcpInitTimeout` rather than blocking
- **AND** the agent receives a tool error naming the tool and the elapsed budget
- **AND** the agent turn continues so the model can choose another approach

#### Scenario: Handshake budget is not attributed on upstream cancellation

- **GIVEN** an MCP tool call is waiting for its client's handshake
- **WHEN** the surrounding context is cancelled before the handshake budget elapses
- **THEN** the returned tool error reflects the upstream cancellation
- **AND** it does not claim the handshake budget was exceeded

#### Scenario: Handshake budget does not consume the tool-call budget

- **GIVEN** an MCP server that completes its handshake promptly and then runs a tool
  for longer than `mcpInitTimeout` but less than its resolved tool-call timeout
- **WHEN** the tool is invoked
- **THEN** the call succeeds
- **AND** the handshake deadline does not curtail the tool invocation

#### Scenario: Probe and handshake share one deadline

- **GIVEN** a pre-2026 server that answers the discovery probe with an error after 5 seconds and never answers `Initialize`
- **WHEN** an agent invokes one of that server's tools
- **THEN** the tool call fails `mcpInitTimeout` after the connect began, not `mcpInitTimeout` after the probe ended

## ADDED Requirements

### Requirement: An unanswered discovery probe leaves time for the handshake

A discovery probe that gets no answer SHALL use at most a third of `mcpInitTimeout` before the client stops waiting for it and starts the `Initialize` exchange, so that a pre-2026 server which ignores requests sent before `Initialize` still connects within the deadline. A server whose era is remembered, or for which a probe result is stored (see `mcp-protocol-negotiation`), SHALL be connected without a probe. Servers SHALL be connected concurrently, so one server's probe delays no other.

#### Scenario: Probe is never answered

- **GIVEN** a pre-2026 stdio server that ignores every request sent before `Initialize`
- **WHEN** an agent invokes one of its tools for the first time
- **THEN** the client stops waiting for the probe after at most a third of `mcpInitTimeout`
- **AND** `Initialize` completes within the rest of the deadline and the call succeeds

#### Scenario: Remembered era needs no probe

- **GIVEN** a server already known to be pre-2026
- **WHEN** a client is connected for it under another connection identity
- **THEN** no probe is sent and the whole deadline is available to `Initialize`

#### Scenario: What a hanging stdio server costs

- **GIVEN** a pre-2026 stdio server that ignores every request sent before `Initialize`, next to a second server that answers at once, and the default `mcpInitTimeout` of 30 seconds
- **WHEN** a process resolves an agent's toolset for the first time
- **THEN** the first server's tools are available after at most 10 seconds of waiting for the probe plus its handshake
- **AND** the second server's tools were available without that wait

#### Scenario: Stored probe result needs no probe

- **GIVEN** a stdio server for which a probe result was stored less than 7 days ago
- **WHEN** a new process connects to it
- **THEN** no probe is sent and the whole deadline is available to `Initialize`

#### Scenario: Probe answered with a server error

- **GIVEN** an HTTP server that answers the discovery probe with status 500 after 2 seconds
- **WHEN** an agent invokes one of its tools for the first time
- **THEN** `Initialize` is sent at once and has the rest of `mcpInitTimeout`, counted from the start of the connect
