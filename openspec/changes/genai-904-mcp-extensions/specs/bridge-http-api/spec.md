# Spec Delta

## ADDED Requirements

### Requirement: A request-bound reply answers a permission prompt

`POST /router/questions/{requestID}/reply` SHALL accept the request id of a permission prompt of the bridge (see `chat-bridge`) under the rules of a question reply: router authentication, the expected `sessionId` of the bound session, and exactly one of `answers` or `text` naming one of the prompt's choices. An accepted reply SHALL resolve the permission request. A reply for a prompt that is no longer open SHALL return 409 with a machine-readable code. No refusal SHALL enqueue an inbound.

#### Scenario: Allowed through the relay

- **WHEN** an external consumer answers the `question` frame of a permission prompt with the choice allow once and the bound session's id
- **THEN** the route reports success, the permission request is granted and the tool call runs

#### Scenario: Denied through the relay

- **WHEN** the consumer answers with the choice deny
- **THEN** the permission request is denied and the tool call fails as a denied permission does

#### Scenario: Value that is no choice

- **WHEN** the reply names a value that is none of the prompt's choices
- **THEN** the route returns 400 with `invalid_answer` and the prompt stays open

#### Scenario: Prompt expired

- **WHEN** the reply arrives after the prompt was closed because nobody answered within its bound
- **THEN** the route returns 409 with a machine-readable code and nothing is granted

#### Scenario: Wrong session

- **WHEN** the reply names a session other than the one the prompt was posted for
- **THEN** the route returns 409 and the prompt stays open
