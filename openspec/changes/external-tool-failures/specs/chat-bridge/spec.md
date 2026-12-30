## ADDED Requirements

### Requirement: Relay peers get no tool text

The bridge SHALL NOT send per-call tool cards or tool failure lines as message text to a peer whose adapter implements `ProgressRelayer` and not `MessageEditor`, whatever the verbosity and whether or not tool updates are enabled. A failed tool call of a bridge-dispatched run SHALL reach such a peer as run progress instead.

#### Scenario: Full verbosity

**Background for all scenarios in this requirement**

The relay's consumer shows message text to an end user, while a card can hold tool names, arguments, result bodies and raw error text. Slack, Telegram and Mattermost peers SHALL keep their cards and failure lines unchanged.

A failure handled after its run's terminal state SHALL NOT be relayed, because a consumer would read a state after the terminal one as a new turn; it SHALL be logged.

**Example**

- **WHEN** a session is bound to a Slack peer and an `external` peer, its run is at `full`, and a tool call succeeds
- **THEN** Slack gets the `🔧` and `✓` cards and the relay gets no frame for the call

#### Scenario: Failure without a card

- **WHEN** a tool call of the same session's run fails at `full`, or with tool updates disabled
- **THEN** Slack gets the `✗` card with the reason, and the relay gets a `progress` frame counting the failure and naming the tool, and no text frame

### Requirement: Relay peers get no run error text

When a run fails or cannot start, the bridge SHALL NOT send the run's error, sanitised or not, to a peer whose adapter implements `ProgressRelayer` and not `MessageEditor`. Where another peer gets a line quoting the error, such a peer SHALL get a fixed sentence without it: `⚠️ The run failed. Resend your message to retry.` for a run a message started, and `Heartbeat started at HH:MMZ and failed.` for a heartbeat turn. The line SHALL NOT be dropped.

#### Scenario: Failed run

**Background for all scenarios in this requirement**

The relay's consumer shows message text to an end user, while the error can quote paths, addresses and credentials. The line is kept because a run can fail with no `progress` frame. The sanitised reason of a run that cannot start SHALL be logged. Slack, Telegram and Mattermost peers SHALL keep their text unchanged.

**Example**

- **WHEN** a session is bound to a Slack peer and an `external` peer, and its run fails with no text and the error `open /srv/data/key.pem: permission denied`
- **THEN** Slack gets `⚠️ The run failed: open /srv/data/key.pem: permission denied — resend your message to retry.` and the relay gets `⚠️ The run failed. Resend your message to retry.`

#### Scenario: Run that cannot start

- **WHEN** a message without files from an `external` peer cannot start a run, for a reason other than a busy session
- **THEN** the peer gets `⚠️ The run failed. Resend your message to retry.`, and the log has the sanitised reason

#### Scenario: Failed heartbeat

- **WHEN** a heartbeat turn of an `external` peer started at 14:00Z fails
- **THEN** the peer gets `Heartbeat started at 14:00Z and failed.`, and the reason is recorded with the beat's outcome

## MODIFIED Requirements

### Requirement: Compact tool updates are one progress card per run, updated in place

A tool update is a PROGRESS INDICATOR, not a transcript. In the default `compact` verbosity, when `cfg.Router.ToolUpdatesEnabled` is true, the bridge SHALL post exactly one progress message per agent run and SHALL update that message in place as the run proceeds. It SHALL NOT post a message per tool call.

The card SHALL be posted when the run starts, reading `Thinking...`.

#### Scenario: Run start posts the card

**Background for all scenarios in this requirement**

Each subsequent update SHALL carry the real number of tool calls completed so far in the run (`5 tool calls done`, `8 tool calls done`, …), the elapsed time since the card was created, and, when a call is known to be in flight, the name of the most recently started unfinished tool. When one or more calls have failed the card SHALL also carry the failure count and the most recent failure's reason, flattened to one line and rune-capped. When the run ends the card SHALL be updated one final time to a terminal state that names the total tool-call count and elapsed time, distinguishing a run that ended normally from one whose agent errored.

In `compact` the bridge SHALL NOT send tool ARGUMENTS or successful result BODIES to the chat surface; both are durably recorded in the session store (`messages.parts`) and in the telemetry backend, which is where investigation belongs.

Card updates SHALL be serialised so that a later count never overwrites an earlier one out of order, and SHALL be paced: completions arriving within the pacing interval collapse into one update carrying the latest counts. In-place editing SHALL use the platform's native edit call (Slack `chat.update`, Telegram `editMessageText`, Mattermost post update) through the optional `MessageEditor` adapter capability. If an edit fails the bridge SHALL post the card fresh to that peer and continue editing the new message.

The card SHALL be created only if the live verbosity is `compact` when the run starts; once created it SHALL track every completion of that run regardless of later verbosity switches.

