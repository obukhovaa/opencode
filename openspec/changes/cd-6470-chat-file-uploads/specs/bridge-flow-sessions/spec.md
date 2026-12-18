## MODIFIED Requirements

### Requirement: Bound questions and steering
Child-step questions SHALL reach only authorized peers of the owning conversation while preserving the requesting session and question identity. Explicit question replies SHALL answer that question; other messages SHALL queue as ordered steering for the next step or iteration boundary. When a question is pending, queued steering SHALL instead close it as unanswered and be delivered to that same step at the interaction boundary, without inventing an answer.

#### Scenario: Real-time question from a child step

**Background for all scenarios in this requirement**

External message IDs SHALL be acknowledged as delivered only after their delivery is committed.

Typed text sent with attachments while a question is pending is the one exception to steering: it answers, as "Typed text with attachments SHALL answer a pending flow question" defines.

**Example**
- **WHEN** an unbound child step asks a question
- **THEN** its root conversation receives an answerable widget and the answer reaches that exact pending request

#### Scenario: Steering during execution
- **WHEN** a user sends ordinary text while a flow step is running
- **THEN** the text is queued and delivered at the next boundary without starting a competing root turn

#### Scenario: Duplicate external delivery
- **WHEN** the orchestrator retries an accepted message batch or question reply
- **THEN** identifiers prevent duplicate delivery and a reply cannot settle a different replacement question

#### Scenario: Steering interrupts a pending question
- **WHEN** ordinary prose without attachments or an id-bearing batch arrives while a flow question is waiting
- **THEN** the question is closed as unanswered, the same step receives the committed input, and delivery is acknowledged only after persistence
- **AND** explicit buttons, selected option labels/numbers, request-addressed replies and explicit custom-answer submissions remain answers rather than steering

## ADDED Requirements

### Requirement: Typed text with attachments SHALL answer a pending flow question

When an inbound with text and attachments reaches a conversation with an active session flow while its target question is pending, the text SHALL answer that question and the attachments SHALL follow the answer. Text that selects an option by its label or number SHALL record that option. Any other text SHALL be recorded as typed, even when the question accepts no free text. It SHALL NOT be refused, mapped to an option, closed as unanswered or queued as steering.

#### Scenario: Option number sent with a file
- **WHEN** a client sends text "2" and a CSV, without `questionRequestId`, while a session-flow question with two options is pending and the conversation shows it
- **THEN** option 2 is the question's answer
- **AND** the same step's next model request ends with the question's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the CSV and the CSV

#### Scenario: Prose sent with a file
- **WHEN** a client sends text "Use our new logo" and a PNG, without `questionRequestId`, while a session-flow question that accepts free text is pending and the conversation shows it
- **THEN** "Use our new logo" is the question's answer
- **AND** the same step's next model request ends with the question's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

#### Scenario: Prose sent with a file to a question that takes no free text
- **GIVEN** one session-flow question is pending, the conversation shows it, and it lists two options and accepts no free text
- **WHEN** a client sends text "Use our new logo" and a PNG, without `questionRequestId`
- **THEN** "Use our new logo" is the question's answer, recorded as typed and not as either option, and the question is not closed as unanswered
- **AND** the same step's next model request ends with the question's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG
- **AND** no steering is queued for the input

#### Scenario: Prose sent with a file to a durable question that takes no free text
- **GIVEN** the same question is durable
- **WHEN** the same inbound arrives
- **THEN** the reply is not refused as an invalid answer, and the answer "Use our new logo" and the follow-up with the PNG are committed in one transaction

#### Scenario: Files without text on a pending flow question
- **WHEN** a client sends one PDF and no text while a session-flow question is pending
- **THEN** the question is closed as unanswered and the same step receives a user message holding the line naming the PDF and the PDF

### Requirement: Typed text with attachments SHALL target one explicit question

The target question of an inbound with text and attachments SHALL be the request its `questionRequestId` names. Without one, it SHALL be the session-flow question that conversation shows as pending, the question its steering would close. Such input SHALL NOT answer or close any other pending question. When it names no request and the conversation shows no pending question, it SHALL be steering that carries its attachments, and SHALL close no question.

#### Scenario: Two pending questions
- **GIVEN** questions Q1 and Q2 of the conversation's session flow are pending and the conversation shows Q2
- **WHEN** a client sends text "Use our new logo" and a PNG, without `questionRequestId`
- **THEN** "Use our new logo" is Q2's answer and the PNG follows it
- **AND** Q1 stays pending, neither answered nor closed

