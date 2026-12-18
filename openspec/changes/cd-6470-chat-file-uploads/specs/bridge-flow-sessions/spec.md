## MODIFIED Requirements

### Requirement: Bound questions and steering
Child-step questions SHALL reach only authorized peers of the owning conversation while preserving the requesting session and question identity. Explicit question replies SHALL answer that question; other messages SHALL queue as ordered steering for the next step or iteration boundary. When a question is pending, queued steering SHALL instead close it as unanswered and be delivered to that same step at the interaction boundary, without inventing an answer. Explicit buttons, selected option labels or numbers, request-addressed replies and explicit custom-answer submissions SHALL remain answers rather than steering. The text of an inbound with attachments SHALL decide, as the same inbound without attachments would, whether it answers: a selected option label or number with files SHALL answer and its files SHALL follow the answer, and ordinary prose with files or files without text SHALL be steering that carries the files. External message IDs SHALL be acknowledged as delivered only after their delivery is committed.

#### Scenario: Real-time question from a child step
- **WHEN** an unbound child step asks a question
- **THEN** its root conversation receives an answerable widget and the answer reaches that exact pending request

#### Scenario: Steering during execution
- **WHEN** a user sends ordinary text while a flow step is running
- **THEN** the text is queued and delivered at the next boundary without starting a competing root turn

#### Scenario: Duplicate external delivery
- **WHEN** the orchestrator retries an accepted message batch or question reply
- **THEN** identifiers prevent duplicate delivery and a reply cannot settle a different replacement question

#### Scenario: Steering interrupts a pending question
- **WHEN** ordinary prose or an id-bearing batch arrives while a flow question is waiting
- **THEN** the question is closed as unanswered, the same step receives the committed input, and delivery is acknowledged only after persistence
- **AND** explicit buttons, selected option labels/numbers, request-addressed replies and explicit custom-answer submissions remain answers rather than steering, with or without attachments

#### Scenario: Option number sent with a file
- **WHEN** a client sends text "2" and a CSV, without `questionRequestId`, while a session-flow question with two options is pending
- **THEN** option 2 is the question's answer
- **AND** the same step's next model request ends with the question's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the CSV and the CSV

#### Scenario: Prose sent with a file
- **WHEN** a client sends text "Use our new logo" and a PNG, without `questionRequestId`, while a session-flow question with two options is pending
- **THEN** the question is closed as unanswered, as for the same prose without a file
- **AND** the same step receives one user message holding the text, the line naming the PNG and the PNG

## ADDED Requirements

### Requirement: Steering SHALL carry attachments

Input with attachments that reaches a conversation with an active session flow SHALL be queued as steering with its attachments, under the same ordering, targeting and acknowledgement rules as text steering. Input with attachments and no text SHALL be accepted. When the steering is delivered, targeted at a pending question's step or untargeted to the next step, the step's stored user message and its root-conversation copy SHALL hold the text, when there is any, and, for every attachment in the order received, the line naming the file followed by the attachment, with no empty text part. Steering SHALL be acknowledged only after that user message, with every attachment, is stored. The bridge SHALL NOT reply to the client with an engine-written sentence about attachments, and SHALL NOT drop the attachments while delivering the text. A retried delivery of the same steering SHALL NOT store its attachments twice.

#### Scenario: Screenshot sent while a flow runs
- **WHEN** a client sends text "Use this layout" with one PNG attachment while a session flow's step is running
- **THEN** the step receives, at its next interaction boundary, one user message holding "Use this layout", the line naming the PNG and the PNG
- **AND** the client receives no engine-written reply about the attachment

#### Scenario: File without text while a flow runs
- **WHEN** a client sends one PDF and no text while a session flow's step is running
- **THEN** the steering is accepted and the step receives a user message holding the line naming the PDF and the PDF

#### Scenario: Files-only steering reaches the next step
- **GIVEN** no question is pending and a session flow's step is running
- **WHEN** a client sends one PDF and no text, and the step ends without reaching an interaction boundary
- **THEN** the next step's first user message holds its prompt, the line naming the PDF and the PDF
- **AND** the root conversation's copy of the steering holds the same PDF
- **AND** the steering is acknowledged only after that user message is stored

#### Scenario: Retried file steering
- **WHEN** the orchestrator forwards the same single inbound with text "Prices" and a CSV twice, because the first 202 was lost
- **THEN** the step receives the CSV once

#### Scenario: Files-only steering replayed
- **WHEN** the delivery of an acknowledged steering message with one PDF and no text is replayed to the root conversation
- **THEN** the replay is idempotent: the root copy is not stored twice and no conflict is reported

#### Scenario: Same text, different file
- **WHEN** a stored steering message and a new one have the same id and text but different attachments
- **THEN** the new one is refused as a conflict and is not treated as a replay

### Requirement: A failure to queue chat input SHALL reach the chat as a signal, never as error text

When the engine cannot queue input that a chat sent to a conversation with an active session flow, with or without attachments, it SHALL log the full error and SHALL NOT send any error text to the peer. An external relay peer SHALL receive an `undelivered` relay frame carrying the input's message ids, when it had any, and a fixed machine-readable `reason`, never error text. A peer whose adapter cannot relay frames SHALL receive only the generic copy "Something went wrong. Piano has been alerted.".

#### Scenario: Steering store refuses the write
- **WHEN** the steering store fails while queuing an external client's message with a PDF
- **THEN** the full error is logged
- **AND** the client's relay receives `{"kind": "undelivered", "undelivered": {"messageIds": [], "reason": "flow_input_rejected"}}` and no message frame

#### Scenario: Slack peer
- **WHEN** queuing a Slack user's text steering fails
- **THEN** the Slack thread receives "Something went wrong. Piano has been alerted." and never the error text
