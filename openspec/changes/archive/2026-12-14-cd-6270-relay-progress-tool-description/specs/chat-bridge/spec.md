## MODIFIED Requirements

### Requirement: Relay peers receive structured run progress

The bridge SHALL hand every state it renders for a run's progress card, as a `RunProgress`, to each bound peer whose adapter implements `ProgressRelayer` and not `MessageEditor`, with the session id on the context and with the card's own pacing, coalescing and ordering. The first state SHALL be the `Thinking...` state, and at most one terminal state SHALL be sent; a terminal state SHALL report no call in flight, as the card's terminal line does. A failed `SendProgress` SHALL be logged and not retried; the next state supersedes it, and a lost terminal state is not replaced, so delivery is best-effort.

A running state SHALL carry, as `CurrentToolDescription`, the `description` argument of the call `CurrentTool` names: the most recently started unfinished call. The value SHALL be used only when it is a JSON string; it SHALL be flattened to one line and trimmed, and a value longer than 120 runes SHALL be cut at 120 runes with `…` appended (at most 121 runes); otherwise it SHALL be empty. The argument SHALL be taken from a call to any tool, built-in or MCP, as given: the bridge SHALL NOT require or check that it is a short label, so it MAY hold written content rather than a summary of the call, and a consumer that shows it to end users is expected to filter by `CurrentTool`. Only the exact, case-sensitive key `description` SHALL be read. No other argument of the call SHALL be carried. A terminal state SHALL carry no description. The rendered card SHALL NOT change.

#### Scenario: A run's states reach the relay

- **WHEN** a run bound to an `external` peer starts at `compact`, calls `read`, then `bash`, which fails, and ends normally
- **THEN** the relay receives progress states carrying the session id: the first `running` with nothing done, one with `read` in flight, and exactly one terminal state `ok` with two calls done, one failed, `bash` as the last failed tool, and nothing in flight

#### Scenario: No card, no progress

- **WHEN** tool updates are disabled, or the run started at `full` verbosity
- **THEN** the relay receives no progress state

#### Scenario: The in-flight call's description reaches the relay

- **WHEN** a run bound to an `external` peer calls a tool with input `{"description": "Pricing Monthly Digital", "x": 1}`
- **THEN** the state with that call in flight carries `CurrentToolDescription` "Pricing Monthly Digital" and nothing of `x`, and the terminal state carries no description

#### Scenario: The description follows the call CurrentTool names

- **WHEN** a second call with its own description starts while the first is in flight, and then finishes first
- **THEN** the state names the second call and its description while both are in flight, then the first call and its description

#### Scenario: A long description is cut

- **WHEN** the in-flight call's `description` is 130 runes long
- **THEN** the state's `CurrentToolDescription` is its first 120 runes followed by `…`

#### Scenario: No description, no value

- **WHEN** the in-flight call's input has no `description`, or one that is not a string or is blank
- **THEN** the state's `CurrentToolDescription` is empty

### Requirement: Relay progress frame

The `external` adapter SHALL implement `ProgressRelayer` by POSTing a relay frame with `kind: "progress"` and a `progress` object carrying `status` (`running`, `ok` or `error`), `toolsDone`, `failed`, `running`, `currentTool`, `lastFailedTool`, `lastFailureReason` and `elapsedMs`, every key always present, and no `text`. The object SHALL also carry `currentToolDescription` when the state has one, and SHALL omit the key otherwise, so a frame without a description is unchanged. A non-202 response SHALL be a failed send, recorded on the adapter's status like any other.

#### Scenario: Frame shape

- **WHEN** the adapter relays a running state with two calls done and `grep` in flight after 72 seconds
- **THEN** the POSTed frame has `kind: "progress"`, the session and job ids, and `progress` equal to `{status: "running", toolsDone: 2, failed: 0, running: 1, currentTool: "grep", lastFailedTool: "", lastFailureReason: "", elapsedMs: 72000}`

#### Scenario: Frame with a description

- **WHEN** the adapter relays a running state whose in-flight call has the description "Pricing Monthly Digital"
- **THEN** the `progress` object carries `currentToolDescription: "Pricing Monthly Digital"` next to `currentTool`

#### Scenario: Frame without a description

- **WHEN** the adapter relays a state with no description
- **THEN** the `progress` object has no `currentToolDescription` key
