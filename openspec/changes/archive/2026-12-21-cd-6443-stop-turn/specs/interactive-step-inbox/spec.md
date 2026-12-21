## ADDED Requirements

### Requirement: An interactive step SHALL survive a turn the person stopped

An interactive step receiving a cancelled error or response with cause `ErrTurnStopped` SHALL wait for new inbox input, then run on the same session and drain that input at startup. It SHALL NOT set its last error, consume an attempt, re-prompt for `struct_output`, use partial prose, write a failure row or emit `flow.step.failed`. Other cancellations and non-interactive steps SHALL keep their existing behaviour.

#### Scenario: Stop during the structured output re-prompt

- **WHEN** a reviewer stops the recovery turn after an empty response
- **THEN** the step waits for input and resumes without another re-prompt or a fallback to the interrupted response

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
