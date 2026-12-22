## MODIFIED Requirements

### Requirement: Bound questions and steering
Child-step questions SHALL reach only authorized peers of the owning conversation while preserving the requesting session and question identity. Explicit question replies SHALL answer that question; other messages SHALL queue as ordered steering for the next step or iteration boundary. When a question is pending, queued steering without attachments SHALL instead close it as unanswered and be delivered to that same step at the interaction boundary, without inventing an answer.

#### Scenario: Real-time question from a child step

**Background for all scenarios in this requirement**

External message IDs SHALL be acknowledged as delivered only after their delivery is committed.

Input with attachments targets one explicit question, as "Input with attachments SHALL target one explicit question" defines: typed text with attachments answers its target, attachments without text close only their target as unanswered, and input without a target closes no question.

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
- **WHEN** ordinary prose without attachments, a text-only batch or a multi-item batch arrives while a flow question is waiting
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

### Requirement: Input with attachments SHALL target one explicit question

The target of an inbound with attachments SHALL be the request its `questionRequestId` names or, without one, the session-flow question the conversation shows as pending. With text the target SHALL be answered; without text it SHALL be closed as unanswered. No other pending question SHALL be answered or closed. With no request named and no question shown, the input SHALL be steering with its attachments and SHALL close no question, even while a question is live but not shown.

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

#### Scenario: Files without text addressed to a question the conversation does not show
- **GIVEN** durable questions Q1 and Q2 of the conversation's session flow are pending, the conversation shows Q2, and Q1 has request id R1
- **WHEN** an inbound names `questionRequestId` R1 and carries one PDF and no text
- **THEN** Q1 is closed as unanswered and Q1's step receives a user message holding the line naming the PDF and the PDF
- **AND** Q2 stays pending, neither answered nor closed

#### Scenario: No question shown while one is live
- **GIVEN** question Q of the conversation's session flow is live but the conversation shows no question
- **WHEN** a client sends text "Use our new logo" and a PNG, without `questionRequestId`
- **THEN** Q is neither answered nor closed as unanswered
- **AND** the input is queued as untargeted steering holding "Use our new logo" and the PNG

#### Scenario: Files without text while no question is shown
- **GIVEN** question Q of the conversation's session flow is live but the conversation shows no question
- **WHEN** a client sends one PDF and no text, without `questionRequestId`
- **THEN** Q stays pending and the PDF is queued as untargeted steering

### Requirement: Steering SHALL carry attachments

Input with attachments that reaches a conversation with an active session flow and answers no question SHALL be queued as steering with its attachments, under the ordering and acknowledgement rules of text steering and the targeting of "Input with attachments SHALL target one explicit question". Input with attachments and no text SHALL be accepted. The bridge SHALL NOT reply to the client with an engine-written sentence about attachments, nor drop them.

#### Scenario: Screenshot sent while a flow runs
- **WHEN** a client sends text "Use this layout" with one PNG attachment while a session flow's step is running
- **THEN** the step receives, at its next interaction boundary, one user message holding "Use this layout", the line naming the PNG and the PNG
- **AND** the client receives no engine-written reply about the attachment

#### Scenario: File without text while a flow runs
- **WHEN** a client sends one PDF and no text while a session flow's step is running
- **THEN** the steering is accepted and the step receives a user message holding the line naming the PDF and the PDF

### Requirement: Delivered steering SHALL store every attachment once

When steering is delivered to a step, the step's stored user message and its root-conversation copy SHALL hold the text, if any, then, per attachment in order, the line naming the file and the file, with no empty text part. An untargeted delivery SHALL persist its group of inbox items before storing its message and recover that group without later items; a targeted one SHALL store and acknowledge in one transaction. Steering SHALL be acknowledged only after its message is stored.

#### Scenario: Files-only steering reaches the next step
- **GIVEN** no question is pending and a session flow's step is running
- **WHEN** a client sends one PDF and no text, and the step ends without reaching an interaction boundary
- **THEN** the next step's first user message holds its prompt, the line naming the PDF and the PDF
- **AND** the root conversation's copy of the steering holds the same PDF
- **AND** the steering is acknowledged only after that user message is stored

#### Scenario: Crash between storing and acknowledging
- **GIVEN** untargeted steering with one PDF and no text was delivered, the next step's first user message holding the PDF was stored, and the pod stopped before the steering was acknowledged
- **WHEN** the run recovers and the step runs again in its session
- **THEN** the step session holds the PDF once and the model request holds it once
- **AND** the root conversation's copy holds it once and the steering is then acknowledged

