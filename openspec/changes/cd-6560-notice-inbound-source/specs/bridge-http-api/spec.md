## ADDED Requirements

### Requirement: POST /router/inbound SHALL accept the notice source

`POST /router/inbound` SHALL accept `source: notice` for automatic context the caller produced and the person did not type. The body SHALL carry text, and SHALL NOT carry a `messages` batch or attachments: such a body SHALL be rejected with 400. The bridge SHALL take the source from the caller's field and SHALL NOT infer it from the text or a message id.

#### Scenario: Notice accepted
- **WHEN** an inbound with `source: notice` and text is posted
- **THEN** the response is 202 and the inbound carries the source `notice` through dispatch

#### Scenario: Notice batch rejected
- **WHEN** an inbound with `source: notice` carries a `messages` array
- **THEN** the response is 400 and nothing is enqueued

#### Scenario: Source not inferred from text
- **WHEN** an inbound with `source: message` has text that reads like an automatic notice
- **THEN** it is handled as a typed message
