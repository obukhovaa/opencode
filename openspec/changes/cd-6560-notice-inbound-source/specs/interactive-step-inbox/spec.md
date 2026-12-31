## ADDED Requirements

### Requirement: A notice SHALL never answer a question

An inbound whose source is `notice` SHALL NOT answer a question, whatever its `questionRequestId` or text holds, and SHALL get no answer acknowledgement. It SHALL NOT be run as a chat command. A notice buffered while no question is pending SHALL NOT answer a question registered later.

#### Scenario: Notice with a custom-answer question pending
- **GIVEN** question Q allows a custom answer and is pending
- **WHEN** a `notice` inbound with text T arrives
- **THEN** Q stays pending and T is not recorded as its answer

#### Scenario: Notice carrying the pending request id
- **WHEN** a `notice` inbound carries Q's `questionRequestId`
- **THEN** Q stays pending

#### Scenario: Notice that begins with an encoded question value
- **WHEN** the text of a `notice` inbound begins with a value encoded for one of Q's choices
- **THEN** Q stays pending

#### Scenario: Notice buffered before the question
- **GIVEN** a `notice` waits in the session's buffer while no question is pending
- **WHEN** the agent asks question Q
- **THEN** Q stays pending and the notice stays queued for the agent loop

#### Scenario: Plain message behind a buffered notice
- **GIVEN** the buffer holds a `notice` and then a plain message
- **WHEN** the agent asks question Q
- **THEN** the plain message answers Q and the notice stays queued

### Requirement: A notice that arrives during a question SHALL be delivered after it

While a question is open for the session, a `notice` inbound SHALL be held, in arrival order. When no question is open, however the last one was settled, the held notices SHALL be delivered in order as ordinary input for the next turn. A question registered before the delivery SHALL hold them again. A notice that arrives while earlier ones are held SHALL queue behind them.

#### Scenario: Question answered
- **GIVEN** a `notice` is held while Q is pending
- **WHEN** a typed message answers Q
- **THEN** the typed message is Q's answer and the notice is then delivered as ordinary input

#### Scenario: Question closed without an answer
- **GIVEN** a `notice` is held while Q is pending
- **WHEN** Q is rejected
- **THEN** the notice is delivered as ordinary input

#### Scenario: Second question before delivery
- **GIVEN** a `notice` is held while Q1 is pending
- **WHEN** Q1 is answered and the agent asks Q2 before the notice is delivered
- **THEN** Q2 stays pending and the notice does not answer it

#### Scenario: Several notices
- **WHEN** three notices arrive while Q is pending
- **THEN** they are delivered in the order they arrived
