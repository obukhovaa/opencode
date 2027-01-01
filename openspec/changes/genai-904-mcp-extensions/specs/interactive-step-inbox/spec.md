# Spec Delta

## MODIFIED Requirements

### Requirement: Reviewer input on an interactive session SHALL wait in a per-session inbox

An inbound for a session marked interactive that does not answer a pending question SHALL be appended to that session's inbox in arrival order. A batched inbound SHALL be appended as one unit, so that no other input interleaves with it. The inbox SHALL keep its existing capacity and audible drop-oldest overflow.

#### Scenario: Batch appended atomically

**Background for all scenarios in this requirement**

Server event items (see "Server event items SHALL wait in a lane of their own") are held apart from reviewer input. They SHALL NOT count towards the inbox's capacity, SHALL NOT be dropped by its overflow and SHALL NOT cause a reviewer's message to be dropped.

**Example**
- **WHEN** an inbound carrying messages M1 and M2 arrives for interactive session S with no question pending
- **THEN** S's inbox holds M1 then M2, with nothing between them

#### Scenario: Non-interactive session unaffected
- **WHEN** an inbound arrives for a session that no interactive step owns
- **THEN** it is dispatched exactly as before and the inbox stays empty

#### Scenario: Overflow with server events queued
- **WHEN** a seventeenth reviewer message arrives for a session whose inbox holds sixteen reviewer messages and whose event lane holds two server events
- **THEN** the oldest reviewer message is dropped and its sender is told so, as before this change, and both server events stay queued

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
- **WHEN** reviewer message M1, a server event item E and reviewer message M2 arrived in that order before a drain
- **THEN** the session holds user message M1, the `mcp_event` pair for E and user message M2, in that order

### Requirement: An interactive step SHALL survive a turn the person stopped

An interactive step receiving a cancelled error or response with cause `ErrTurnStopped` SHALL wait for new reviewer input in its inbox, then run on the same session and drain that input at startup. It SHALL NOT set its last error, consume an attempt, re-prompt for `struct_output`, use partial prose, write a failure row or emit `flow.step.failed`. Other cancellations and non-interactive steps SHALL keep their existing behaviour.

#### Scenario: Stop during the structured output re-prompt

- **WHEN** a reviewer stops the recovery turn after an empty response
- **THEN** the step waits for input and resumes without another re-prompt or a fallback to the interrupted response

#### Scenario: Stop, then a message

- **WHEN** an interactive step's turn is stopped and a message later reaches its inbox
- **THEN** the step runs again on the same session with no prompt, and completes with its `struct_output`, with no failed state

#### Scenario: Flow cancel after a stop

- **WHEN** the flow is cancelled while the stopped step waits for a message
- **THEN** the step fails as for any cancel, and a process shutdown leaves it `running`

#### Scenario: Server event while the stopped step waits

- **WHEN** a server event item is queued while the stopped step waits for a message
- **THEN** the step keeps waiting; it runs again only when a reviewer's message arrives

## ADDED Requirements

### Requirement: Server event items SHALL wait in a lane of their own

Server event items SHALL be held in an event lane beside the session's inbox, with its own capacity of 16 deliveries. They are not inbox input: they SHALL carry no message id, SHALL never answer or close a question, SHALL NOT be acknowledged to any peer, SHALL NOT be counted as dropped messages when a turn is stopped, and SHALL go back to their subscriber, without a not-delivered reply, when the step ends or its turn is stopped.

#### Scenario: Full inbox

- **WHEN** an inbox holds 16 reviewer messages and a server event arrives
- **THEN** the 16 messages stay queued and the event is queued in the event lane

#### Scenario: Full event lane

- **WHEN** the event lane holds 16 deliveries and another arrives
- **THEN** it is not queued, nothing is evicted, and its subscriber is told so that the event is offered again later

#### Scenario: Question pending

- **WHEN** a server event item is queued while question Q is pending
- **THEN** Q stays pending and is neither answered nor closed

#### Scenario: Question asked while a server event waits

- **WHEN** the agent asks question Q while the event lane holds an item and the inbox holds no reviewer message
- **THEN** Q is shown to the peers and is not answered from the event item

#### Scenario: Step ends with an event item queued

- **WHEN** an interactive step ends while only a server event item is queued
- **THEN** no peer receives a not-delivered reply and no acknowledgement is sent

#### Scenario: Turn stopped with an event item queued

- **WHEN** a person stops a turn while a server event item is queued
- **THEN** the stop's answer reports no dropped message for it

### Requirement: The agent loop SHALL drain server event items with reviewer input

Server event items SHALL be queued for, and drained by, any non-interactive run in flight on the session — a flow step whether or not it is interactive, a headless prompt, an ACP prompt — at its start, after tool results and when a wait wakes, in arrival order with reviewer input. A queued server event item SHALL wake a run that waits for a background report. A drain at a tool boundary SHALL NOT consume turn budget of its own.

#### Scenario: Non-interactive flow step

- **WHEN** a server event item is queued for the session of a flow step that is not interactive
- **THEN** the step's run stores it at its next drain point

#### Scenario: Run waiting for a report

- **WHEN** a server event item is queued while a headless run waits for a pending background task
- **THEN** the run wakes, stores the event and calls the model

### Requirement: A server event item alone SHALL NOT keep a run from ending

When the model ends a turn without a tool call, or a `struct_output` is accepted, and no reviewer input is queued and no background task is pending, the run SHALL end even if a server event item is queued. The item SHALL go back to its subscriber. Server event items that are queued together with reviewer input at such a point SHALL be drained with it.

#### Scenario: Event at a natural end turn

- **WHEN** the model ends its turn with text, no task is pending, and only a server event item is queued
- **THEN** the run ends with that text, no further model call is made, and the event is offered to the next run

#### Scenario: Event queued next to a reviewer message

- **WHEN** the model ends its turn while reviewer message M1 and a server event item E are queued
- **THEN** both are stored in arrival order and the model is called again in the same run

### Requirement: A drained server event SHALL enter the run's history exactly once

A drained server event item SHALL be stored through the completion primitive, which never starts a run for it. The drain SHALL add the two stored messages to the run's history in item order and SHALL mark them as seen by the run, so that the run's reads of background reports never append them again. Only then SHALL it tell the subscriber that the event was stored.

#### Scenario: No second copy

- **WHEN** a run drains a server event item after a tool batch and later reads background reports before its next model call
- **THEN** every model request of the run contains the `mcp_event` pair once

#### Scenario: Store refuses the pair

- **WHEN** the pair of a drained server event item cannot be stored
- **THEN** the subscriber is not told that the event was stored, and the event is offered again
