## MODIFIED Requirements

### Requirement: Plain-text input SHALL answer a pending question as before

Plain-text non-batch input SHALL answer as today. A one-item file batch SHALL answer with its text and follow with its files, even without free-text permission; files alone SHALL close the question unanswered and queue. Text-only batches of any size SHALL remain queued input. Callers SHALL NOT migrate text-only entries to one-item batches until a separate change first revises this answer rule.

#### Scenario: Typed answer
- **WHEN** a plain-text inbound "Approve" arrives while question Q is pending
- **THEN** "Approve" is Q's answer

#### Scenario: Typed text with a file is the answer
- **WHEN** an inbound without an id carries text "Approve" and one PNG attachment while question Q is pending
- **THEN** "Approve" is Q's answer
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

#### Scenario: Typed text with a file and a message id is the answer
- **WHEN** a one-item file batch with item id "m-1" carries text "Approve" and one PNG attachment while question Q is pending
- **THEN** "Approve" is Q's answer and Q is not closed as unanswered
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

#### Scenario: Text-only batch migration requires a separate rule change
- **GIVEN** a caller sends non-batch text that answers a pending question
- **WHEN** that caller plans to send the entry as a one-item text-only batch
- **THEN** the caller must first obtain a separate change to this answer rule
- **AND** under the current rule, a one-item text-only batch remains queued input and never answers the question

### Requirement: Queued input SHALL never answer a question

Multi-item batches and text-only batch items SHALL remain queued input and never answer a question. A pending question SHALL close as unanswered before the items follow in order, with each item's own attachments. A one-item file batch SHALL instead follow the answer rule above. Input containing only already delivered items with matching content SHALL NOT close a question.

#### Scenario: Queued batch arrives while a question is pending
- **WHEN** a batch of M1 and M2 (with ids) arrives while question Q is pending
- **THEN** Q's tool result states that the user has not answered and sent messages, followed by user messages M1 and M2
- **AND** neither M1 nor M2 is recorded as Q's answer

#### Scenario: Question asked while queued input waits
- **WHEN** the agent asks question Q while the inbox holds M1 (with an id)
- **THEN** Q is closed as unanswered without being shown to the peers, and M1 follows Q's result as a user message

#### Scenario: Only repeats arrive while a question is pending
- **WHEN** a batch whose ids were all delivered earlier in the run arrives while Q is pending
- **THEN** Q stays pending and the ids are acknowledged again

#### Scenario: One-item file batch answers a pending question
- **WHEN** `messages: [{id: "m-3", text: "Approve", attachments: [PNG]}]` arrives while Q is pending
- **THEN** "Approve" answers Q and one follow-up holding the PNG follows the answer
- **AND** Q is not closed as unanswered and delivery acknowledgement echoes "m-3"

#### Scenario: Multi-item file batch closes unanswered
- **WHEN** a batch carries item "a" with text and a PNG and item "b" with a CSV while Q is pending
- **THEN** Q closes with the unanswered note and items "a" then "b" follow with their own attachments
- **AND** neither item's text is recorded as Q's answer

### Requirement: Each message id SHALL reach the agent at most once per run

The bridge SHALL remember delivered items per bound run peer across steps. For compatibility, text-only items SHALL keep legacy ID-only deduplication: an already delivered id is skipped and acknowledged even if its text differs. File-bearing replay SHALL match id, text digest and attachment digest; changed content SHALL route onward to D11 conflict checks. Memory MAY be lost on restart. There SHALL be no batch-level identity or receipt.

#### Scenario: Re-sent batch after a lost acknowledgement
- **GIVEN** M1 (id a) was delivered in step S1 and its acknowledgement was lost
- **WHEN** the sender re-sends M1 during step S2 of the same run
- **THEN** M1 is not stored again and id a is acknowledged as delivered

#### Scenario: Text-only changed text retains legacy ID-only behavior
- **GIVEN** a text-only item with id "a" was delivered for a peer in this run
- **WHEN** the same peer sends a text-only item with id "a" and different text
- **THEN** the item is skipped and id "a" is acknowledged under the compatibility rule
- **AND** it is not routed to a new content-digest conflict check

