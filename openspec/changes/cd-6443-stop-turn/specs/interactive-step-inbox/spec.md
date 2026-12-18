## ADDED Requirements

### Requirement: An interactive step SHALL survive a turn the person stopped

A run that ends with the cancellation cause `ErrTurnStopped` (an error result, or a response finished as cancelled) on an interactive flow step SHALL NOT set the step's last error, consume an attempt, trigger a `struct_output` re-prompt, supply a prose text fallback, write a failure row or emit `flow.step.failed`. The step SHALL wait on the session inbox and start the next run on the same session when a message arrives; that run SHALL deliver the inbox at its start. A cancellation with any other cause (a flow cancel, a process shutdown, a job cancel), including one landing right after a stop, SHALL end the step as before, and a non-interactive step SHALL NOT be kept alive by a stop.

#### Scenario: Stop, then a message

- **WHEN** an interactive step's turn is stopped and a message later reaches its inbox
- **THEN** the step runs again on the same session with no prompt, and completes with its `struct_output`, with no failed state

#### Scenario: Flow cancel after a stop

- **WHEN** the flow is cancelled while the stopped step waits for a message
- **THEN** the step fails as for any cancel, and a process shutdown leaves it `running`

### Requirement: The inbox SHALL be droppable without losing its delivery hook

`Box.Drop(sessionID)` SHALL remove and return the session's queued items without acknowledging them, and SHALL keep the session's delivery hook and watch, so input pushed afterwards is drained and acknowledged through the same hook.

#### Scenario: Push after Drop

- **WHEN** a session's queue is dropped and a new item is pushed and delivered
- **THEN** the hook acknowledges that item only