#### Scenario: New steering arrives before recovery
- **GIVEN** no question is pending, the `before` hook selected untargeted steering A with one PDF, the next step's first user message holding A's PDF was stored, and the pod stopped before A was acknowledged
- **WHEN** steering B with one CSV is queued before the run recovers, and the run then recovers
- **THEN** the recovered step's session holds A's PDF once, its model request holds it once, and that user message does not hold B's CSV
- **AND** A is acknowledged once, with one root copy of A and one delivery event for it
- **AND** B is delivered once at its next selection, after A, with one root copy of B, and is acknowledged once

#### Scenario: New steering arrives after the group is persisted, before the message is stored
- **GIVEN** the `before` hook selected untargeted steering A with one PDF, the step's running state holding A's group was persisted, and the pod stopped before the step's user message was stored
- **WHEN** steering B is queued before the run recovers, and the run then recovers
- **THEN** the recovered step stores one user message holding A's PDF and not B, and A is acknowledged once
- **AND** B is delivered once at its next selection

#### Scenario: New steering arrives before the group is persisted
- **GIVEN** the `before` hook selected untargeted steering A and the pod stopped before the step's running state was persisted
- **WHEN** steering B is queued and the run recovers
- **THEN** the recovered step selects A and B, stores each file once and acknowledges both once

#### Scenario: A sender's unconfirmed message brings no new inbound
- **GIVEN** the engine stored steering A's PDF in a step's user message and stopped before acknowledging it, and the chat backend recorded A's delivery as `unconfirmed` after its own crash
- **WHEN** the person's replay of A reaches the chat backend, and the person then sends a new message B with a CSV
- **THEN** the engine receives one new inbound, B's, and no second inbound for A
- **AND** recovery stores A's PDF once and B's CSV once, each with one root copy, and acknowledges each once

#### Scenario: Step attempt retried
- **GIVEN** a step received untargeted steering with a CSV in its first user message, and its first attempt failed
- **WHEN** the step's next attempt runs in the same session
- **THEN** the attempt's prompt carries no attachment, the session holds the CSV once, and the attempt's model request holds it once

#### Scenario: Targeted steering after a crash
- **GIVEN** files-only steering A targeted at a pending question's step was being delivered, and the pod stopped before or after its delivery transaction committed
- **WHEN** targeted steering B is queued for the same step, and the run recovers and drains the step's stored interaction again
- **THEN** the step and the root conversation each hold A's file once and B's file once
- **AND** A and B are each acknowledged once, with one delivery event per committed transaction

#### Scenario: Retried file steering
- **WHEN** the orchestrator forwards the same one-item batch with item id "m-7", text "Prices" and a CSV twice, because the first 202 was lost
- **THEN** the step receives the CSV once

#### Scenario: Retried file steering after a restart
- **GIVEN** a one-item batch with item id "m-7", text "Prices" and a CSV was committed as steering and the pod then restarted before the orchestrator saw the 202
- **WHEN** the orchestrator forwards the same inbound again while the run still holds the row
- **THEN** the step receives the CSV once

#### Scenario: Files-only steering replayed
- **WHEN** the delivery of an acknowledged steering message with one PDF and no text is replayed to the root conversation
- **THEN** the replay is idempotent: the root copy is not stored twice and no conflict is reported

#### Scenario: Same text, different file
- **WHEN** a stored steering message and a new one have the same id and text but different attachments
- **THEN** the new one is refused as a conflict and is not treated as a replay

### Requirement: Flow delivery events SHALL carry no attachment content

A flow event that reports delivered steering SHALL carry a metadata-only copy of each message, without the attachment bytes, `content` or base64, both in `conversation_flow_events` and on SSE. It MAY carry the inbox ids and the attachment digest. The inbox row, the step's and the root conversation's stored messages and the Langfuse copies SHALL keep the full attachments.

#### Scenario: Stored delivery event
- **WHEN** steering with text "Use this layout" and a 5 MB PNG is delivered to a step
- **THEN** the `session.flow.messages.delivered` row in `conversation_flow_events` holds the message's id and text and no attachment `content`, and its payload is far smaller than the PNG
- **AND** the step's stored user message holds the PNG

#### Scenario: Published delivery event
- **WHEN** the same delivery is published on SSE
- **THEN** the event's messages hold no attachment `content` and equal the stored event's messages

#### Scenario: Replayed delivery event
- **WHEN** the same targeted delivery is acknowledged again after a crash
- **THEN** the event replays without a conflict, because its metadata-only payload is the same

#### Scenario: Untargeted delivery event replayed after recovery
- **GIVEN** an untargeted delivery of steering A with a PNG was acknowledged and the pod stopped before the step finished
- **WHEN** the recovered step acknowledges A's persisted group again while steering B waits in the inbox
- **THEN** no second event is stored or published for A, no conflict is reported, and the stored event holds no attachment `content`
- **AND** B's later delivery event holds B only

### Requirement: A failure to queue chat input SHALL reach the chat as a signal, never as error text

