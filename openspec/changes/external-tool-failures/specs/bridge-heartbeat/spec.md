## MODIFIED Requirements

### Requirement: Heartbeat turns are quiet unless there is something to say

While a heartbeat turn runs, the bridge SHALL NOT post a queued acknowledgement, a progress card, tool-call cards or intermediate assistant text for it. Quietness SHALL belong to the heartbeat run itself: a part event of the heartbeat run SHALL stay quiet when it is handled after the run ended, and a part event of the run before the beat SHALL be rendered as usual when it is handled while the beat runs.

#### Scenario: Nothing new

**Background for all scenarios in this requirement**

If the final reply is `HEARTBEAT_OK`, or a reply of at most 300 characters whose first or last line is `HEARTBEAT_OK`, nothing SHALL be posted and the beat SHALL be recorded as `silent`. Any other reply SHALL be posted with a plain-text header line `Heartbeat started at HH:MMZ and ran`, where `HH:MMZ` is when the beat started. The header SHALL carry no emoji, so the first line of the agent's own reply sets the tone of the report. A terminal error other than a cancellation SHALL post one line, `Heartbeat started at HH:MMZ and failed: <reason>`, and record it as `error` with the reason. A peer whose adapter implements `ProgressRelayer` and not `MessageEditor` SHALL get the line without the reason (see the `chat-bridge` capability, "Relay peers get no run error text").

**Example**

- **WHEN** the agent ends a beat with `HEARTBEAT_OK`
- **THEN** nothing appears in the chat

#### Scenario: Something to report

- **WHEN** the agent ends a beat with a two-line report
- **THEN** the chat shows the header `Heartbeat started at 14:00Z and ran` followed by the report, and no progress card or tool cards were posted during the beat

#### Scenario: Late tool event of the previous turn

- **WHEN** a tool event of the human turn before a beat is handled while the beat runs
- **THEN** its tool card is posted as usual
