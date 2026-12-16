## ADDED Requirements

### Requirement: Steering SHALL carry attachments

Input with attachments that reaches a conversation with an active session flow SHALL be queued as steering with its attachments, under the same ordering, targeting and acknowledgement rules as text steering. Input with attachments and no text SHALL be accepted. Input with attachments that does not name `questionRequestId` SHALL be steering and never a question's answer, even when its text matches an option label. When the steering is delivered, the stored user message SHALL hold the text, when there is any, and every attachment in the order received, with no empty text part. The bridge SHALL NOT reply to the client with an engine-written sentence about attachments, and SHALL NOT drop the attachments while delivering the text. A retried delivery of the same steering SHALL NOT store its attachments twice.

#### Scenario: Screenshot sent while a flow runs
- **WHEN** a client sends text "Use this layout" with one PNG attachment while a session flow's step is running
- **THEN** the step receives, at its next interaction boundary, one user message holding "Use this layout" and the PNG
- **AND** the client receives no engine-written reply about the attachment

#### Scenario: File without text while a flow runs
- **WHEN** a client sends one PDF and no text while a session flow's step is running
- **THEN** the steering is accepted and the step receives a user message holding the PDF

#### Scenario: File sent while a flow question is pending
- **WHEN** a client sends text "2" and a CSV while a session-flow question with two options is pending
- **THEN** the question is closed as unanswered and the same step receives one user message holding the text and the CSV