#### Scenario: Retry while persistence is in progress
- **WHEN** a sender re-sends M1 after it is drained but before persistence and delivery bookkeeping finish
- **THEN** the retry is not queued again and no acknowledgement is sent before persistence succeeds
- **AND** if persistence fails, M1 remains unacknowledged and a later retry can be queued

#### Scenario: Independent peers use the same id
- **WHEN** two bound peers each send a distinct message with id a to the same session
- **THEN** both messages are queued and delivered in order, with deduplication scoped to each originating peer

#### Scenario: File item replay across batch sizes
- **GIVEN** file item "a" was delivered from a one-item batch
- **WHEN** the same item and content appear in a multi-item batch from the same peer
- **THEN** "a" is not delivered again and its id is acknowledged; new items keep their order

#### Scenario: Changed file bytes bypass ID-only suppression
- **GIVEN** file item "a" was delivered and its digest is in the delivered cache
- **WHEN** the same peer sends item "a" with changed bytes
- **THEN** it is not silently treated as a replay and reaches the D11 content conflict check


## ADDED Requirements

### Requirement: Typed text sent with files SHALL be recorded as typed

When text with attachments answers a question, text that selects an option by its label or number SHALL record that option, and any other text SHALL be recorded as typed, as a custom answer is, even when the question accepts no free text. Such text SHALL NOT be refused as an invalid answer, mapped to an option or dropped. Input without attachments SHALL keep today's answer checks.

#### Scenario: Typed text with a file on a question that takes no free text
- **WHEN** an inbound carries text "Use our new logo" and one PNG attachment while question Q, which lists two options and accepts no free text, is pending
- **THEN** "Use our new logo" is Q's answer, recorded as typed and not as either option
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

#### Scenario: Request-bound typed text with a file on a question that takes no free text
- **WHEN** an inbound names `questionRequestId` R of the same question Q and carries text "Use our new logo" and one PNG
- **THEN** the reply is not refused as `invalid_answer`, "Use our new logo" is Q's answer and the PNG follows it

#### Scenario: Prose without a file on a question that takes no free text
- **WHEN** a request-bound reply for the same question Q carries text "Use our new logo" and no attachment
- **THEN** it is refused with `invalid_answer`, as today

### Requirement: Input with files and no answer SHALL reach the agent as queued input

An inbound with attachments that reaches an interactive session SHALL be queued input when it carries no text, or when no question is pending. When it carries no text and a question is pending, or the agent asks a question while it waits, the question SHALL be closed as unanswered with the tool result that input with a message id produces, and the input SHALL follow that result. It SHALL count as one inbox item under the existing capacity and audible drop-oldest overflow.

#### Scenario: Files without text while a question is pending
- **WHEN** an inbound with one PDF attachment and no text arrives while question Q is pending
- **THEN** Q's tool result states that the user has not answered and sent messages
- **AND** one user message holding the line naming the PDF and the PDF follows that result

#### Scenario: Files without text while a question is pending, with a message id
- **WHEN** a one-item file batch with item id "m-2" carries one PDF attachment and no text while question Q is pending
- **THEN** Q's tool result states that the user has not answered and sent messages
- **AND** one user message holding the line naming the PDF and the PDF follows that result

#### Scenario: File sent while the agent is working
- **WHEN** a reviewer sends text "Prices attached" with one CSV attachment while the agent's tool call T runs and no question is pending
- **THEN** the next model request ends with T's result followed by one user message holding "Prices attached", the line naming the CSV and the CSV

#### Scenario: Question asked while a file waits
- **WHEN** the agent asks question Q while the inbox holds input with a JPEG attachment and no text
- **THEN** Q is closed as unanswered without being shown to the peers, and the input follows Q's result as a user message

#### Scenario: Question asked while text and a file wait
- **WHEN** the agent asks question Q while the inbox holds input with text "Yes" and a JPEG attachment
- **THEN** "Yes" is Q's answer, as the same text alone would be
- **AND** a user message holding "The user sent these files with their answer.", the line naming the JPEG and the JPEG follows Q's result

