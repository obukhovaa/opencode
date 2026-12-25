# Spec Delta

## ADDED Requirements

### Requirement: The MCP view shows protocol, extensions and subscriptions
For each server the MCP view SHALL show the protocol revision in use, the state of each extension with the reason when it is not on, the server's event types, and each configured subscription with its delivery mode and the state of the selected session's subscriber, including a paused state with the unattended-turn count. On a server with a session identity it SHALL show the selected session's label. Reconnect SHALL negotiate the server again and restart its subscribers from their cursors.
#### Scenario: Modern server with a subscription
- **WHEN** a user opens the MCP view for a session attached to a push subscription
- **THEN** the server shows `2026-07-28`, `events: on`, and the subscription as `streaming`
#### Scenario: Extension not in use
- **WHEN** a server advertises an events revision the client does not know
- **THEN** the view shows `events: unknown revision` with the revision the server sent, and the server's tools stay listed
#### Scenario: Pre-2026 server
- **WHEN** a server speaks only the handshake
- **THEN** the view shows its negotiated revision and no extension as on
#### Scenario: Reconnect
- **WHEN** the user reconnects a server with an open event stream
- **THEN** the stream is closed and opened again on the new connection from its cursor