A run that starts at `full` has no card, so a mid-run switch to `compact` leaves it with neither. For the remainder of such a run the bridge SHALL stay silent about calls STARTED after the switch — the reviewer asked for less noise — but SHALL still emit the result of any call whose pending per-call card was already posted. Adapters pair a result to its call card by tool-call ID and edit it in place, so an unemitted result strands a `🔧` card that reads as a tool still running. Failures surface either way.

`cfg.Router.ToolUpdateVerbosity` selects the level: `compact` (default) or `full`, where `full` posts one card per tool call carrying the argument summary and a rune-capped result body. The values `verbose` and `debug` SHALL be accepted as aliases of `full`. An absent or unrecognised value SHALL resolve to `compact` — the quiet option is the fail-safe — and an unrecognised value SHALL be logged once at WARN.

**Example**

- **WHEN** a bound peer's message starts an agent run with `toolUpdatesEnabled: true` at `compact`
- **THEN** one message reading `⏳ Thinking...` is posted to every bound peer whose adapter implements `MessageEditor`, before any tool call completes

#### Scenario: Successful multi-call run updates one message

- **WHEN** the run makes eight tool calls that all succeed and then ends normally
- **THEN** the chat surface shows one progress message, updated in place through states such as `⏳ 5 tool calls done · 1m12s` and ending as `✓ Done · 8 tool calls · 3m40s`; no per-call message exists, and neither arguments nor result bodies appear in chat

#### Scenario: Failed call folds into the card

- **WHEN** the third call of the run fails with a multi-line error body
- **THEN** the card shows `1 failed` and a second line `✗ <tool>#<id> · <reason>` with the body flattened to one line and truncated to the failure-reason cap; no separate failure message is posted to peers whose adapter edits in place

#### Scenario: Burst of completions is coalesced

- **WHEN** ten tool calls complete within one pacing interval
- **THEN** the card receives fewer than ten edits and the last edit reads `10 tool calls done`

#### Scenario: Agent error ends the card as failed

- **WHEN** the agent run terminates with an error event after four tool calls
- **THEN** the card's final state reads `✗ Run failed · 4 tool calls · <elapsed> · <reason>`, where `<reason>` is the error flattened to one line, capped at the failure-reason cap, with any HTML error page, URL query string and URL userinfo removed and echoed credentials redacted (a credential assignment drops the remaining suffix, including quoted or escaped values); a cancelled run (`/abort`, a session cancel, shutdown) shows no reason

#### Scenario: A failed run without text still gets a reply

- **WHEN** the agent run terminates with a non-cancel error event that carries no text, for example a model call answered by a gateway's HTML `502 Bad Gateway` page
- **THEN** every bound peer receives exactly one reply `⚠️ The run failed: <reason> — resend your message to retry.`, with or without a progress card, and no HTML reaches chat; a relay peer receives the reply without the reason instead (see "Relay peers get no run error text")
- **AND WHEN** the error event carries partial text, that text is delivered and no failure reply is posted
- **AND WHEN** the run was cancelled, no failure reply is posted

#### Scenario: Unset verbosity resolves to compact

- **WHEN** `.opencode.json` sets `router.toolUpdatesEnabled: true` and omits `router.toolUpdateVerbosity` (or sets it to an unknown value such as `"chatty"`)
- **THEN** the bridge renders the progress card; the unknown value additionally produces one WARN naming the configured value and the mode actually used

#### Scenario: Switching to compact mid-run still closes open call cards

- **WHEN** a run starts at `full`, posts a `🔧 <tool>#<id>` card for a call, and a reviewer sends `/verbosity compact` before that call completes
- **THEN** the call's completion is still emitted, resolving the pending card; a call started after the switch produces no message at all, and any failure still surfaces

#### Scenario: Verbose and debug are aliases of full

- **WHEN** `router.toolUpdateVerbosity` is `"verbose"` or `"debug"`
- **THEN** the bridge renders per-call cards with arguments and result bodies, and reports the live level as `full`

### Requirement: Per-session typing/reporting indicators

The bridge SHALL emit platform-appropriate typing indicators while a run is in flight for a session, and SHALL surface tool-call activity to the chat surface when `cfg.Router.ToolUpdatesEnabled` is true — as one progress card per run at `compact` verbosity, or as one card per tool call at `full`. Indicator emission MUST NOT block the inbound dispatch loop.

#### Scenario: Tool updates enabled

**Background for all scenarios in this requirement**

A heartbeat turn (see the `bridge-heartbeat` capability) is the exception: the bridge SHALL NOT surface tool-call activity for it — no progress card and no per-call cards — whatever `cfg.Router.ToolUpdatesEnabled` and the verbosity are. Whether a part event belongs to a heartbeat turn SHALL be decided by the run that received it, so a heartbeat run's late event stays quiet and a human run's late event handled while a beat runs is surfaced.