#### Scenario: Request id names a question the conversation does not show
- **GIVEN** questions Q1 and Q2 are pending, the conversation shows Q2, and Q1 has request id R1
- **WHEN** an inbound names `questionRequestId` R1 and carries text "Here it is" and a PDF
- **THEN** "Here it is" is Q1's answer and the PDF follows it
- **AND** Q2 stays pending, neither answered nor closed

### Requirement: Steering SHALL carry attachments

Input with attachments that reaches a conversation with an active session flow and does not answer a pending question SHALL be queued as steering with its attachments, under the same ordering, targeting and acknowledgement rules as text steering. Input with attachments and no text SHALL be accepted. The bridge SHALL NOT reply to the client with an engine-written sentence about attachments, and SHALL NOT drop the attachments while delivering the text.

#### Scenario: Screenshot sent while a flow runs
- **WHEN** a client sends text "Use this layout" with one PNG attachment while a session flow's step is running
- **THEN** the step receives, at its next interaction boundary, one user message holding "Use this layout", the line naming the PNG and the PNG
- **AND** the client receives no engine-written reply about the attachment

#### Scenario: File without text while a flow runs
- **WHEN** a client sends one PDF and no text while a session flow's step is running
- **THEN** the steering is accepted and the step receives a user message holding the line naming the PDF and the PDF

### Requirement: Delivered steering SHALL store every attachment once

When steering is delivered, targeted at a pending question's step or untargeted to the next step, the step's stored user message and its root-conversation copy SHALL hold the text, when there is any, and, for every attachment in the order received, the line naming the file followed by the attachment, with no empty text part. Steering SHALL be acknowledged only after that message, with every attachment, is stored. A retried delivery of the same steering SHALL NOT store its attachments twice.

#### Scenario: Files-only steering reaches the next step
- **GIVEN** no question is pending and a session flow's step is running
- **WHEN** a client sends one PDF and no text, and the step ends without reaching an interaction boundary
- **THEN** the next step's first user message holds its prompt, the line naming the PDF and the PDF
- **AND** the root conversation's copy of the steering holds the same PDF
- **AND** the steering is acknowledged only after that user message is stored

#### Scenario: Retried file steering
- **WHEN** the orchestrator forwards the same single inbound with `messageId` "m-7", text "Prices" and a CSV twice, because the first 202 was lost
- **THEN** the step receives the CSV once

#### Scenario: Retried file steering after a restart
- **GIVEN** a single inbound with `messageId` "m-7", text "Prices" and a CSV was committed as steering and the pod then restarted before the orchestrator saw the 202
- **WHEN** the orchestrator forwards the same inbound again while the run still holds the row
- **THEN** the step receives the CSV once

#### Scenario: Files-only steering replayed
- **WHEN** the delivery of an acknowledged steering message with one PDF and no text is replayed to the root conversation
- **THEN** the replay is idempotent: the root copy is not stored twice and no conflict is reported

#### Scenario: Same text, different file
- **WHEN** a stored steering message and a new one have the same id and text but different attachments
- **THEN** the new one is refused as a conflict and is not treated as a replay

### Requirement: A failure to queue chat input SHALL reach the chat as a signal, never as error text

When the engine cannot queue input that a chat sent to a conversation with an active session flow, with or without attachments, it SHALL log the full error and SHALL NOT send any error text to the peer. An external relay peer SHALL receive an `undelivered` relay frame with a fixed machine-readable `reason`, never error text. A peer whose adapter cannot relay frames SHALL receive only the generic copy "Something went wrong. Piano has been alerted.".

#### Scenario: Steering store refuses the write
- **WHEN** the steering store fails while queuing an external client's single inbound with `messageId` "m-42" and a PDF
- **THEN** the full error is logged
- **AND** the client's relay receives `{"kind": "undelivered", "undelivered": {"messageIds": ["m-42"], "reason": "flow_input_rejected"}}` and no message frame

#### Scenario: Slack peer
- **WHEN** queuing a Slack user's text steering fails
- **THEN** the Slack thread receives "Something went wrong. Piano has been alerted." and never the error text

### Requirement: The `undelivered` frame SHALL list the message ids of the failed input

The `messageIds` of an `undelivered` frame SHALL hold the `messageId` of a failed single inbound that carried one, and the ids of the items of a failed message batch. It SHALL be empty when the input had no id. The engine SHALL NOT define any other correlation between a failure and a message.

#### Scenario: Single inbound without an id
- **WHEN** queuing a single inbound that carried no `messageId` fails
- **THEN** the frame's `messageIds` is empty

#### Scenario: Batch
- **WHEN** queuing a batch with item ids "a" and "b" fails
- **THEN** the frame's `messageIds` is ["a", "b"]
