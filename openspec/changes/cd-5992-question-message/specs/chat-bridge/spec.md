## ADDED Requirements

### Requirement: A question's message is posted before the question

When a question request carries a non-blank message, the bridge SHALL post that message once per request, as a plain message, to every peer the question is routed to, before the question widget or text prompt and after any intermediate text the agent wrote before the call. When posting the message rewrites a binding to a thread, the question SHALL be posted to the rewritten peer. The bridge SHALL post it even when the request is no longer pending by the time the bridge handles it (the run was cancelled or the question was settled), and SHALL then post no question. On the external relay the message SHALL travel as an ordinary `message` frame ahead of the `question` frame; the frame schema is unchanged. A tool-call card SHALL NOT repeat the message.

#### Scenario: Message then question

- **WHEN** a question request with a message reaches a bound session
- **THEN** the peer receives the message, then the question

#### Scenario: Intermediate text, message, question

- **WHEN** the agent wrote reply text before calling `question` with a message
- **THEN** the peer receives the intermediate text, then the message, then the question

#### Scenario: External relay

- **WHEN** the bound peer is an external relay peer
- **THEN** it receives a `message` frame whose text is the message, then the `question` frame

#### Scenario: Cancelled before the question is shown

- **WHEN** the run is cancelled after the question request was published and before the bridge posts it
- **THEN** the peer receives the message and no question

#### Scenario: Channel binding opens a thread

- **WHEN** posting the message to a binding without a thread opens one and rewrites the binding to it
- **THEN** the question is posted in that same thread, and a reply to it reaches the session

#### Scenario: Reprocessed request

- **WHEN** the bridge handles the same question request a second time
- **THEN** the message is not posted again

### Requirement: A cancelled question posts no failure line

The bridge SHALL NOT post a `✗` line, nor count a failure on the progress card, for a `question` tool result that only reports that the question was dismissed or its call was cancelled. Failure results of every other tool SHALL be surfaced as before.

#### Scenario: Run cancelled while a question is open

- **WHEN** the run is cancelled while its question is waiting, and the question call ends with a dismissed or cancelled error result
- **THEN** nothing is posted for that result

#### Scenario: Held-back and dropped questions

- **WHEN** the guard answers a question call with its held-back, dropped or ended-turn result
- **THEN** nothing is posted for that result, no `✗` line included
