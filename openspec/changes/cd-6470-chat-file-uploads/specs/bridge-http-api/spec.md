## ADDED Requirements

### Requirement: Each `/router/*` route SHALL enforce its own body limit and answer 413 past it

`POST /router/inbound` SHALL accept a JSON body of up to 40 MiB. Every other `/router/*` route SHALL
keep a body limit of 1 MiB. A body larger than its route's limit SHALL be refused with 413 and a
JSON body carrying `bodyTooLarge: true` and `limitBytes`, and nothing SHALL be enqueued or changed.
The route SHALL NOT parse a truncated body.

#### Scenario: A brand book PDF within the external cap
- **WHEN** the orchestrator forwards an inbound whose body is 30 MiB, carrying text and one
  `application/pdf` attachment
- **THEN** the response is 202 and the attachment reaches the session with every byte intact

#### Scenario: A body over the inbound limit
- **WHEN** an inbound body is larger than 40 MiB
- **THEN** the response is 413 with `bodyTooLarge: true` and `limitBytes: 41943040`
- **AND** nothing is enqueued

#### Scenario: Other routes keep their limit
- **WHEN** a 2 MiB body is posted to `POST /router/send`
- **THEN** the response is 413 and no message is sent

#### Scenario: Mediated chat-platform uploads use the same route
- **WHEN** the orchestrator forwards a chat-platform message with a 5 MB file to
  `POST /router/inbound`
- **THEN** the inbound limit applies to it exactly as to an external chat message

### Requirement: The inbound route SHALL bound the attachment bytes it holds

`POST /router/inbound` SHALL keep a process-wide count of the attachment bytes of inbounds it has
accepted and not yet routed to a session. An inbound whose attachments would take that count past
128 MiB SHALL be refused with 429, `Retry-After: 1` and the existing saturation body, and SHALL NOT
be enqueued. An inbound without attachments SHALL NOT be refused by this budget.

#### Scenario: Budget exhausted
- **GIVEN** accepted inbounds holding 120 MiB of attachments are waiting to be routed
- **WHEN** an inbound with a 20 MiB attachment is posted
- **THEN** the response is 429 with `Retry-After: 1` and `dispatcherSaturated: true`

#### Scenario: Budget released after routing
- **WHEN** the waiting inbounds have been routed to their sessions
- **THEN** the same inbound posted again is accepted with 202

### Requirement: A request-bound inbound reply MAY carry attachments

An inbound that names `questionRequestId` SHALL carry text, attachments or both, and SHALL NOT carry
`messages`. An inbound that names `questionRequestId` and carries neither text nor attachments, or
carries `messages`, SHALL be refused with 400.

#### Scenario: Answer with a file
- **WHEN** an inbound names `questionRequestId` R and carries text "Here is our brand book" and one
  PDF attachment
- **THEN** the response is 202 and R is handled as the interactive-step-inbox capability defines for
  a reply with files

#### Scenario: Request-bound batch refused
- **WHEN** an inbound names `questionRequestId` and carries `messages`
- **THEN** the response is 400 and nothing is enqueued
