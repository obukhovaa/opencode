# Spec Delta

## MODIFIED Requirements

### Requirement: Intermediate assistant text relay

During a bridge-dispatched run, the bridge SHALL relay to every peer bound to the
session the text of each assistant message that ended in `tool_use`, not only the
run's terminal message. Chat platforms SHALL show a header line `⌛ <tool names>` above
the text, listing the message's tool calls in call order with duplicate names kept. The
`external` channel SHALL get the text without the header. `FILE:` tokens SHALL be handled
as they are for the terminal reply.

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

The bridge SHALL hand the header to the adapter in a field of its own, separate from the
message text, and each chat adapter SHALL put it above the text itself.

This relay SHALL run at every tool-update verbosity, including with tool updates
disabled. It SHALL NOT change how tool calls, tool results or the progress card are
rendered.

**Example**

- **WHEN** an assistant message with text ends in `tool_use` with one `bash` call
- **THEN** the bridge posts `⌛ bash` followed by the text, once

#### Scenario: Several tool calls

- **WHEN** the message calls `bash` and then `question`
- **THEN** the header reads `⌛ bash, question`

#### Scenario: External channel gets no tool names

- **WHEN** an assistant message with text ends in `tool_use` with one `bash` call and the session is bound to a Slack peer and an `external` peer
- **THEN** the Slack peer gets `⌛ bash` followed by the text, and the `external` peer gets a `message` frame whose `text` is the agent's text alone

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

A message that arrives while a wake turn runs SHALL get the queued acknowledgement that a message to a busy session gets, and SHALL run after the wake turn. Unlike a heartbeat turn, a wake turn SHALL NOT be cancelled by it. An inbound of the source `notice`, which is automatic context and not a person's message, SHALL wait in the dispatcher's queue in the same way and SHALL NOT cancel a wake turn either. `/stop` and `/abort` SHALL cancel a wake turn as they cancel any run.

#### Scenario: Message during a wake turn

- **WHEN** a person posts a message while a wake turn is calling a tool
- **THEN** the person gets the queued acknowledgement, the wake turn finishes and posts its reply, and the person's turn runs next

#### Scenario: Notice during a wake turn

- **WHEN** an inbound of the source `notice` arrives while a wake turn is calling a tool
- **THEN** the wake turn finishes and posts its reply, and the notice is handled after it as ordinary input

#### Scenario: Stop

- **WHEN** a person sends `/stop` while a wake turn runs
- **THEN** the wake turn is cancelled and nothing is posted for it but the stop's own answer

### Requirement: Wake turns are quiet and post their reply under a trigger line

While a wake turn runs, the bridge SHALL post no queued acknowledgement, progress card or tool-call card for it. Its final reply SHALL be posted to every bound peer under one plain-text line that names what woke the session: the server and tool of each task and the server and event type of each event whose report the turn consumed. A reply that is empty or exactly `NO_REPLY` SHALL post nothing. A terminal error other than a cancellation SHALL post one line with the reason.

#### Scenario: Reply to an event

**Background for all scenarios in this requirement**

A peer that takes run progress as state (the `external` channel) SHALL get no run progress for a wake turn, not for a failed tool call either, as for a heartbeat turn. It SHALL get the line of a terminal error without the reason, as it gets the failure line of any run.

**Example**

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

#### Scenario: Tool call fails in a wake turn

- **WHEN** a tool call of a wake turn fails and the session is bound to an `external` peer
- **THEN** the relay receives no `progress` frame and no text frame for that failure

#### Scenario: Wake turn fails

- **WHEN** the wake turn ends with a provider error and the session is bound to a Slack peer and an `external` peer
- **THEN** the Slack peer gets one line naming the trigger and the reason, and the `external` peer gets the same line without the reason

### Requirement: The reply of a run outside the dispatcher that consumed an MCP report is posted

When a run that the bridge did not dispatch — an auto-resume for a `bash`, `task` or `monitor` report — consumes a report of a remote MCP task or of an MCP event on a bound session, the bridge SHALL post that run's final reply to the bound peers under the trigger line, as it posts a wake turn's reply. The replies of such runs that consumed no such report SHALL stay unposted, as before this change.

