# Spec Delta

## MODIFIED Requirements

### Requirement: Activity inspection and cancellation
The TUI SHALL provide /tasks for shell, monitor and remote MCP task activities and /subagents for subagent activities in the current session and its descendant sessions, with status, original task details, output and cancellation. A remote MCP task SHALL show its server, tool, remote status and status message, and cancelling it SHALL ask the server to cancel.
#### Scenario: Inspect and stop task
- **WHEN** a user selects an activity and requests cancellation
- **THEN** the corresponding task SHALL be cancelled through its existing lifecycle and its updated state shown
#### Scenario: Session isolation
- **WHEN** unrelated sessions have running work
- **THEN** the active session activity page SHALL exclude it

#### Scenario: Remote task shown
- **WHEN** a remote MCP task of the current session reports `working` with a status message
- **THEN** /tasks lists it with its server, tool, `working` and that message, and the message changes as the server reports a new one
#### Scenario: Stop remote task
- **WHEN** a user selects a running remote MCP task and requests cancellation
- **THEN** the server is asked to cancel, the row shows `killed`, and the row says so when the server did not confirm

## ADDED Requirements

### Requirement: The transcript shows what started a turn
The transcript SHALL render an `mcp_event` pair as one row naming the server, the event type and the number of events, expandable to the payload, and an `mcp_task` pair as one row naming the server, the tool and the outcome. A turn started by such a pair SHALL follow its row directly. A reply of exactly `NO_REPLY` SHALL be shown dimmed as "no reply". The activity strip SHALL count running remote MCP tasks.
#### Scenario: Event-driven turn
- **WHEN** an event of type `inbox.message` from server `tracker` wakes the open session
- **THEN** the transcript shows a row naming `tracker` and `inbox.message`, followed by the assistant's turn
#### Scenario: Remote task result
- **WHEN** a remote task of tool `tracker_export` completes
- **THEN** the transcript shows a row naming the tool and `completed`, expandable to the result
#### Scenario: Paused delivery
- **WHEN** a pause notice is stored in the open session
- **THEN** the transcript shows the pause notice as a row and no turn follows it