When the engine cannot queue or commit chat input to a conversation with an active session flow, it SHALL send no raw error text to the peer and SHALL log only allowlisted diagnostics: status, a safe reason code, opaque correlation ids, file count, media types and sizes. An external relay peer SHALL get an `undelivered` relay frame with a fixed `reason`; a peer whose adapter cannot relay frames SHALL receive a generic localized delivery failure message. The default is "Could not deliver your message. Please try again."

#### Scenario: Steering store refuses the write
- **WHEN** the steering store fails while queuing an external client's one-item batch with `id` "m-42" and a PDF
- **THEN** one warning is logged with the reason code, the conversation, run and message ids, a file count of 1, `application/pdf` and the PDF's size, and no error text from the store
- **AND** the client's relay receives `{"kind": "undelivered", "undelivered": {"messageIds": ["m-42"], "reason": "flow_input_rejected"}}` and no message frame

#### Scenario: Slack peer
- **WHEN** queuing a Slack user's text steering fails
- **THEN** the Slack thread receives "Could not deliver your message. Please try again." in the default locale and never the raw error text

#### Scenario: Russian delivery failure notice

- **WHEN** an in-process chat adapter cannot relay frames, the input is rejected and `OPENCODE_BRIDGE_LOCALE=ru`
- **THEN** it displays "Не удалось доставить сообщение. Попробуйте ещё раз." without disclosing the input or claiming an alert was sent

#### Scenario: Sentinels stay out of operational diagnostics
- **GIVEN** an inbound with text "SENTINEL-TEXT" and one PDF named "SENTINEL-NAME.pdf" whose bytes hold "SENTINEL-CONTENT"
- **WHEN** queuing it fails with a store error whose text holds "SENTINEL-ERROR", and its media upload on a later successful delivery fails too
- **THEN** no log entry, relay frame or chat message of either failure holds any of the four sentinels
- **AND** after the later delivery, the step's session history still holds the file's name and bytes unchanged

### Requirement: The `undelivered` frame SHALL list the message ids of the failed input

The `messageIds` of an `undelivered` frame SHALL hold the `messages[].id` values of the failed batch items. It SHALL be empty when the input had no id. The engine SHALL NOT define any other correlation between a failure and a message.

#### Scenario: Single inbound without an id
- **WHEN** queuing an id-less non-batch inbound fails
- **THEN** the frame's `messageIds` is empty

#### Scenario: Batch
- **WHEN** queuing a batch with item ids "a" and "b" fails
- **THEN** the frame's `messageIds` is ["a", "b"]

### Requirement: File batch items SHALL keep their own durable identity and ordering

A one-item file batch SHALL use the pending-question answer or files-only closure behavior. Multi-item batches SHALL never answer a question; a pending question SHALL close unanswered before the ordered items follow. Each file item's steering id SHALL be `att-<hex SHA-256 of item id>`. Same-id changed text or files SHALL reach the stored-row conflict check, not be hidden by an ID-only cache. Delivery and failure signals SHALL echo original item ids.

#### Scenario: Changed file item conflicts after delivery
- **GIVEN** a file item "a" is stored and acknowledged, and its id is in the delivered cache
- **WHEN** a one-item batch sends "a" with the same text and different file bytes
- **THEN** the stored-row check refuses the conflict, no second file is stored, and the failure signal names "a"

#### Scenario: One-item batch answers the shown flow question
- **WHEN** the shown question accepts no free text and item "a" carries typed text and a PNG
- **THEN** the typed text answers that question and one follow-up item carries the PNG

#### Scenario: Multi-item batch preserves durable file ownership
- **WHEN** a batch with item "a" carrying a PNG and item "b" carrying a CSV reaches a pending flow question
- **THEN** the question closes unanswered and ordered steering retains each item's own files and original correlation id

### Requirement: File item identity SHALL cover retained peer retry state

File-bearing item ids SHALL identify one logical entry per originating peer (`channel`, `identity`, `peerId`) across its sessions and runs while retry or delivery state is retained. Retries SHALL keep that id; distinct entries SHALL use new ids. Distinct peers MAY reuse ids. Durable inbox identity SHALL include the originating peer and flow run, not the derived steering id alone. Changed payloads SHALL retain D11 conflict handling; text-only ID rules SHALL remain unchanged.

#### Scenario: A peer changes session while a file receipt remains
- **GIVEN** a file item "a" has retained retry state for peer P
- **WHEN** P sends another logical file entry after changing session or run
- **THEN** the new entry must use a different id
- **AND** a retry of the original entry keeps "a" and follows the retained-state retry rules

#### Scenario: Independent peer origins do not collide in durable storage
- **GIVEN** two distinct peers each send a file item with id "a" to one flow run
- **WHEN** the engine creates their durable inbox entries
- **THEN** the origin-scoped storage keys are distinct even though both steering ids derive from "a"
- **AND** an existing entry in another flow run does not collide at the durable storage layer