#### Scenario: Auto-resume turn in flight

- **WHEN** an `mcp_event` report is written while a turn started by a `bash` completion runs on a bound session, and that turn consumes it after a tool batch
- **THEN** the turn's final reply is posted under a line naming the event's server and type

#### Scenario: Auto-resume turn without an MCP report

- **WHEN** a turn started by a `bash` completion ends on a bound session without having consumed an MCP report
- **THEN** nothing is posted for it

### Requirement: Permission requests of a chat-bound session are asked in the chat under `ask`

With `router.permissionMode` `ask`, a permission request of a bound session, or of a subagent session under it, SHALL be posted to the bound peers as one prompt that names the tool and what it would do and offers allow once, allow for the session and deny. The first answer of a bound peer SHALL resolve the request. `allow` and `deny` SHALL keep their meaning, and so SHALL an unset mode except in a wake turn. A request whose prompt can be posted to no peer SHALL be denied.

#### Scenario: Turn a person started

**Background for all scenarios in this requirement**

The prompt SHALL be rendered by the path that renders a question: native controls where the adapter has them and `router.questionMode` is `interactive`, text otherwise, and a `question` frame on the external relay. It SHALL name the agent, the tool, the action and the request's description, cut to 500 characters and redacted like a tool card. It SHALL NOT be a `question` call: it SHALL need no question service, SHALL be posted with `questionMode` disabled, and SHALL write nothing into the session.

An answer SHALL be a click on a choice, the choice's word sent as the whole message (`allow`, `always`, `deny`, and their words in the bridge's other locale), or a request-bound reply (see `bridge-http-api`). Any other message of a peer SHALL be handled as it would be without the prompt. The prompt SHALL then show the answer that was given.

An inbound of the source `notice` SHALL never answer the prompt, whatever its text or the request id it carries holds, as it never answers a question. It SHALL NOT be held back for the prompt: it SHALL be handled as it would be without the prompt.

The prompt SHALL be posted only once no question of the same session is pending. The request SHALL stay answerable on the process's own prompt surface; when it is answered there, or ends unanswered, the prompt SHALL be closed with a line saying so.

A request in a turn that an MCP event or a report of a remote MCP task started SHALL be denied after 5 minutes without an answer (see "Prompts of a wake turn do not wait for ever"). A request in any other turn SHALL wait until it is answered or its run ends.

Under an unset mode the same prompt SHALL be posted for the requests of a turn that an MCP event or a report of a remote MCP task started, and for no other request (see "Prompts of a wake turn do not wait for ever").

**Example**

- **WHEN** a turn that a chat message started reaches a tool whose permission is `ask`, in a process with `router.permissionMode: "ask"`
- **THEN** every bound peer gets one prompt naming the tool, and the tool runs after a peer chose allow once

#### Scenario: Allow for the session

- **WHEN** a peer chooses allow for the session and the run then calls the same tool with the same action and path
- **THEN** the second call runs without a prompt

#### Scenario: Deny

- **WHEN** a peer chooses deny
- **THEN** the tool call fails as a denied permission does and the run goes on

#### Scenario: Typed answer

- **WHEN** a peer of a channel without native controls sends the message `allow`
- **THEN** the request is granted and that message starts no turn

#### Scenario: Another message while the prompt waits

- **WHEN** a peer sends an ordinary message while the prompt waits
- **THEN** the message is queued behind the run as any message to a busy session, and the prompt stays open

#### Scenario: Notice while the prompt waits

- **WHEN** an inbound of the source `notice` with the text `allow` arrives while the prompt waits
- **THEN** the request stays unanswered, the prompt stays open, and the notice is queued behind the run as ordinary input

#### Scenario: Subagent session

- **WHEN** a subagent of a bound session reaches a tool whose permission is `ask`
- **THEN** the prompt is posted to the peers bound to the root session

#### Scenario: Question tool disabled

- **WHEN** `router.questionMode` is unset and `router.permissionMode` is `ask`
- **THEN** the prompt is posted as text and a typed answer resolves it

#### Scenario: Run stopped

