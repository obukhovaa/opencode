# Spec Delta

## MODIFIED Requirements

### Requirement: The agent loop SHALL drain the inbox after tool results and before the next model call

After a turn's tool results are stored and before the next model call, the agent loop SHALL remove every item from the session's inbox and store each reviewer item as its own user message and each server event item as an event report (see `mcp-event-subscriptions`), in order. This applies to every channel. The loop SHALL NOT interrupt a model call or a tool call that is in progress.

#### Scenario: Two messages arrive during a tool call
- **WHEN** M1 and M2 arrive while the agent's tool call T runs
- **THEN** the next model request ends with T's result followed by user message M1 and user message M2, with no assistant message or tool call between M1 and M2

#### Scenario: Slack reviewer on an interactive step
- **WHEN** a Slack-bound reviewer of interactive session S sends M1 while the agent's tool call T runs
- **THEN** the next model request ends with T's result followed by user message M1, exactly as for any other channel

#### Scenario: Message arrives during streaming
- **WHEN** M1 arrives while the model is streaming a response
- **THEN** the stream completes undisturbed and M1 is drained at the next tool boundary or turn end

#### Scenario: Event item between reviewer messages
- **WHEN** the inbox holds reviewer message M1, a server event item E and reviewer message M2 when it is drained
- **THEN** the session holds user message M1, the `mcp_event` pair for E and user message M2, in that order

## ADDED Requirements

### Requirement: Server event items SHALL NOT displace, answer or be reported as reviewer input

A server event item SHALL be queued only while the inbox has room: it SHALL never evict another item, and when the inbox is full it is not queued and its event stays undelivered. It SHALL carry no message id, SHALL never answer or close a question, SHALL NOT be acknowledged to any peer, and SHALL be dropped without a not-delivered reply when the step ends.

#### Scenario: Full inbox
- **WHEN** an inbox holds 16 reviewer messages and a server event arrives
- **THEN** the 16 messages stay queued, the event is not queued, and it is offered again later

#### Scenario: Question pending
- **WHEN** a server event item is queued while question Q is pending
- **THEN** Q stays pending and is neither answered nor closed

#### Scenario: Step ends with an event item queued
- **WHEN** an interactive step ends while its inbox holds only a server event item
- **THEN** no peer receives a not-delivered reply and no acknowledgement is sent

### Requirement: The inbox SHALL carry server events to every non-interactive run

Server event items SHALL be queued for, and drained by, any non-interactive run in flight on the session — a flow step whether or not it is interactive, a headless prompt, an ACP prompt — at the same drain points as reviewer input. A cycle that runs only because the inbox held a server event item at a run-end point SHALL count against `max_turns` like any other cycle.

#### Scenario: Non-interactive flow step
- **WHEN** a server event item is queued for the session of a flow step that is not interactive
- **THEN** the step's run stores it at its next drain point

#### Scenario: Event at a natural end turn
- **WHEN** the model ends its turn with text and the inbox holds a server event item
- **THEN** the `mcp_event` pair is stored, the model is called again in the same run, and that cycle counts against `max_turns`
