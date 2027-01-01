# Spec Delta

## ADDED Requirements

### Requirement: The MCP view shows protocol, extensions and subscriptions
For each server the MCP view SHALL show the protocol revision in use, the state of each extension with the reason when it is not on, the number of skill entries the listing dropped, the server's event types, and each configured subscription with its delivery mode, the state of the process's subscriber and the deliveries it holds. It SHALL show the selected session's session value on a server with a session identity. Reconnect SHALL negotiate the server again and restart its subscribers.
#### Scenario: Modern server with a subscription
- **WHEN** a user opens the MCP view in a process that holds a push subscription
- **THEN** the server shows `2026-07-28`, `events: on`, and the subscription as `streaming`
#### Scenario: Extension not in use
- **WHEN** a server advertises an events revision the client does not know
- **THEN** the view shows `events: unknown revision` with the revision the server sent, and the server's tools stay listed
#### Scenario: Pre-2026 server
- **WHEN** a server speaks only the handshake
- **THEN** the view shows its negotiated revision, and tasks and events as needing revision 2026-07-28 when the server advertises them
#### Scenario: Reconnect
- **WHEN** the user reconnects a server with an open event stream
- **THEN** the stream is closed and opened again on the new connection from its cursor
#### Scenario: Server without tools
- **WHEN** a server offers event types and no tools and its discovery completed
- **THEN** the view shows it as connected, with its event types, and lets the user reconnect it
#### Scenario: Delivery held back
- **WHEN** the subscriber holds a delivery because no session's agent may use the server
- **THEN** the subscription shows one held delivery with that reason
#### Scenario: Paused subscriber
- **WHEN** a subscriber is paused by `maxUnattendedTurns`
- **THEN** the subscription shows `paused` with the number of turns that its events started and the time at which delivery resumes
#### Scenario: Extension switched off
- **WHEN** a server advertises skills and `mcp.extensions.skills` is `false`
- **THEN** the view shows `skills: off` with the reason that it is switched off for all servers
#### Scenario: Session value
- **WHEN** the selected session has called a server that declares a session identity
- **THEN** the view shows the value that session's requests carry