- **WHEN** a peer sends `/stop` while the prompt waits
- **THEN** the request is denied, the run ends, and the prompt is closed

#### Scenario: Answered elsewhere

- **WHEN** the request is approved through the process's own prompt surface while the chat prompt waits
- **THEN** the tool runs and the chat prompt is closed with a line saying that it was answered

#### Scenario: No peer can be reached

- **WHEN** posting the prompt fails for every bound peer
- **THEN** the request is denied at once with a tool error that says so

#### Scenario: Mode allow

- **WHEN** `router.permissionMode` is `allow`
- **THEN** the request is granted at once and no prompt is posted

#### Scenario: Mode unset, turn a person started

- **WHEN** `router.permissionMode` is unset and a turn that a chat message started reaches a tool whose permission is `ask`
- **THEN** no prompt is posted to the chat and the request is left to the process's own prompt surface

### Requirement: The permission mode covers dedicated event sessions

A session that a bridge process keeps for MCP events that name no session (see `mcp-event-subscriptions`) is bound to no chat. `router.permissionMode` `allow` and `deny` SHALL resolve the permission requests of such a session, and of subagent sessions under it, at once, as for a bound session. Under `ask` and an unset mode they SHALL follow the process's own prompt surface, and no prompt SHALL be posted to any chat.

#### Scenario: Mode allow

- **WHEN** a turn in a dedicated session reaches a tool whose permission is `ask` and `router.permissionMode` is `allow`
- **THEN** the call runs without a prompt

#### Scenario: Mode deny

- **WHEN** `router.permissionMode` is `deny`
- **THEN** the call is denied at once

#### Scenario: Mode ask

- **WHEN** `router.permissionMode` is `ask` and nobody answers the request on the process's own prompt surface for 5 minutes
- **THEN** the tool call fails with an error saying so, no chat received a prompt, and the turn goes on

#### Scenario: Agent rule denies

- **WHEN** `router.permissionMode` is `allow` and the dedicated session's agent has a `permission` rule that denies the call
- **THEN** the call is denied

### Requirement: Prompts of a wake turn do not wait for ever

A permission request in a wake turn, of the bound session or of a subagent the turn spawned, SHALL be resolved at once under `router.permissionMode` `allow` and `deny`, and SHALL be asked in the chat, by the prompt of the `ask` mode, under `ask` and under an unset mode alike. It SHALL be denied when nobody answers within 5 minutes. A `question` call in a wake turn SHALL NOT be posted to the chat: it SHALL be answered with a hint that the question may be written as the reply.

#### Scenario: Permission mode allow

- **WHEN** a wake turn reaches a tool whose permission is `ask` and `router.permissionMode` is `allow`
- **THEN** the call runs without a prompt

#### Scenario: Asked in the chat

- **WHEN** `router.permissionMode` is `ask` and a wake turn reaches a tool whose permission is `ask`
- **THEN** the bound peers get the permission prompt, and the call runs after a peer allowed it

#### Scenario: Mode unset

- **WHEN** `router.permissionMode` is unset and a wake turn reaches a tool whose permission is `ask`
- **THEN** the bound peers get the same permission prompt as under `ask`, and the call runs after a peer allowed it

#### Scenario: Subagent of a wake turn

- **WHEN** `router.permissionMode` is unset and a subagent that a wake turn spawned reaches a tool whose permission is `ask`
- **THEN** the prompt is posted to the peers bound to the root session

#### Scenario: Nobody answers

- **WHEN** `router.permissionMode` is `ask` or unset and nobody answers the prompt of a wake turn for 5 minutes
- **THEN** the tool call fails with an error saying so, the prompt is closed with a line saying that it expired, and the wake turn goes on

#### Scenario: Answered on the process's own prompt surface

- **WHEN** `router.permissionMode` is unset and the request of a wake turn is approved through the process's own prompt surface while the chat prompt waits
- **THEN** the tool runs and the chat prompt is closed with a line saying that it was answered

#### Scenario: Question

- **WHEN** the model calls `question` in a wake turn
- **THEN** no question is posted, and the tool result says that the question can be asked in the reply