### Requirement: Queued input with files SHALL keep every file and SHALL NOT be taken for a repeated click

Queued input with attachments SHALL be stored as one user message holding its text, when it has any, and every attachment in the order received, each preceded by the line naming it, with no empty text part. Input with attachments SHALL NOT be suppressed as a repeated click of a recently answered option, even when its text matches that option.

#### Scenario: Screenshots without text
- **WHEN** a reviewer sends two PNG attachments and no text while the agent's tool call T runs
- **THEN** the user message after T's result holds both PNGs in the order received, each preceded by its line, and no empty text part

#### Scenario: Yes, then Yes plus a PNG within 30 s
- **GIVEN** a reviewer answered question Q with "Yes" and no question is pending
- **WHEN** within 30 s the reviewer sends an inbound without an id carrying text "Yes" and one PNG attachment
- **THEN** the inbound is not suppressed as a stale click
- **AND** the next model request holds one user message with "Yes", the line naming the PNG and the PNG

### Requirement: Files sent with an answer SHALL follow the answer

When text with attachments answers a question, the question's tool result SHALL be followed by one user message holding "The user sent these files with their answer." and every attachment in order, each preceded by its line. No model call SHALL hold the answer without those files. When the answer is not recorded, no such message SHALL be delivered, and input without `questionRequestId` SHALL be queued input.

#### Scenario: Answer text and a brand book
- **WHEN** an inbound names `questionRequestId` R of pending question Q and carries text "Here it is" and one PDF attachment
- **THEN** Q's answer is "Here it is"
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer." and the PDF

#### Scenario: Agent wakes on the answer
- **WHEN** the answer "Here it is" with one PDF releases the agent's waiting question tool call at once
- **THEN** the agent's next model request already holds the follow-up user message with the PDF

#### Scenario: Answer lost to queued input
- **WHEN** an inbound without an id carries text "Here it is" and one PDF, and queued input closes question Q before the answer is recorded
- **THEN** no user message "The user sent these files with their answer." is delivered
- **AND** "Here it is" and the PDF reach the agent as one queued user message

### Requirement: A request-bound reply with files SHALL bring its files

An inbound that names `questionRequestId` and carries attachments SHALL reach the step's agent with every attachment in the same turn. With text, the text SHALL answer the addressed question and the files SHALL follow the answer. Without text, the addressed question SHALL be closed as unanswered with the queued-input tool result, and a user message holding every attachment SHALL follow that result. A retried request-bound reply SHALL NOT deliver its files twice.

#### Scenario: Request-bound files without text
- **WHEN** an inbound names `questionRequestId` R of pending question Q and carries one PNG and no text
- **THEN** Q's tool result states that the user has not answered and sent messages, and a user message holding the PNG follows it

#### Scenario: Retried request-bound reply
- **WHEN** the orchestrator posts the same request-bound reply with a CSV attachment twice
- **THEN** the CSV reaches the session once

#### Scenario: Retried request-bound files without text on a durable flow question
- **WHEN** the same request-bound reply for durable question Q with one CSV and no text is posted twice, the second time while Q is still pending and a third time after Q has closed
- **THEN** the CSV is stored once, because the steering id derives from the request id and the attachments

#### Scenario: Request-bound files without text on a durable flow question
- **WHEN** an inbound names `questionRequestId` R of a pending durable session-flow question Q and carries one PDF and no text
- **THEN** the reply is not refused as an invalid answer
- **AND** the step's tool result for Q states that the user has not answered, and a user message holding the line naming the PDF and the PDF follows it

### Requirement: A durable flow question SHALL commit its answer and files together

When text with attachments answers a durable session-flow question, by request, as the shown question or from buffered input, the answer and its files SHALL be committed together. When either cannot be stored, the question SHALL stay pending and neither SHALL be recorded. The same request with the same text and attachments SHALL be a replay that stores nothing again; with different attachments it SHALL be a conflict, never a replay. An answer without files SHALL keep today's answer identity.

