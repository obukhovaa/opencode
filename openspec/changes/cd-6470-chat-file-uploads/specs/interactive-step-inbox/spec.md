## MODIFIED Requirements

### Requirement: Plain-text input SHALL answer a pending question as before

An inbound without message ids (a typed message, a button click or a suggestion chip sent as plain text) that arrives while a question is pending SHALL answer it exactly as today, whether or not it carries attachments or a `messageId`. Its attachments SHALL follow the answer as "Files sent with an answer SHALL follow the answer" defines. An inbound with attachments and no text SHALL NOT answer a question.

#### Scenario: Typed answer
- **WHEN** a plain-text inbound "Approve" arrives while question Q is pending
- **THEN** "Approve" is Q's answer

#### Scenario: Typed text with a file is the answer
- **WHEN** an inbound without an id carries text "Approve" and one PNG attachment while question Q is pending
- **THEN** "Approve" is Q's answer
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

#### Scenario: Typed text with a file and a message id is the answer
- **WHEN** an inbound with `messageId` "m-1" carries text "Approve" and one PNG attachment while question Q is pending
- **THEN** "Approve" is Q's answer and Q is not closed as unanswered
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer.", the line naming the PNG and the PNG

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
- **WHEN** an inbound with `messageId` "m-2" carries one PDF attachment and no text while question Q is pending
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

When text with attachments answers a durable session-flow question, the answer and its files SHALL be committed together. When either cannot be stored, the question SHALL stay pending, the reply SHALL be refused and neither SHALL be recorded. The same request with the same text and different attachments SHALL be refused as a conflict, never accepted as a replay.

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
