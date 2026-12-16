## MODIFIED Requirements

### Requirement: Plain-text input SHALL answer a pending question as before

An inbound without message ids and without attachments (a typed message, a button click or a suggestion chip sent as plain text) that arrives while a question is pending SHALL answer it exactly as today. An inbound that carries attachments and does not name `questionRequestId` SHALL NOT answer a question, whether or not it carries text; it SHALL be handled as the requirement "Input with files SHALL reach the agent as queued input" defines.

#### Scenario: Typed answer
- **WHEN** a plain-text inbound "Approve" arrives while question Q is pending
- **THEN** "Approve" is Q's answer

#### Scenario: Typed text with a file is not an answer
- **WHEN** an inbound without an id carries text "Approve" and one PNG attachment while question Q is pending
- **THEN** "Approve" is not recorded as Q's answer

## ADDED Requirements

### Requirement: Input with files SHALL reach the agent as queued input

An inbound with attachments that reaches an interactive session and does not name `questionRequestId` SHALL be treated as queued input. When a question is pending, or the agent asks a question while such input waits, the question SHALL be closed as unanswered with the same tool result that input with a message id produces, and the input SHALL follow that result. The input SHALL be stored as one user message holding its text, when it has any, and every attachment in the order received, with no empty text part. The inbox SHALL count it as one item under its existing capacity and audible drop-oldest overflow.

#### Scenario: Brand book sent while a question is pending
- **WHEN** an inbound with text "Here is our brand book" and one PDF attachment arrives while question Q is pending
- **THEN** Q's tool result states that the user has not answered and sent messages
- **AND** one user message holding "Here is our brand book" and the PDF follows that result

#### Scenario: File sent while the agent is working
- **WHEN** a reviewer sends text "Prices attached" with one CSV attachment while the agent's tool call T runs and no question is pending
- **THEN** the next model request ends with T's result followed by one user message holding "Prices attached" and the CSV

#### Scenario: Screenshots without text
- **WHEN** a reviewer sends two PNG attachments and no text while the agent's tool call T runs
- **THEN** the user message after T's result holds both PNGs in the order received and no empty text part

#### Scenario: Question asked while a file waits
- **WHEN** the agent asks question Q while the inbox holds input with a JPEG attachment
- **THEN** Q is closed as unanswered without being shown to the peers, and the input follows Q's result as a user message

### Requirement: A request-bound reply with files SHALL bring its files with the answer

An inbound that names `questionRequestId` and carries attachments SHALL reach the step's agent with every attachment in the same turn. When it carries text, the text SHALL answer the addressed question as it would without attachments, and before the next model call a user message SHALL follow the question's tool result, holding the text "The user sent these files with their answer." and every attachment in the order received. When it carries no text, the addressed question SHALL be closed as unanswered with the queued-input tool result, and a user message holding every attachment SHALL follow that result. This SHALL hold for a question of an interactive step and for a durable session-flow question. A retried request-bound reply SHALL NOT deliver its files twice.

#### Scenario: Answer text and a brand book
- **WHEN** an inbound names `questionRequestId` R of pending question Q and carries text "Here it is" and one PDF attachment
- **THEN** Q's answer is "Here it is"
- **AND** the next model request ends with Q's tool result followed by one user message holding "The user sent these files with their answer." and the PDF

#### Scenario: Request-bound files without text
- **WHEN** an inbound names `questionRequestId` R of pending question Q and carries one PNG and no text
- **THEN** Q's tool result states that the user has not answered and sent messages, and a user message holding the PNG follows it

#### Scenario: Retried request-bound reply
- **WHEN** the orchestrator posts the same request-bound reply with a CSV attachment twice
- **THEN** the CSV reaches the session once