**Example**

- **WHEN** `cfg.Router.ToolUpdatesEnabled == true` and a tool transitions from `pending` to `running`
- **THEN** the bridge reflects the transition on the chat surface — on the run's progress card at `compact`, which names the most recently started unfinished tool, or as a `🔧 <tool>#<id>` per-call card at `full`

#### Scenario: Tool updates enabled at compact

- **WHEN** `cfg.Router.ToolUpdatesEnabled == true`, the live verbosity is `compact`, and a tool call completes
- **THEN** the run's progress card is updated in place to reflect the new completion count; no separate message is posted for the call

#### Scenario: Tool updates enabled at full

- **WHEN** `cfg.Router.ToolUpdatesEnabled == true`, the live verbosity is `full`, and a tool call completes
- **THEN** the bridge sends a per-call status card reflecting the transition, carrying the argument summary and a rune-capped result body

#### Scenario: Tool updates disabled

- **WHEN** `cfg.Router.ToolUpdatesEnabled == false`
- **THEN** the bridge posts no progress card and no per-call cards, but still emits typing indicators, the intermediate assistant text of a bridge-dispatched run (see "Intermediate assistant text relay"), the final agent reply, and a one-line reason for any failed tool call; a relay peer gets the failure as run progress instead (see "Relay peers get no tool text")

#### Scenario: Heartbeat turn

- **WHEN** `cfg.Router.ToolUpdatesEnabled == true` and a tool of a heartbeat turn transitions
- **THEN** nothing is sent for the transition

### Requirement: Reviewer attribution envelope on inbound

