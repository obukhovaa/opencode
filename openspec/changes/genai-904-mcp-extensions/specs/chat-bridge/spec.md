# Spec Delta

## MODIFIED Requirements

### Requirement: Intermediate assistant text relay

During a bridge-dispatched run, the bridge SHALL relay to every peer bound to the
session the text of each assistant message that ended in `tool_use`, not only the
run's terminal message. The relayed message SHALL start with a header line
`⌛ <tool names>`, listing the message's tool calls in call order with duplicate names
kept, followed by a newline and the message text. `FILE:` tokens SHALL be handled as
they are for the terminal reply.

#### Scenario: Text before a tool call

**Background for all scenarios in this requirement**

The bridge SHALL read the message from the session store when it receives the
`ToolCall` part that carries the call's merged input (`Finished` and non-empty
`Input`), and SHALL send the text before it emits anything else for that call. Parts
from descendant (subagent) sessions, synthetic parts and streaming parts without
input SHALL NOT trigger the relay.

The relay SHALL cover only the bridge-dispatched run itself: parts published before
the run started — by another actor's run that held the session while the bridge
waited for it — SHALL NOT be relayed. A part SHALL be checked against the run that
received it, even when it is handled after that run ended.

A heartbeat turn (see the `bridge-heartbeat` capability) SHALL NOT have its
intermediate text relayed: only its final reply, under the heartbeat header, or its
one-line failure reaches the chat. As above, a part SHALL be checked against the run
that received it.

A wake turn (see "Wake turns run through the session dispatcher") SHALL NOT have its
intermediate text relayed either: only its final reply, under its trigger line, or its
one-line failure reaches the chat.

Each assistant message SHALL be posted at most once per run, whichever of the
terminal path, the intermediate path or the question flush reaches it first. The
terminal reply SHALL carry no header. Before posting it, the bridge SHALL wait for
intermediate posts of the run that are still in flight, for at most 5 seconds.

One intermediate post SHALL be bounded to 10 seconds, or 60 seconds when it carries
attachments, so a chat API that does not answer cannot stall the session's tool
updates.

This relay SHALL run at every tool-update verbosity, including with tool updates
disabled. It SHALL NOT change how tool calls, tool results or the progress card are
rendered.

**Example**

- **WHEN** an assistant message with text ends in `tool_use` with one `bash` call
- **THEN** the bridge posts `⌛ bash` followed by the text, once

#### Scenario: Several tool calls

- **WHEN** the message calls `bash` and then `question`
- **THEN** the header reads `⌛ bash, question`

#### Scenario: No text

- **WHEN** the `tool_use` message has no text and no attachments
- **THEN** nothing extra is posted

#### Scenario: Final reply

- **WHEN** the run's terminal message ends the turn with text
- **THEN** it is posted once, with no header

#### Scenario: Terminal message already relayed

- **WHEN** the terminal event carries a message the intermediate path already posted, or the intermediate trigger arrives for a message the terminal path already posted
- **THEN** no second post is made

#### Scenario: Text above the full-verbosity call card

- **WHEN** the live verbosity is `full` and tool updates are enabled
- **THEN** the intermediate text is sent before the call's 🔧 card

#### Scenario: Subagent, synthetic and streaming parts

- **WHEN** the triggering part belongs to a subagent session, is synthetic, or is a streaming publish with empty input
- **THEN** nothing is posted and the store is not read

#### Scenario: No bridge run in flight

- **WHEN** a part was not received by a bridge-dispatched run (e.g. a self-started turn), or a question arrives while no bridge-dispatched run is in flight
- **THEN** nothing is posted

#### Scenario: Another actor's run held the session

- **WHEN** the bridge retried `ErrSessionBusy` while another actor's run on the session completed a `tool_use` message with text
- **THEN** that message is not relayed, and the bridge's own run's messages are

#### Scenario: Late part of a finished run

- **WHEN** a part of a run is handled after that run ended, whether or not the next run has started
- **THEN** it is checked against the run that received it: a message that run already posted is not posted again, and one it had not posted yet is posted

#### Scenario: Final reply after an in-flight intermediate post

- **WHEN** the terminal reply is ready while an intermediate post of the same run is still being sent
- **THEN** the terminal reply is posted after that post returns, or after 5 seconds

#### Scenario: Heartbeat turn

- **WHEN** an assistant message of a heartbeat turn ends in `tool_use` with text
- **THEN** nothing is posted for it

#### Scenario: Wake turn

- **WHEN** a wake turn's assistant message with text ends in `tool_use`
- **THEN** nothing is posted for that message

## ADDED Requirements

### Requirement: Wake turns run through the session dispatcher

When a report of a remote MCP task or of an MCP event would start a run on a bound session, the bridge SHALL queue a wake turn: a synthetic inbound without text, marked as a wake, handled by that session's dispatcher so that it never overlaps another run on the session. It SHALL carry the reports' tool-call ids and the requester and job args of the resume. The marker SHALL NOT be settable through `/router/inbound`. Wake turns SHALL NOT run in pool mode.

#### Scenario: Session busy with a person's turn

- **WHEN** a report arrives while the dispatcher runs a turn for a chat message
- **THEN** the report is consumed by that run, or a wake turn is queued behind it, and no second run overlaps it

#### Scenario: Several reports