#### Scenario: Text and a file on a durable flow question
- **WHEN** an inbound names `questionRequestId` R of a pending durable session-flow question Q and carries text "Here it is" and one CSV attachment
- **THEN** Q's answer is "Here it is"
- **AND** the answering step's next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the CSV and the CSV

#### Scenario: Follow-up write fails on a durable flow question
- **WHEN** the same reply arrives and the store fails to write the follow-up holding the CSV
- **THEN** the reply is refused with `question_store_unavailable`, Q stays pending with no answer recorded, and no follow-up is stored
- **AND** a retry of the same reply after the store recovers answers Q and delivers the CSV once

#### Scenario: Same durable reply, different file
- **GIVEN** a request-bound reply for R with text "Here it is" and a CSV answered durable question Q more than 5 minutes ago
- **WHEN** a reply for R with the same text and a different CSV arrives
- **THEN** it is refused with `reply_conflict` and the second CSV is not stored

#### Scenario: Shown durable question answered with a file
- **GIVEN** a durable session-flow question Q is pending and the conversation shows it
- **WHEN** a client sends text "Here it is" and one CSV, without `questionRequestId`
- **THEN** Q's answer "Here it is" and the follow-up holding the CSV are committed in one transaction
- **AND** the answering step's next model request ends with Q's tool result followed by that follow-up

#### Scenario: Shown durable question, follow-up write fails
- **WHEN** the same input arrives and the store fails to write the follow-up
- **THEN** the transaction rolls back, Q stays pending with no answer recorded, and no steering is queued for the input
- **AND** the chat receives the failure signal, never error text, and a new message the person sends after the store recovers answers Q and delivers the CSV once

#### Scenario: Buffered answer with a file on a durable question
- **GIVEN** an inbound with text "Yes" and one JPEG waits in the inbox
- **WHEN** the agent asks durable question Q
- **THEN** "Yes" is Q's answer and the follow-up holding the JPEG is committed with it in one transaction

#### Scenario: Buffered durable answer, write fails
- **WHEN** the same buffered answer cannot be committed
- **THEN** Q stays pending with no answer recorded, and the input stays at the head of the inbox with its JPEG

#### Scenario: Durable answer replayed
- **WHEN** the same answer with the same CSV is committed again for Q, on any of these paths
- **THEN** it is a replay: the follow-up is not stored again and the CSV reaches the step once

#### Scenario: Durable answer without files keeps its identity
- **WHEN** a durable question is answered with text and no attachment
- **THEN** its answer id equals the id the same answer had before this change

### Requirement: The model SHALL see each attachment's name directly before the attachment

Wherever the engine builds a user message from inbound attachments (a daemon or free-chat prompt, an interactive inbox item, a follow-up, or stored steering), it SHALL put a text part `Attached file: <name> (<type>, <size>)` directly before each attachment, so any note the provider conversion writes for that attachment comes after it. An attachment without a file name SHALL be named `attachment`. The provider request SHALL keep the order of the message's parts.

#### Scenario: Five files, one unreadable
- **WHEN** a user message carries five attachments and the fourth, `logo.png`, is not a valid image
- **THEN** the model request holds `Attached file: logo.png (image/png, <size>)` directly before the image-omitted note for that file
- **AND** each of the other four attachments is preceded by its own line

#### Scenario: Unnamed attachment
- **WHEN** an attachment arrives with an empty file name and no file path
- **THEN** its line reads `Attached file: attachment (<type>, <size>)`

#### Scenario: Files-only prompt on every provider
- **WHEN** a prompt carries two attachments and no text, on an Anthropic, OpenAI, Gemini or Kimi model
- **THEN** the provider request holds each file's line directly before that file and no empty text block

### Requirement: Provider conversion and its notes SHALL NOT change for existing messages

The provider conversion of a single attachment and its notes SHALL NOT change. The line naming a file SHALL be the only change to what the model receives for an attachment, and a stored user message with one text part followed by attachments SHALL produce the same provider request as before.

#### Scenario: Stored message replays unchanged
- **WHEN** a session replays a user message stored before this change with text "See attached" and one PDF
- **THEN** the provider request for that message equals the request built before this change