When inbound arrives from a peer bound to a session with multiple peers, the bridge SHALL prepend an attribution envelope to the text before pushing to the per-session dispatcher: `[<mention_handle or peerId> via <channel>]: <raw text>`. When the session has only one bound peer, the envelope MAY be omitted (single-reviewer flows don't need attribution; reviewer identity is unambiguous).

#### Scenario: Attribution prepended in multi-reviewer case

**Background for all scenarios in this requirement**

The bridge's prompt-builder MUST strip echoed envelopes from outbound text so the attribution does not appear in agent-emitted messages.

**Example**

- **WHEN** Bob (mention_handle `<@U07BOB>`) replies "Looks good" in a session bound to 3 reviewers
- **THEN** the agent receives the inbound as `[<@U07BOB> via slack]: Looks good`

#### Scenario: Envelope stripped from outbound

- **WHEN** the agent's outbound text incidentally contains `[<@U07BOB> via slack]: ...` (echoed from history)
- **THEN** the bridge strips the envelope before posting to chat platforms so reviewers don't see the attribution syntax in agent messages

#### Scenario: Nothing left after the strip

- **WHEN** the agent's outbound text is only an echoed envelope, such as `[<@U07BOB> via slack]: ` or `[conversation-1 via external]: `, and carries no attachments
- **THEN** nothing is sent to any peer

#### Scenario: Single-peer session may omit envelope

- **WHEN** a session has exactly one bound peer and that peer sends an inbound message
- **THEN** the bridge MAY pass the raw text to the dispatcher without an attribution envelope (implementation choice — consistency with multi-peer case is also acceptable)

### Requirement: Optional MessageEditor and ProgressRelayer per-adapter capabilities

An adapter MAY implement `MessageEditor`: `SendEditable` posts a plain-text message and returns an opaque token; `EditMessage` replaces that message's text in place. The three production adapters (Slack, Telegram, Mattermost) SHALL implement it, and their queued-acknowledgement methods SHALL be built on it so each platform has one edit path. The `external` relay adapter does not implement it.

A peer whose adapter does not implement `MessageEditor` SHALL receive no rendered progress card.

#### Scenario: Relay channel receives progress state, not the card

**Background for all scenarios in this requirement**

A tool failure no earlier update has delivered SHALL reach such a peer once as the failure's one-line reason in plain text, unless its adapter implements `ProgressRelayer`: that peer gets the update as a `RunProgress` and never the text line, also when the update was rejected. That state carries the failure count and the most recent failure, as the card does: when several failures coalesce into one update, all are counted and only the last is named.

**Example**

- **WHEN** a session is bound to a Slack peer and an `external` relay peer, and its run's progress card is updated
- **THEN** the Slack message is edited in place and the relay receives one `progress` frame for the update and no text frame

#### Scenario: Relay channel receives failures in the progress state

- **WHEN** the same run's tool call fails
- **THEN** the relay receives a `progress` frame whose failure count and last failure name it, and no text frame; the Slack card is edited to show the failure

#### Scenario: Coalesced failures are counted, the last one named

- **WHEN** two of the run's tool calls fail between two progress updates, and the relay accepts the next update
- **THEN** the relay receives one `progress` frame with `failed` counting both and the last failure's tool and reason, and no text frame; a text-only peer bound to the same session receives both failure lines

#### Scenario: Rejected progress is carried by the next update

- **WHEN** the relay rejects the progress update that carries a new failure
- **THEN** the rejection is logged, the relay receives no text frame, and the next progress update carries the failure in its count and last failed tool; only a text-only peer bound to the same session receives the line `✗ <tool>#<id> · <reason>`

#### Scenario: Edit failure recovers with a fresh post

- **WHEN** the card's message was deleted and the next update's edit fails
- **THEN** the bridge posts the card as a new message to that peer and edits that message from then on

### Requirement: Relay peers receive structured run progress

The bridge SHALL hand every state it renders for a run's progress card, as a `RunProgress`, to each bound peer whose adapter implements `ProgressRelayer` and not `MessageEditor`, with the session id on the context and with the card's own pacing, coalescing and ordering. For a run with a card the first state SHALL be the `Thinking...` state, and at most one terminal state SHALL be sent; a terminal state SHALL report no call in flight, as the card's terminal line does.

#### Scenario: A run's states reach the relay

**Background for all scenarios in this requirement**

A failed `SendProgress` SHALL be logged and not retried; the next state supersedes it, and a lost terminal state is not replaced, so delivery is best-effort.

A running state SHALL carry, as `CurrentToolDescription`, the `description` argument of the call `CurrentTool` names: the most recently started unfinished call. The value SHALL be used only when it is a JSON string; it SHALL be flattened to one line and trimmed, and a value longer than 120 runes SHALL be cut at 120 runes with `…` appended (at most 121 runes); otherwise it SHALL be empty. The argument SHALL be taken from a call to any tool, built-in or MCP, as given: the bridge SHALL NOT require or check that it is a short label, so it MAY hold written content rather than a summary of the call, and a consumer that shows it to end users is expected to filter by `CurrentTool`. Only the exact, case-sensitive key `description` SHALL be read. No other argument of the call SHALL be carried. A terminal state SHALL carry no description. The rendered card SHALL NOT change.

**Example**

- **WHEN** a run bound to an `external` peer starts at `compact`, calls `read`, then `bash`, which fails, and ends normally
- **THEN** the relay receives progress states carrying the session id: the first `running` with nothing done, one with `read` in flight, and exactly one terminal state `ok` with two calls done, one failed, `bash` as the last failed tool, and nothing in flight

#### Scenario: No card, no progress

- **WHEN** tool updates are disabled, or the run started at `full` verbosity, and no tool call of the run fails
- **THEN** the relay receives no progress state

#### Scenario: Failure in a run without a card

- **WHEN** tool updates are disabled, or the run started at `full` verbosity, and a tool call fails
- **THEN** the relay receives the run's progress states from that failure on, the first one naming the failed tool, and exactly one terminal state when the run ends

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

The `external` adapter SHALL implement `ProgressRelayer` by POSTing a relay frame with `kind: "progress"` and a `progress` object carrying `status` (`running`, `ok` or `error`), `toolsDone`, `failed`, `running`, `currentTool`, `lastFailedTool`, `lastFailureReason` and `elapsedMs`, every key always present, and no `text`. The object SHALL also carry `currentToolDescription` when the state has one, and SHALL omit the key otherwise, so a frame without a description is unchanged.

#### Scenario: Frame shape

**Background for all scenarios in this requirement**

The frame SHALL NOT carry the error text of a failed tool call, which can quote arguments, paths or an upstream answer. When the state names a failed tool, `lastFailureReason` SHALL be the fixed text `tool call failed`; otherwise it SHALL be empty. The full error stays in the session store and the telemetry backend.

A non-202 response SHALL be a failed send, recorded on the adapter's status like any other.

**Example**

- **WHEN** the adapter relays a running state with two calls done and `grep` in flight after 72 seconds
- **THEN** the POSTed frame has `kind: "progress"`, the session and job ids, and `progress` equal to `{status: "running", toolsDone: 2, failed: 0, running: 1, currentTool: "grep", lastFailedTool: "", lastFailureReason: "", elapsedMs: 72000}`

#### Scenario: Frame after a failure

- **WHEN** the adapter relays a state whose last failure is `bash` with the reason `cat: /srv/data/secret.txt: Permission denied`
- **THEN** the `progress` object has `lastFailedTool: "bash"` and `lastFailureReason: "tool call failed"`, and the frame holds nothing else of the reason

#### Scenario: Frame with a description

- **WHEN** the adapter relays a running state whose in-flight call has the description "Pricing Monthly Digital"
- **THEN** the `progress` object carries `currentToolDescription: "Pricing Monthly Digital"` next to `currentTool`

#### Scenario: Frame without a description

- **WHEN** the adapter relays a state with no description
- **THEN** the `progress` object has no `currentToolDescription` key