- **WHEN** three reports are written for an idle session before its wake turn starts
- **THEN** one wake turn runs and its first model request contains the three reports

#### Scenario: Inbound API

- **WHEN** a `/router/inbound` request carries a wake marker
- **THEN** the marker is ignored and the request is handled as an ordinary inbound

#### Scenario: Requester and job args

- **WHEN** a wake turn runs for a report of a task that a person's turn created under job args
- **THEN** the run carries that turn's requester, and its tool calls carry the headers those job args map to

### Requirement: A wake turn whose reports were already consumed is dropped

When the dispatcher takes a wake turn from its queue and every report the wake turn carries is already followed in the session by a later assistant message, the dispatcher SHALL drop the wake turn without calling the model and without posting anything.

#### Scenario: A person's turn ran first

- **WHEN** a wake turn waited behind a person's turn that consumed its report after a tool batch
- **THEN** no run starts for the wake turn and nothing is posted for it

#### Scenario: One report left

- **WHEN** a wake turn carries two reports and the turn ahead of it consumed one
- **THEN** the wake turn runs

### Requirement: A wake turn carries the earliest binding's peer and no author

The run of a wake turn SHALL carry the peer of the session's earliest binding and no message author.

#### Scenario: Peer header

- **WHEN** a wake turn calls a tool of a server that declares `peerHeader`
- **THEN** the call carries the peer id of the session's earliest binding and no peer author header

### Requirement: A person's message does not cancel a wake turn

A message that arrives while a wake turn runs SHALL get the queued acknowledgement that a message to a busy session gets, and SHALL run after the wake turn. Unlike a heartbeat turn, a wake turn SHALL NOT be cancelled by it. `/stop` and `/abort` SHALL cancel a wake turn as they cancel any run.

#### Scenario: Message during a wake turn

- **WHEN** a person posts a message while a wake turn is calling a tool
- **THEN** the person gets the queued acknowledgement, the wake turn finishes and posts its reply, and the person's turn runs next

#### Scenario: Stop

- **WHEN** a person sends `/stop` while a wake turn runs
- **THEN** the wake turn is cancelled and nothing is posted for it but the stop's own answer

### Requirement: Wake turns are quiet and post their reply under a trigger line

While a wake turn runs, the bridge SHALL post no queued acknowledgement, progress card or tool-call card for it. Its final reply SHALL be posted to every bound peer under one plain-text line that names what woke the session: the server and tool of each task and the server and event type of each event whose report the turn consumed. A reply that is empty or exactly `NO_REPLY` SHALL post nothing. A terminal error other than a cancellation SHALL post one line with the reason.

#### Scenario: Reply to an event

- **WHEN** a wake turn started by an event of type `inbox.message` from server `tracker` ends with a two-line reply
- **THEN** every bound peer gets one message: a line naming `tracker` and `inbox.message`, then the reply

#### Scenario: Several triggers

- **WHEN** a wake turn consumed a report of tool `tracker_export` and an event of type `inbox.message`
- **THEN** the line above its reply names both

#### Scenario: Nothing to say

- **WHEN** the wake turn's reply is exactly `NO_REPLY`
- **THEN** nothing is posted and no progress card or tool card was posted during the turn

#### Scenario: External relay channel

- **WHEN** the session is bound to an `external` peer
- **THEN** the relay receives one text frame with the trigger line and the reply, and no `progress` frame for the wake turn

#### Scenario: Wake turn fails

- **WHEN** the wake turn ends with a provider error
- **THEN** the bound peers get one line naming the trigger and the reason

### Requirement: The reply of a run outside the dispatcher that consumed an MCP report is posted

When a run that the bridge did not dispatch — an auto-resume for a `bash`, `task` or `monitor` report — consumes a report of a remote MCP task or of an MCP event on a bound session, the bridge SHALL post that run's final reply to the bound peers under the trigger line, as it posts a wake turn's reply. The replies of such runs that consumed no such report SHALL stay unposted, as before this change.

#### Scenario: Auto-resume turn in flight

- **WHEN** an `mcp_event` report is written while a turn started by a `bash` completion runs on a bound session, and that turn consumes it after a tool batch
- **THEN** the turn's final reply is posted under a line naming the event's server and type

#### Scenario: Auto-resume turn without an MCP report

- **WHEN** a turn started by a `bash` completion ends on a bound session without having consumed an MCP report
- **THEN** nothing is posted for it

### Requirement: Prompts of a wake turn do not wait for ever

A permission request in a wake turn SHALL be resolved by `router.permissionMode` as for any run on a bridge-owned session; where that leaves it to a person, it SHALL be denied when nobody answers within 5 minutes. A `question` call in a wake turn SHALL NOT be posted to the chat: it SHALL be answered with a hint that the question may be written as the reply.

#### Scenario: Permission mode allow

- **WHEN** a wake turn reaches a tool whose permission is `ask` and `router.permissionMode` is `allow`
- **THEN** the call runs without a prompt

#### Scenario: Permission left to a person

- **WHEN** `router.permissionMode` is `ask` and nobody answers the request for 5 minutes
- **THEN** the tool call fails with an error saying so and the wake turn goes on

#### Scenario: Question

- **WHEN** the model calls `question` in a wake turn
- **THEN** no question is posted, and the tool result says that the question can be asked in the reply
