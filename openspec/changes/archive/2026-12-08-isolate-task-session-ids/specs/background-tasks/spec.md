## ADDED Requirements

### Requirement: Independent task session handles

Every fresh synchronous or asynchronous task SHALL create a globally unique child session handle independent of its provider tool-call ID. It SHALL retain the parent and root relationships and return the child handle used for explicit resume. Provider correlation IDs and existing stored child handles SHALL remain usable. TUI child rendering SHALL associate messages with the owning task call.

#### Scenario: Repeated short provider IDs

- **WHEN** unrelated parents or successive turns launch fresh tasks with identical provider tool-call IDs
- **THEN** each launch has an independent child session and its result is linked to the originating tool call

#### Scenario: Existing task resumes

- **WHEN** the caller passes the handle of a previously created child, including a legacy handle
- **THEN** the resumed run continues that child session
