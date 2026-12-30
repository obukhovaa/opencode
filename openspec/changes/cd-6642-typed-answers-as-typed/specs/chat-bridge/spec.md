## ADDED Requirements

### Requirement: Typed text on the external channel SHALL reach the agent as typed

An inbound on the `external` channel with `source: message` SHALL answer a pending question with its text unchanged: not trimmed, not matched to a label, not split on commas, and not dropped when the prompt does not allow custom answers. The one exception is a peer that was sent the question as a numbered list: a reply made up only of valid option numbers SHALL select those options, and a number that is itself a label SHALL select that label. A message received before the question was shown SHALL count as not having seen the list. Input with `source: button`, input without a source and input on other channels SHALL keep the shared reply parsing.

#### Scenario: Number typed where controls were shown
- **WHEN** an `external` peer was sent the choices `Approve` and `Reject` as controls and types `2`
- **THEN** the answer is `2`

#### Scenario: Number typed where the numbered list was shown
- **WHEN** the same question reached the peer as a numbered list and the peer types `2`
- **THEN** the answer is `Reject`

#### Scenario: Free text on a Multiple prompt
- **WHEN** an `external` peer types `Red, but not blue` on a Multiple prompt with the options `Red` and `Blue`
- **THEN** the answer is that one text

#### Scenario: Other channels
- **WHEN** a Slack peer that was shown buttons types `2`
- **THEN** the answer is the second option, as before

### Requirement: Only a repeated click SHALL be suppressed on the external channel

With no question pending, an `external` inbound with `source: message` SHALL NOT be suppressed as a stale answer, whatever its text. An answer typed on that channel SHALL NOT be remembered as an answered label. A repeated click SHALL be suppressed as before.

#### Scenario: Same words typed after a click
- **WHEN** an `external` peer clicks `Approve` and types `Approve` within the suppression window
- **THEN** the typed message reaches the agent

#### Scenario: Click repeated
- **WHEN** an `external` peer clicks `Approve` twice within the suppression window
- **THEN** the second click is suppressed

## MODIFIED Requirements

### Requirement: Reply text prefers an exact option label over an index
Except for text typed on the `external` channel, which has its own requirement, when the bridge parses reply text into a question answer (a chat reply, a button click, a buffered message or a request-bound text reply), a token that equals an option's label, ignoring case, SHALL select that option before the token is read as a 1-based index. For a Multiple prompt, text that equals one option's label as a whole SHALL select that option and SHALL NOT be split on commas.

#### Scenario: A numeric-looking label is clicked
- **WHEN** a prompt's options are `3`, `6` and `12` and the reply text is `3`
- **THEN** the answer is `3`, not the third option `12`

#### Scenario: A number that matches no label
- **WHEN** a prompt's options are `3`, `6` and `12` and the reply text is `2`
- **THEN** the answer is the second option, `6`

#### Scenario: A label containing a comma on a Multiple prompt
- **WHEN** a Multiple prompt has an option `Yes, ship it` and the reply text is `Yes, ship it`
- **THEN** the answer is that one option, not the tokens `Yes` and `ship it`
