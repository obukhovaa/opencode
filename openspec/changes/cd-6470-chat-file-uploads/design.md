# Design

## Context

See proposal.md for the motivation. The current state the approach builds on:

- The daemon and free-chat path already works end to end: `handleInbound` (`http_inbound.go`) ->
  `dispatchInbound` (`inbound.go`) -> `translateAttachments` (`dispatch.go`) -> `agent.Run(...,
  attachments...)` -> `message.BinaryContent` parts on the user message (`agent.go`, the loop that
  builds `attachmentParts`, and `createUserMessage`). `convertBinaryContent` (`anthropic.go`) turns
  images, PDFs and UTF-8 `text/*` into the matching blocks and anything else into the note
  `[Attachment of unsupported media type "x" omitted (N bytes)]`. Session history keeps the bytes and
  every later turn replays them.
- `readJSON` (`http.go`) wraps every `/router/*` body in `io.LimitReader(r.Body, 1<<20)`. Past 1 MiB
  the JSON is cut off, `json.Unmarshal` fails and the handler answers 400.
- `validateInboundBody` refuses a `questionRequestId` inbound that carries attachments
  ("request-bound question reply must carry text only").
- Interactive steps: `QuestionRouter.TryHandleQuestionReply` parses the answer from `in.Text`;
  `BufferInbound` builds an `inbox.Item` whose `Text` is the only content the agent loop reads
  (`drainInbox` creates a text-only user message). Input with a message id (an item of a `messages`
  batch) closes a pending question with `unansweredQuestionNote` and follows the tool result as user
  messages. With no question
  pending, `TryHandleQuestionReply` consumes an inbound whose text matches a recently answered label
  (`wasRecentlyAnswered`, 30 s) as a stale click.
- Session flows: `routeSessionFlowInput` (`session_flows.go`) answers any inbound with attachments
  with a fixed English sentence and drops the files, and answers a failed `QueueFlowMessages` with
  the raw `"Could not queue flow input: "+err`. Text steering is stored as a `FlowSteeringMessage`
  JSON payload in `conversation_flow_inbox` (`LONGTEXT` on MySQL, `TEXT` on SQLite).
  `QueueFlowMessages` (`internal/app/flow_sessions.go`) clears every `Target*` field and
  `NoQuestionRetarget`, then targets the message at the pending question's step if one is pending.
  Targeted items become user messages in `drainStoredInteraction`; untargeted items are joined as
  text into the next step's `user_steering` arg by the run's `before` hook and acknowledged by
  `ackStoredInbox`. A message without an id gets a fresh UUID, and `GetInbox` replay checks compare
  id, text and origin only.
- Durable session-flow answers: `durableFlowReply` (`session_flow_questions.go`) commits the answer
  through `FlowRuns.AnswerQuestion`, which refuses with `ErrInputPending` (`queued_input_pending`)
  while targeted steering waits. Request-bound reply receipts (`question_reply.go`) digest
  `questionReplyInput`, which carries no attachments. `replyFlowQuestion` commits the durable
  answer for the question the conversation shows (`tryFlowQuestionReply` ->
  `TryHandleQuestionReply`) and for a buffered auto-answer (a question asked while an inbound
  waits); it computes `answerID` from `DurableAnswer{Answers}` and calls `AnswerQuestion` with no
  follow-up.
- `routeRequestQuestionReply` (`native_flow_questions.go`) calls `replyRequest` for a non-durable
  request only while `Questions.List()` still holds it, so after settlement a second reply on
  `/router/inbound` never reaches `settledReplies` and is consumed without a check.
- Steering delivery events: `ackStoredInbox` and `drainStoredInteraction` put the delivered
  `FlowSteeringMessage`s into `FlowRunEvent.Messages`, which is stored as canonical JSON in
  `conversation_flow_events` and published on SSE.
- Untargeted steering reaches a step through its prompt. `agent.Run` stores the step's prompt
  message outside the `AckInboxEvent` transaction, and the attempt loop re-sends the same prompt in
  the same step session (`resolveSession` reuses an existing session id).
- The external relay (`internal/bridge/external/relay.go`) has the frame kinds `message`, `ack`,
  `question`, `progress` and `delivered`. Progress frames carry tool failures, not input failures;
  no frame reports input the engine could not take.
- Langfuse export is raw OTLP HTTP to `<base>/api/public/otel/v1/traces` (`internal/langfuse/
  client.go`). No SDK media handling happens, so the engine has to upload media itself. Generation
  input is capped at 400 KB (`span.go`) and shows `[binary attachment: <mime>, <N> bytes]`
  (`langfuse_io.go`). The trace input is the turn's text, or `[attachments only: N part(s)]`
  (`traceInputFor`).
- `message.Attachment.FileName` is dropped when the agent builds `BinaryContent`; only `FilePath`
  survives, and it is empty for external inbound. The model never sees a file's name.

## Cross-track contract

**Shared contract.** Keep this block identical in all three changes. CD-6463 owns the numbers; the companion changes quote them without paraphrasing.

- **Shape.** On the external inbound each attachment is `{fileName, mimeType, content}`, with `content` in base64. Inside the pod it is `{filePath?, fileName, mimeType, content []byte}`. The chat client sends every file message as a one-item `messages` batch, `messages: [{id, text, attachments}]`, and batch items carry attachments under the same caps. c2-agent refuses attachments on request-bound answers, so every file message from this client reaches the pod without `questionRequestId`.
- **Types v1.** `application/pdf`, `image/png`, `image/jpeg`, `image/gif`, `image/webp` and `text/csv`. CSV is UTF-8 only. The chat backend normalises the type and refuses anything else, including a non-UTF-8 CSV (`csv_not_utf8`), before it sends.
- **Limits.** A message carries at most 5 files and 20 MiB raw. Each image is at most 3.75 MiB and each CSV at most 256 KiB. A conversation or run has a file budget: all files in one chat together may use up to 20 MiB. The value is a setting, so it can change without a code change. The chat backend owns and enforces the budget and serves it to the SPA. The engine does not evict or replace old files; we revisit that only when a real session hits the provider limit. The orchestrator independently caps decoded attachment bytes at 25 MiB and the complete request body at 32 MiB; both caps apply. The 25 MiB decoded-byte cap does not imply that 25 MiB of files fit in a 32 MiB JSON body. The chat backend validates the configurable message maximum against both caps, accounting for base64 expansion and the bounded JSON envelope. The default remains 20 MiB. The pod's `/router/inbound` accepts 40 MiB.
- **File name reaches the model.** For each file, the engine puts a short text line naming it directly before the file's own part, for example `Attached file: <name> (<type>, <size>)`. Any engine note about that file comes after this line. The chat backend has already cleaned the name (base name, no control characters, at most 255 bytes). The agent treats the name as data, the same as the file's content.
- **Engine strings the agent instructions key off.** There are four: the unsupported-media-type note, the image-omitted note `[Image omitted (N bytes): …]`, `unansweredQuestionNote`, and the follow-up line "The user sent these files with their answer." Any wording change is agreed with CD-6471 first. None of them ever reaches a client.
- **Langfuse.** Each file is uploaded once, de-duplicated by **(content type, SHA-256)**. Its media token goes in the trace input and the generation input, and the placeholder is the fallback. Upload is opt-in per agent under `telemetry.media`, and the example enables it for `example-assistant` and `example-runner`. The opt-in lands only after the infrastructure team confirms that media storage is enabled on the self-hosted instance.
- **Retention.** The chat client stores metadata only (`fileName`, `mimeType`, `size`). The bytes live only in session history and Langfuse, and nothing strips them.
- **Never a silent drop, never a raw error.** The chat distinguishes confirmed delivery, authoritative refusal and unconfirmed delivery; it never infers delivery from a missing verdict. External clients receive a machine-readable failure signal without error text. Unconfirmed delivery and engine failures use generic localized copy without claiming an alert was sent. Operational diagnostics are bounded and allowlisted: status, safe reason codes, opaque correlation ids, file count, media types and sizes; no raw bodies, file names, paths, file content or arbitrary upstream error strings. Full permitted session-history and Langfuse copies are unchanged.
- **Typed text plus files on a pending question.** Typed text with a file counts as the answer. When a person types text and attaches files in the same message, the typed text is their answer to the pending question, and the files support it and reach the agent right after it, as one follow-up item ("The user sent these files with their answer."). A message with files and no text closes the question unanswered (`unansweredQuestionNote`), and the agent reads the files. This holds whether or not the inbound carries `questionRequestId`, so it covers every file message from this client in the assistant chat and in the run chat.
- **Message identity and rollout prerequisite.** The message id has one location, the batch item's `messages[].id`; there is no top-level `messageId`. It is the client's chat entry id, never `client_msg_id`; `clientMsgId` stays c2-agent's request id and never reaches the pod. c2-agent forwards batch items with their attachments unchanged to opencode under CD-6518. The engine echoes the item id in `chat.delivered` and `undelivered.messageIds`. The same id denotes a transport retry; a new id with identical text and files denotes a deliberate resend. The engine uses the id for retry identity and failure correlation. Chat upload settings stay OFF until CD-6518 has landed. CoS owns and gates that separate track; these three tracks do not drive or implement it.
- **Backend sender outcome after a crash.** In both chats, a recorded file message whose delivery verdict is missing after a crash has an explicit, persisted `unconfirmed` outcome. It is never inferred as delivered. A same-`client_msg_id` replay returns the recorded entry and that outcome without a second forward, entry, event or budget charge. The message keeps its single budget reservation until authoritative non-delivery is known. The client sees the existing generic failure copy and an operational failure signal fires. No byte-backed backend outbox is permitted.
- **Receiver ingestion and the v1 recovery boundary.** Recovery of files already accepted into the engine inbox remains local receiver ingestion: a stored item is not stored again after a crash merely because a new inbox item arrived. This does not authorize the chat backend to re-forward an unconfirmed message. Durable cross-track receipts or reconciliation across crashes and late retries in both chats are an accepted design follow-up, to be built only if the problem occurs in practice, not a v1 merge gate. CD-6518 remains batch-item passthrough only.

The engine's machine-readable failure signal is the `undelivered` relay frame (D10).

## Goals / Non-Goals

**Goals:**

- Every chat path that reaches an agent delivers the files or tells the agent why not. Nothing the
  engine writes about attachments, and no engine error text, reaches the client.
- One rule for files on a pending question, the same in all three changes: the typed text answers
  exactly as it would without files, and the files follow right after the answer; files without
  text close the question unanswered and reach the agent as queued input.
- The model can name each file it receives.
- Langfuse shows the uploaded files.

**Non-Goals:**

- No new file types, no type filtering and no change to `convertBinaryContent` or its notes.
- No change to what the model receives other than one text line per file naming it, directly
  before the file's part (D7). The user-message conversion of each provider walks the message's
  parts in order so the line can sit before its file; every message stored today converts to the
  same request as before. Langfuse media upload changes only the exported telemetry.
- No removal of attachments from session history and no per-session size cap in the engine. The
  per-conversation or per-run budget is the chat backend's responsibility (CD-6463 D3) and covers backend-mediated
  chats only (Risks).
- No orchestrator implementation in this change. CD-6518 supplies unchanged batch-item passthrough;
  batch items carry attachments under the same caps, and the chat client sends one file message per batch.
- No change to `POST /router/questions/{requestID}/reply`. It stays text and answers only.
- No work on the `messages[].id` forwarding in c2-agent (CD-6518, owned by the Chief of Staff track).
  This change consumes it; the chat upload settings stay off until it has landed.

## Decisions

### D1. Per-route body limits, 413 past them

`readJSON` takes the route's limit and reads through `http.MaxBytesReader`. An `*http.MaxBytesError`
becomes 413 with `{"error": ..., "bodyTooLarge": true, "limitBytes": N}`. `handleInbound` passes
`inboundBodyLimit = 40 << 20`; every other caller passes `1 << 20`.

- 40 MiB is the orchestrator's 32 MiB external cap plus room for the envelope it adds when it
  forwards (`peer`, `source`, `authorId`) and for JSON escaping. The chat backend's own limit sits
  well below.
- A constant, not config. The value follows the orchestrator's cap, not a deployment choice, and a
  knob nobody needs to set is one more schema entry to keep in sync.
- Alternative: keep 400 for an oversized body. Rejected: the caller cannot tell "too large" from
  "malformed", and a truncated parse error text leaks into logs as if the JSON were broken.
- Mediated chat-platform uploads (the orchestrator forwarding a Slack file) use the same route and
  get the same limit. Daemon-mode adapters download files in-process (`slack/adapter.go`) and never
  pass through `readJSON`.

### D2. Bounded body reads and an attachment byte budget held until the bytes leave memory

Two process-wide bounds, both answered with the existing 429 body (`Retry-After: 1`,
`dispatcherSaturated: true`), which the orchestrator already retries:

1. **Concurrent body reads.** `handleInbound` takes a slot from `inboundBodySlots` (a buffered
   channel of 4) before `readJSON`, without waiting, unless the request has a valid, known
   `Content-Length` of at most 1 MiB. Unknown-length and chunked requests take a slot even if their
   body would turn out to be small. No free slot means 429 before a byte of the body is read. The slot is held
   through `readJSON`, the JSON decode (which base64-decodes `content` into `[]byte`) and
   `validateInboundBody`, and released when the handler has either refused the inbound or
   reserved its bytes (2). Only the valid, known small-length case is exempt; actual size after
   reading cannot establish an exemption.
2. **Attachment bytes held.** `Service` keeps an atomic count of the decoded attachment bytes of
   accepted inbounds that still sit in memory. `handleInbound` reserves the inbound's bytes before
   the non-blocking send and refuses when the reservation would pass
   `inboundAttachmentBudget = 128 << 20`. The reservation is an `*attachmentReservation` whose
   `Release()` runs once (`sync.Once`). It rides on the inbound as a `json:"-"` field, like
   `DaemonAdmissionReserved`, and moves with the bytes to their owner: `inboundCh`, the per-session
   dispatcher overflow, an interactive inbox item (`inbox.Item.Release func()`, so the package stays
   a leaf), a follow-up handed over with an answer (D4) and the steering path. It is released when the bytes leave memory:
   - persisted: the session's user message holding them is stored, or the `conversation_flow_inbox`
     row holding them is committed;
   - delivered: `agent.Run` has stored the user message for a daemon or free-chat prompt;
   - dropped: the inbound is refused or fails, its inbox item is evicted, its turn is stopped or
     its session is cleared, or the owner returns early or panics (each owner defers the release).

`stop_turn` (upstream #162) retains the session and its delivery hook. Its dispatcher discard
path releases each discarded inbound's reservation, and `Service.StopTurn` calls `Release` on
each item returned by `inbox.Box.Drop(sessionID)`; it must not wait for session cleanup. `Drop`
returns only still-queued items, without acknowledging them, and keeps the hook and watch.
An item already taken by a delivery drain remains that drain's responsibility, not the stop's.
All paths use the same once-only reservation, so a later deferred release or cleanup cannot
subtract its bytes twice. Releasing discarded items neither acknowledges them nor clears the
session; new input on the still-bound session reserves and releases bytes normally. This extends
existing reservation ownership only, not the stop protocol or the history-retention policy.

Worst case: 4 bodies in flight (40 MiB of JSON plus about 30 MiB decoded each, about 280 MiB) plus
128 MiB held, about 410 MiB, independent of the number of sessions. The interactive inbox keeps its
16-item cap per session on top. History loaded for a model call is outside both bounds; only
Backend-mediated chats bound it through their per-chat budget (Risks).

- Alternative: a waiting semaphore. Rejected: a waiting handler keeps its connection and body open,
  which is the memory this bound protects; 429 lets the orchestrator back off.

### D3. Request-bound inbound may carry attachments

`validateInboundBody` refuses `questionRequestId` with `messages`, or with neither text nor
attachments. Text alone, attachments alone, and both are valid.

c2-agent refuses attachments on request-bound answers, so the paths with attachments on a
request-bound reply (the request-bound cases of D4 and the request-bound part of D11) are
reachable only from in-pod adapters such as Slack and Telegram. Every file message from this client reaches the pod as a one-item `messages` batch without `questionRequestId`.

The wire has one identity location: `messages[].id`. There is no top-level `messageId`.
Each batch item carries its own text and attachments, and an item is valid with text, files, or both.
Existing body, read-slot and aggregate decoded-memory limits apply to the entire request.

### D4. Typed text answers; the files follow the answer or arrive as queued input

Shared contract: typed text with files counts as the answer, and the files
reach the agent right after it; a message with files and no text closes the question unanswered.
A one-item batch carrying files follows exactly this rule on interactive steps and session flows:
its item id is for retry and delivery correlation, not a reason to turn an answer into queued input.
In-pod request-bound replies retain the existing behavior. Text-only batch items retain their legacy
ID-only queued-input semantics in every batch size for compatibility; their call, payload and answerID do not change.
Callers cannot migrate text-only entries to one-item batches until a separate change first revises
this answer rule. The distinction remains based on files being present, not item count alone.
A multi-item batch is always queued input, never an answer: close a pending question with
`unansweredQuestionNote`, then deliver the items in order. Each item keeps its own attachments;
free-chat flattening must not drop files or move them onto another item. The chat client sends no multi-item batches.

- **Interactive step, text and files, question pending** (one-item file batch or in-pod reply):
  the text answers the question through the existing codec (`parseQuestionAnswers`; a
  request-bound reply addresses its request). The files are handed over with the answer as one
  follow-up holding the text "The user sent these files with their answer." and the files (hand-off
  below). This covers `TryHandleQuestionReply`, `routeRequestQuestionReply` and the buffered-answer
  path: when the agent asks a question while an inbound with text and files waits,
  `popBufferedLocked` takes it as the answer as it would take the text alone, and its files become
  the follow-up.
- **Interactive step, files and no text, question pending:** the question is closed with
  `unansweredQuestionNote`, exactly as by an id-bearing item, and the files follow that result as
  one queued item. `popBufferedLocked` never takes a files-only item as an answer, so a question
  asked while one waits is closed unanswered. A request-bound reply with files and no text closes
  its addressed request the same way.
- **No question pending:** an inbound with files is queued input, with or without text (D5).
  `TryHandleQuestionReply` skips the `wasRecentlyAnswered` stale-click check for an inbound with
  attachments, so a file is never consumed as a repeated click.
- **Session flows, one-item file batch or in-pod reply:** without files, `tryFlowQuestionReply` answers only for an option label or
  number that matches one pending question, and ordinary prose is steering, as today. With text
  and files, the typed text is the answer, as in an interactive step, with no exception. The
  target is explicit: the request `questionRequestId` names, or without one the question the
  conversation shows (`flowVisible[conversation]`), which is exactly the question the same input
  as steering would close (`WithSteeringQuestion`). No other pending question is answered or
  closed. Option matching never decides whether text with files answers: it only decides how the
  answer is recorded (below). When the inbound names no request and the conversation shows no
  pending question, there is nothing to answer, and the inbound is steering that carries its files
  (D6) and closes no question, also when a question of the run is live but not yet shown
  ("Explicit targets through `QueueFlowMessages`" below). Files and no text are steering, which
  closes the shown question unanswered or, request-bound, the addressed question, and never
  another one.
- **How the typed answer is recorded** (every path above, interactive and session flow,
  request-bound or not, non-durable or durable): text that selects an option by label or number,
  exactly as `parseQuestionAnswers` matches it today, records that option. Any other text is
  recorded as typed, trimmed, as the first prompt's single answer value, the way a custom answer is
  recorded today, also when the question accepts no free text. Input with attachments skips the
  `IsCustomEnabled` checks that would drop the text (`parseQuestionAnswers`), refuse it
  (`invalid_answer` in `routeRequestQuestionReply`, `normalizeQuestionReply` and
  `durableFlowReply`) or reroute it to steering. The text is never mapped to the nearest option
  and no option is marked as selected, so nothing is fabricated; the tool result shows the typed
  text as it shows a custom answer today, with no new engine string (the four strings stay
  agreed with CD-6471). On a `Multiple` question, text whose every comma-separated token selects an
  option records those options; otherwise the whole text is one typed value. A question with more
  than one prompt takes the text as its first prompt's answer, as text without files does. Input
  without attachments keeps every check exactly as today.
- Daemon and non-interactive sessions keep today's behaviour: files ride on the prompt
  (`agent.Run`).

**Hand-off on a non-durable question.** The follow-up travels with the answer, not through the
inbox, so the agent can never wake on the answer without its files, and no follow-up exists
without a recorded answer:

- `Questions.Reply` takes an optional follow-up (`question.FollowUp{Text, Attachments, Release}`).
  The answer and the follow-up are recorded under the same lock, and the waiting `question` tool
  call receives both together.
- The agent loop stores the question's tool result, then the follow-up as one user message (the D5
  parts), then drains the inbox, all before the next model call. It releases the reservation once
  the message is stored.
- When `Reply` refuses (the question was already closed by queued input, cancelled or answered),
  nothing was handed over. An inbound without `questionRequestId` is then handled as if no question
  were pending: its text and files become one queued item, so nothing is lost. A request-bound
  reply is refused exactly as the same reply without files is, and its reservation is released.
- The follow-up never closes a question, is never an answer and has no id, so it is never
  acknowledged.

**Durable session-flow questions.** A durable answer is committed by one of two functions:
`durableFlowReply` for a request-bound reply, and `replyFlowQuestion` for the question the
conversation shows (`TryHandleQuestionReply`) and for the buffered answer (`popBufferedLocked`).
All three callers pass the same optional follow-up, and both functions commit the answer and its
files together, in one transaction, so no failed write can leave an accepted answer without its
files, and nothing goes through `QueueFlowMessages` (which would clear the target, or interrupt
the question if it ran first):

- `replyFlowQuestion` takes the follow-up (`*question.FollowUp`, nil without files). On a durable
  question it computes `answerID` from `DurableAnswer{Answers, AttachmentDigest}` (D11) and passes
  the follow-up row to `AnswerQuestion`; on a non-durable question it passes the follow-up to
  `Questions.Reply` (hand-off above). Without files the call, the payload and the `answerID` are
  exactly as today.
- `FlowRuns.AnswerQuestion` takes an optional follow-up `flowrun.Inbox` row and writes it in the
  same transaction as the durable answer. The row holds a `FlowSteeringMessage` with
  `FollowUp: true`, `TargetSessionID` and `TargetStepID` of the answered question's step, the text
  "The user sent these files with their answer." and the files. Its id is derived from the request
  id and the attachment digest, and the durable `answerID` covers the attachment digest (D11).
- A `FollowUp` row never closes a question and never counts as queued input: the
  `ErrInputPending` check, `pendingFlowQuestion` retargeting and the `before` hook skip it.
  `drainStoredInteraction` delivers it to the answering step right after the question's tool
  result, before the next model call.
- When either write fails, the transaction rolls back: the question stays pending, no answer and
  no follow-up are stored, and nothing is acknowledged. `durableFlowReply` refuses with
  `question_store_unavailable`, so the caller can retry. On the shown-question path the input is
  not turned into steering (that would close the question it failed to answer); it is reported as
  an input failure (D10), its receipt is removed and its reservation released, so a resend is
  delivered. On the buffered path the item goes back to the head of the inbox with its files and
  reservation, and the pending state is restored only while the request is live, as today.
- Replay and conflict: `AnswerQuestion` compares the `answerID` on a question that is no longer
  pending. The same answer and files are a replay: nothing is written again, the follow-up row,
  whose id is derived from the request id and the attachment digest, is not stored twice, and the
  caller treats the input as answered. The same request with other files is a conflict:
  `durableFlowReply` refuses with `reply_conflict`; on the shown-question and buffered paths the
  input is handled as if no question were pending (queued input with its files, D6), never as a
  second answer.
- **Files and no text on a durable question** (request-bound): `durableFlowReply` does not run
  answer normalization, which would refuse the empty text as `invalid_answer` and drop the files.
  It queues the files through `QueueFlowMessages` as steering targeted at the addressed
  question's step ("Explicit targets through `QueueFlowMessages`" below), which closes that
  question with the unanswered tool result and delivers the files to that step (the existing rule
  for queued steering). The steering id is derived, not minted:
  `rb-<hex SHA-256 of the request id and the attachment digest>`, so a retry with the same files is a
  replay in the `GetInbox` check whether the question is still pending or already closed, and
  stores the files once. A failed queue is reported as D10 defines.

**Explicit targets through `QueueFlowMessages`.** `QueueFlowMessages` today clears every `Target*`
field and `NoQuestionRetarget` and targets the run's `pendingFlowQuestion`. Two callers need a
target it keeps:

- A request-bound files-only reply to a durable question passes its request id as the addressed
  target (`FlowSteeringMessage.AddressedRequestID`, `omitempty`). `QueueFlowMessages` resolves
  that request's durable question and targets its step and question; it never substitutes
  another pending question, so Q1's reply cannot close Q2. The `GetInbox` replay check runs first,
  so a retry with the same `rb-` id is a replay; otherwise, when the addressed question is no
  longer pending, the reply is refused as the same reply without files is (`question_not_pending`)
  and nothing is queued.
- An inbound with attachments routed by `routeSessionFlowInput` while the conversation shows no
  question carries the empty visible hint. `QueueFlowMessages` today treats an empty hint like no
  hint, so a pending question that is not yet shown would be targeted and interrupted. For input
  with attachments an empty hint sets `NoQuestionRetarget` explicitly: the message is untargeted,
  interrupts no question and reaches the next step through the `before` hook (D6). A hidden or
  newly asked question can never claim it. Text steering without attachments keeps today's
  targeting; this change does not alter it.

Alternatives considered:

- Treat text with files that selects no option of a question without free text as steering that
  closes the question unanswered, as the text alone would be. Rejected by the agreed rule: typed
  text with files is the answer with no exception, and the user's reply would reach the agent as
  an unanswered closure.
- Map such text to an option, or refuse it as `invalid_answer`. Rejected: mapping fabricates a
  selection the user did not make, and a refusal drops the files or sends error text to the chat.
- Attach the files to the `question` tool result. Rejected: tool-result media support differs by
  provider (no images or documents in OpenAI-style tool results), and a tool result is not where the
  instructions track expects client content.
- Queue the durable follow-up through `QueueFlowMessages` after the answer. Rejected: the pending
  question is gone by then, so the target is lost, the agent can reach its next model call first,
  and a failed queue leaves an accepted answer without its files.
- Push the non-durable follow-up to the front of the inbox before or after `Questions.Reply`.
  Rejected: pushed after, the agent can reach its next model call without the files; pushed
  before, an answer that loses its race leaves an orphan follow-up with no recorded answer, and a
  removal path would race the agent's drain.
- Close the question unanswered whenever a message carries files (round 2 of this change).
  Replaced by the agreed rule: the same words would answer a question without a file and fail to
  answer it with one.

### D5. The inbox item carries attachments

`internal/inbox` stays a leaf package and gains `type Attachment struct { Name, MIMEType string;
Data []byte }`, `Item.Attachments []Attachment` and `Item.Release func()` (D2). `inboxItem` copies
the inbound's attachments. `drainInbox` builds one user message per item: a `TextContent` only when
the text is non-empty, then, for each attachment, the name line (D7) and its `BinaryContent`. It
calls `Release` once the message is stored. A follow-up handed over with an answer (D4) is built
with the same parts. Message ids, acknowledgement and eviction notices work as before; an evicted
item with files gets the same audible notice and releases its reservation. The `stop_turn` caller
releases items returned by `Drop` as D2 defines, without an acknowledgement or loss of the hook.

### D6. Steering carries attachments on every delivery path

`FlowSteeringMessage` gains `Attachments []FlowAttachment` (`fileName`, `mimeType`, `content` as
base64 through `[]byte` JSON) and `FollowUp bool`, both `omitempty`, so stored payloads written
before the change still decode. `QueueFlowMessages` refuses a message only when it has neither text
nor attachments. `routeSessionFlowInput` no longer replies with the fixed sentence; it maps
`in.Attachments` onto the message and gives it the id of D11.

Both stored-steering delivery paths build the same parts as D5 (text when non-empty, then the name
line and `BinaryContent` per attachment), on the step's message and on the root-conversation copy:

- Targeted items (a pending question, a durable follow-up): `drainStoredInteraction` and
  `persistRootFlowInputs`. Today one `AckInboxEvent` transaction already stores the step's message,
  the root copy and the acknowledgement with its delivery event, under the event id
  `interaction-<hex SHA-256 of the run id, the step session id and the selected inbox ids>`. That
  transaction stays the boundary for the files too: a crash leaves all of it or none. Before the
  commit nothing is stored, and the recovered drain stores the selected items once, together with
  any targeted row queued since; none of them was stored, so the wider selection stores nothing
  twice. After the commit the items are no longer pending, so a later drain selects only rows
  queued since, under their own event id.
- The root-copy replay guard in `persistRootFlowInputs` compares the complete expected parts with
  the stored copy: the text, then the name line and the attachment digest of the files. Today it
  compares `previous.Content().String()` with `input.Text`; for files-only steering the first text
  part is the name line while `input.Text` is empty, so the replay of an acknowledged delivery
  would be refused as `flowrun.ErrConflict`.
- Untargeted items (no question pending): the run's `before` hook keeps joining their text into
  `user_steering` and now also collects their attachments, in queue order, as step attachments on
  the step context. The step runner passes them to `agent.Run(..., attachments...)`, so the step's
  first user message holds the prompt, then the name line and `BinaryContent` of each file.
  `persistRootFlowInputs` stores the same parts on the root copy. Today `_flow_inbox_ids` is
  acknowledged on the step's running state, which would acknowledge files that never arrived; the
  acknowledgement now follows the stored message. Moving the acknowledgement alone is not enough:
  a crash between the store and the acknowledgement would leave the items unacknowledged, and the
  recovered step would store the files a second time. A hash over whatever `PeekInbox` returns at
  recovery is not enough either: the hook re-peeks every pending untargeted row and replaces
  `_flow_inbox_ids`, while `QueueFlowMessages` can queue a new row at any time, so steering A stored
  under H(A) would be recovered under H(A, B) once B arrived, and stored again. Delivery therefore
  freezes its group of inbox items before it stores anything, and derives its identity from that
  group:
  - Frozen group. The `before` hook writes the group it selects into the step args as
    `_flow_inbox_group`: the step session id, the step iteration and the ordered inbox ids, never
    bytes. It replaces `_flow_inbox_ids`. The flow service already persists the step args in the
    step's `running` flow-state row (`CreateFlowState` or `UpdateFlowState` in `runStep`) before the
    first attempt calls `agent.Run`, and a recovered running step re-enters with those persisted
    args, `user_steering` included. The flow service passes the step session id and iteration to
    `BeforeStep` on its context, because the hook does not see them today.
  - Recovery keeps the group before it looks at new rows. When the hook finds a persisted
    `_flow_inbox_group` whose step session id and iteration match the step it enters, it keeps that
    group and its persisted `user_steering`. From `PeekInbox` it takes only the group's ids that are
    still pending, in the group's order, for their attachments, and adds no other row. Any other
    entry (a new step, a cycle iteration, a fallback) drops a carried group and selects anew from the
    pending untargeted rows. A row queued after the group was frozen waits for the next selection:
    the next step's `before` hook, or the drain at an interaction boundary when it is targeted.
  - The delivery message id is `steer-<hex SHA-256 of the run id, the step session id and the
    frozen group's ordered inbox ids>`. `agent.Run` takes it as an option and `createUserMessage`
    stores the step's first user message under it. Before storing, `agent.Run` looks the id up in
    the step session; when the message exists, it stores and delivers nothing again and the run
    continues on the history that already holds the files.
  - `ackStoredInbox` acknowledges the frozen group's ids through `AckInboxEvent`, with an event id
    derived from the same frozen group (today `uuid.NewString()`). Inside that one transaction it
    also stores the root copy (`persistRootFlowInputs`) and the metadata-only delivery event
    (below). A repeated acknowledgement of the same group is a replay, not a second event, and one
    that finds none of the group's ids pending is a no-op.
  - Transaction boundaries, in order: (1) the `running` flow-state row with the frozen group
    commits; (2) the step's delivery message commits under its id; (3) the acknowledgement
    transaction commits the inbox acknowledgement, the root copy and the delivery event together.
    A crash before (1) has stored nothing, so the recovered step selects anew, new rows included. A
    crash after (1) or after (2) recovers the frozen group: after (1) the recovered attempt stores
    the delivery message once, after (2) it finds it; either way (3) then runs once. A crash after
    (3) finds the message and nothing of the group left to acknowledge. Rows that arrived meanwhile
    are delivered once, by their own later selection, after the group in queue order.
  - Step-attempt retries: the attempt loop re-sends the prompt in the same session. Only the
    attempt that stores the delivery message carries the attachments; a later attempt that finds
    it stored sends its prompt without them, as a message of its own, so the model request holds
    each file once.
  - Root copy: `persistRootFlowInputs` already stores under the deterministic `rootFlowMessageID`
    inside the acknowledgement transaction, and its replay guard compares the complete parts
    (above), so a repeated acknowledgement does not store the root copy twice.
  - Scope: this is the engine's own ingestion of rows already in its inbox. It adds no retry of the
    sender, no byte outbox and no budget.
- Delivery events carry no file content. `FlowRunEvent.Messages` holds a metadata-only projection
  of each delivered message: the `FlowSteeringMessage` fields as today, `attachments` omitted, and
  `attachmentDigest` (`omitempty`, D11) when the message had files. `ackStoredInbox` and
  `drainStoredInteraction` build this projection before the event is serialized into
  `conversation_flow_events` and before it is published on SSE, so neither form holds bytes,
  `content` or base64. The projection is deterministic, so a replayed event with a derived id
  matches its stored payload. The inbox row, the step's and the root conversation's stored
  messages, and the Langfuse copies keep the full files.

- Storage: a message of 20 MiB of files (the default maximum) becomes about 27 MiB of base64 in
  one `LONGTEXT` row. MySQL's
  `max_allowed_packet` must allow that; session messages already store attachment bytes as JSON in
  the same database, so the requirement is not new, only larger. Task 7.3 checks the deployed value.
- A failed `QueueFlowMessages` is reported as D10 defines, on the text path and the file path.

### D7. File name on the stored part and in front of each file for the model

`message.BinaryContent` gains `Name string`. `agent.Run` sets it from `Attachment.FileName`, falling
back to `filepath.Base(FilePath)`, then to `attachment`. `BinaryContent` is persisted as JSON without
tags, so old rows decode with an empty `Name`. No provider reads `Name`.

Wherever a user message is built from inbound attachments (`agent.Run`, the D5 inbox drain and both
D6 steering paths), each `BinaryContent` is directly preceded by a `TextContent`
`Attached file: <name> (<type>, <size>)`, for example
`Attached file: brand-book.pdf (application/pdf, 18.4 MB)`. `<size>` is the byte length in decimal
units with one decimal (`B`, `KB`, `MB`). Any provider note for that file (unsupported type, image
omitted) comes from `convertBinaryContent` for the part that follows, so it reads after the name.
`convertBinaryContent` and its notes are unchanged. This line is the only change to what the model
receives; old history rows have no line and replay as before.

Provider conversion keeps the order of the parts. Today the Anthropic converter (which Bedrock and
Vertex AI reuse), the OpenAI, Gemini and Kimi converters build a user message from
`msg.Content().String()`, which is the first text part only, followed by `msg.BinaryContent()`.
That would drop every name line after the first and could not put a line before its file. Each of
them now walks the user message's `Parts` in order: a `TextContent` part becomes a text block when
it is not blank, and a `BinaryContent` part goes through `convertBinaryContent`, unchanged, at its
position. A user message with one text part followed by binaries, which is every user message
stored today, converts to the same request as before. `createUserMessage` no longer adds an empty
first text part for a files-only prompt, so the name lines of such a prompt reach the model too.

### D8. Langfuse media client and when it runs

`internal/langfuse` gains a media client using the same base URL and Basic credentials as the
exporter, on its own `http.Client`:

1. `POST /api/public/media` with `traceId`, `contentType`, `contentLength`, `sha256Hash` (base64 of
   the SHA-256 digest) and `field: "input"`. The response carries `mediaId` and an `uploadUrl`,
   which is null when the project already stores that content.
2. When `uploadUrl` is set: `PUT` the bytes with `Content-Type` and `x-amz-checksum-sha256`.
3. `PATCH /api/public/media/{mediaId}` with `uploadedAt`, `uploadHttpStatus`, `uploadTimeMs` and,
   on failure, `uploadHttpError`.

Verify the field names against the Langfuse OpenAPI of the deployed version before coding (task
6.1).

When: right after `startRunTrace` in `processGeneration`, before the first model call, the engine
collects every `BinaryContent` in the history that call will send (new and replayed), hashes each
one and ensures a media id for every (MIME type, SHA-256) not yet in the process cache. Uploads run
concurrently and are bounded together by `uploadTimeoutSeconds`. The trace input is then set again
with media lines (`SetTraceInput`). Attachments stored mid-run by an inbox drain go through the same
ensure step before the next model call. `genChatMessage` receives the run's telemetry agent ID and,
only when `ShouldUploadMedia(agentID)` holds, looks up each `BinaryContent` by (MIME type, SHA-256)
in the cache and writes `<name>: <token>` on a hit. On a miss, or for an agent the policy does not
allow, it writes the existing placeholder.

- Cache: (MIME type, SHA-256) -> media id, bounded LRU (1024 entries), process-wide. This is the
  uniqueness Langfuse uses (project, content type, SHA-256), so the same bytes sent with another
  type are registered again under their own media id. The engine registers a key at most once
  while it is cached, not once per process lifetime: once other files evict the entry, the next
  turn that replays the file registers it again. Langfuse then answers with no `uploadUrl`, so the
  bytes are not uploaded a second time. Failures are not cached, so the next turn retries. After a
  restart the cache is empty and the same rule applies. No unbounded registry is kept; the bound
  is the LRU's.
- In-flight coordination: the ensure step is single-flight per (MIME type, SHA-256). Sessions run
  `processGeneration` concurrently, so two runs that hold the same file and both miss the cache
  share one registration instead of issuing two. The caller that finds no in-flight call leads;
  the others wait for its result within the same total upload timeout. This holds after an
  eviction too: concurrent runs that re-register an evicted key share one registration. When the
  leader fails or
  times out, every waiter writes the placeholder, nothing is cached, and the next turn that
  replays the file tries again.
- The policy is checked on every lookup and render, not only before an upload. The cache is shared
  by every agent in the process, so a hit is never enough: an agent that has not opted in always
  gets the placeholder, even for bytes another agent uploaded.
- Collecting the whole history, not only the new message, covers retries and restarts with one
  code path. Hashing 20 MB costs about 10 ms; history rarely holds more than a few files.
- The media for a replayed attachment stays linked to the trace that first registered it. Later
  traces reference it by token only. Re-registering per trace was considered and dropped: it adds a
  request per file per turn for a link the UI does not need to render the file.
- Gate (spec "Media upload SHALL be opt-in per agent"): `langfuse.ShouldUploadMedia(agentID)` =
  client enabled AND `telemetry.media.enabled` AND agent matches `telemetry.media.agents` AND
  `ShouldLogGenerationInput(agentID)`. The token only appears in input, so without input capture an
  upload would store a file nobody can reach from the trace.
- Redaction does not apply to media bytes. Text redaction stays in place for every text part,
  including the D7 name line. The per-agent opt-in is the control, which is why media is not folded
  into `telemetry.generations`.
- Logs on failure carry only the shared contract's allowlisted diagnostics: the HTTP status, a
  safe reason code (`register_failed`, `upload_failed`, `timeout`), the media type and the size.
  They never carry the bytes, the file name, a hash, the presigned URL or Langfuse's error text.

### D9. Config and schema

```go
type MediaTelemetryConfig struct {
	Enabled              bool     `json:"enabled,omitempty"`
	Agents               []string `json:"agents,omitempty"`
	UploadTimeoutSeconds int      `json:"uploadTimeoutSeconds,omitempty"` // 0 -> 15
}
```

`TelemetryConfig.Media *MediaTelemetryConfig` (`json:"media,omitempty"`). A negative timeout warns
and falls back to 15. `cmd/schema/main.go` declares the block and `opencode-schema.json` is
regenerated in the same commit. `agents` is a list of agent ID patterns, not a map, so viper's key
case-folding does not touch it; a `viper.Unmarshal` round-trip test still guards the block.

Example opt-in after task 8.1:

```json
{
  "telemetry": {
    "generations": { "enabled": true, "logInput": ["example-assistant", "example-runner"] },
    "media": { "enabled": true, "agents": ["example-assistant", "example-runner"] }
  }
}
```

### D10. Input failures reach the chat as a signal, never as text

When the engine cannot take input it has accepted from a chat (`QueueFlowMessages` fails in
`routeSessionFlowInput`, on the text path and the file path, or the durable answer with files to
the shown question cannot be committed, D4), it:

- logs one warning with bounded, allowlisted diagnostics only, as the shared contract lists them:
  the status, the fixed `reason` code below, opaque correlation ids (conversation, run and message
  ids), the file count, the media types and the sizes. It never logs raw error text from the store
  or any other upstream, the request body, the text, file names, paths or file content; the error
  is mapped to the reason code and dropped. The permitted full copies (inbox row, session history,
  Langfuse) are unchanged;
- sends no raw error text to the peer. The raw `"Could not queue flow input: "+err` reply is removed;
- reports the failure as a machine-readable signal:
  - external relay peers (the chat backend) get a new relay frame
    `{"kind": "undelivered", "undelivered": {"messageIds": [...], "reason": "flow_input_rejected"}}`,
    symmetric to `delivered`. `messageIds` lists the failed batch items' `messages[].id` values
    (the chat client uses its chat entry ids, D11). It is empty for an input that had none, such as an in-pod adapter's; the engine
    defines no other correlation. `reason` is a fixed code, never error text. The chat backend
    renders its own generic delivery failure message;
  - in-pod adapters (Slack, Telegram, Mattermost) have no chat backend to render a signal, so the
    engine posts a generic delivery failure notice in the configured bridge locale.

The `undelivered` frame is the failure signal named in the cross-track contract. CD-6463 renders it;
task 9.4 confirms the field names with that track.

The same diagnostics rule covers the other operational warnings on this input path, which log
`err` today: the warnings in `QueueFlowMessages` after the input was accepted (question-start
reconciliation, question wakeup) and the media upload warnings of D8. They log a fixed reason code
and the allowlisted fields, never the error text.

### D11. Per-item retry identity for attachments

c2-agent (CD-6518, c2-agent MR !365) forwards `messages` items unchanged, including each item's
`id`, text and attachments. The chat client sends every file message as a one-item batch, using its chat entry
id. There is no top-level `messageId`, batch-level id or batch-level receipt. `clientMsgId` remains
outside the pod. Every receipt, delivered-cache entry, steering row and failure correlation is
per item. Id-less in-pod input retains its content-derived identity. Chat uploads stay off until
CD-6518 has landed; this change does not implement c2-agent passthrough.

Each file-bearing batch item gets a receipt covering the orchestrator's forward retry; id-less
in-pod attachment input retains the same receipt rules:

- `attachmentDigest` = SHA-256 over the ordered list of (MIME type, SHA-256 of the decoded bytes) of
  its attachments.
- `inboundKey` with an item id (`messages[].id`) = SHA-256 over the peer (`channel`, `identity`, `peerId`) and the
  id. The same id within the window is a transport retry and is delivered once. A new id with
  identical text and files is a deliberate resend and is delivered again, however soon it follows.
  The receipt also records a digest of the text and the `attachmentDigest`; the same id with other
  content is not a replay and is routed on (on session flows the stored-row check below then
  refuses it as a conflict).
- `inboundKey` without an item id (an in-pod adapter, or a caller that sends none) = SHA-256 over
  the peer, the peer's binding generation, the text and `attachmentDigest`. The binding generation
  is an in-memory counter per peer that `/reset` and every other deletion of the peer's binding
  advance, so a resend to a fresh session never matches a receipt of the old one. It lives in
  process memory like the receipts, so a restart clears both together.
- Only input without `questionRequestId` gets a receipt. A request-bound reply is deduplicated by its request id (the reply receipts and, on durable
  questions, the `answerID`), so the same text and file sent to two different questions are two
  answers.
- `handleInbound` keeps a process-wide receipt set of `inboundKey`s, at most 256 per-item entries, each kept
  for `inboundReplayWindow = 5 * time.Minute` (the TTL request-bound reply receipts already use).
  Receipt admission is atomic: check an existing key first, prune expired receipts, and reserve
  a free entry before enqueueing a new key. Never evict an unexpired receipt to admit another key.
  When all 256 entries are live, a new key gets the existing 429 saturation response with
  `Retry-After: 1` and `dispatcherSaturated: true`, without enqueueing it or minting a steering row
  id. Existing keys still follow their replay, conflict and later-question rules below; capacity
  alone never rejects a replay. A new key can enter once an entry expires or a failed route removes
  its receipt. Concurrent admissions cannot exceed 256 entries. This is the inbound receipt set,
  not the separate request-bound reply receipt set.
  A matching inbound within the window answers 202 and is not enqueued, so an orchestrator forward
  retry after a lost 202 delivers the files once. For a key derived without an id, each receipt
  also records the request id of the question its inbound answered, if any. A match within the
  window is routed as a new answer only when all three hold: the inbound has non-empty text, its
  receipt records an earlier answered question, and a question asked after the receipt was
  recorded is pending. Every other match is suppressed as a transport retry. That includes every
  files-only inbound, so a files-only retry after a lost 202 never closes a newer question
  unanswered, and text whose first delivery answered no question. An id needs no such exception,
  because the same id is the same message and a new id is a deliberate resend. The receipt
  holds digests and ids only, never text or bytes. Task 9.2 confirms the orchestrator's retry span
  fits in the window.
- A receipt whose item then fails to route (D10) is removed, so a resend after the `undelivered`
  signal is delivered. Other items retain their own receipt and reservation ownership.
- The per-run delivered cache compares both id and content digest for file-bearing items. A changed
  text or attachment digest is not silently suppressed by the legacy ID-only cache; route it onward,
  where the durable row check refuses a conflict. Text-only items keep ID-only rules in any batch size
  for compatibility: reusing a delivered id with different text is still skipped, not routed to a
  new digest conflict check.
  Delivery acknowledgements and `undelivered.messageIds` echo original item ids, never receipt ids
  or derived steering-row ids.
- File-bearing item ids identify one logical entry per originating peer (`channel`, `identity`,
  `peerId`) across that peer's sessions and runs while retry or delivery state is retained. A retry
  keeps its id; a distinct entry uses a new id. Distinct peers may reuse the same id. This is a
  retained-state requirement, not permanent or global uniqueness, and it does not change legacy
  text-only ID rules or D11's handling of changed payloads. The peer-scoped receipt has no session
  or flow-run discriminator; the delivered cache spans the peer's bound job across steps.
- On session flows the steering message id is `att-<hex SHA-256 of the item id>` for a file-bearing
  batch item. It is not the complete storage key: `QueueFlowMessages` hashes canonical origin JSON,
  a NUL separator and the steering id; the durable inbox scopes that hash by flow run. Thus distinct
  origins and runs do not collide merely because the intermediate steering id is equal.
  The id is stored with the row, so a retry after a restart, which has lost the receipt
  set, still meets the same id in `GetInbox` and stores the files once, for as long as the run
  holds the row. Without an item id the id is `att-<receipt id>`, where the receipt id is a
  random id minted when the receipt is recorded; that retry identity lasts only as long as the
  process, and a retry after a restart is delivered again. A forward retry inside the window never
  reaches `QueueFlowMessages`. The `GetInbox` duplicate and conflict check compares id, text,
  origin and `attachmentDigest` (computed from the stored payload): the same id and text with a
  different file is `flowrun.ErrConflict`, never a replay.
- Request-bound replies: `questionReplyInput` gains `AttachmentDigest string`
  (`json:"attachmentDigest,omitempty"`), so the in-memory reply receipt digest covers the files.
  Durable replies do not pass through that receipt: `durableFlowReply` computes `answerID` as
  SHA-256 of `DurableAnswer`, which gains `AttachmentDigest` (`omitempty`, so the id of an answer
  without files is unchanged). `AnswerQuestion`'s replay check on a non-pending question then tells
  a retry (same answer, same files) from a conflict, and the durable follow-up row id (D4) uses the
  same digest. The same request id with the same text and different files is `reply_conflict`,
  never a replay, on both paths and independently of the 5-minute receipt.
- Request-bound replies on `/router/inbound` after settlement: `routeRequestQuestionReply`
  consults the request-scoped settled receipt (`settledReplies`) before its live-request guard on
  `Questions.List()`, so a reply for a request that has already settled reaches the receipt check
  instead of being consumed silently. The lookup keeps today's scope: the receipt must match the
  request id and the conversation's session (otherwise `session_mismatch`), and the peer passes
  the conversation's existing authorization. The same digest is a replay and delivers nothing
  again; another digest (other text or other files) is `reply_conflict`, reported exactly as a
  refused request-bound reply without files is today, and its files are not delivered. A
  files-only reply that closes its addressed request unanswered records a receipt too, with its
  attachment digest. A settled request id never answers, closes or retargets a newer question;
  without a receipt and without a live request the reply is refused as today, never routed on.

Trade-offs: without an item id, a person who sends the same file with the same text to the same
session twice within 5 minutes gets the second one dropped, unless the first answered a question
and a newer question is pending; a files-only resend within the window is always dropped. The
agent already holds those bytes, so nothing is lost, and the chat client never takes this path because it
always sends an id. A forward retry without an id of text that answered a question, arriving after
the agent has asked its next question, is routed as an answer to that question; the orchestrator
retries within seconds (task 9.2), well before a model call usually ends with a new question.

### Sender outcome and the receiver's recovery boundary

The shared contract's sender bullets are the responsibility of the chat backend (CD-6463) and need no engine code here. After
a crash with a missing verdict, the chat backend persists the file message as `unconfirmed`, keeps its one
counted budget reservation, answers a same-`client_msg_id` replay with that outcome without a second
forward, shows the generic failure copy and fires an operational signal. The engine therefore
receives no new inbound for such a message. What the engine has already accepted into its inbox it
recovers itself, exactly once, by D6 (frozen group, delivery message id, acknowledgement
transaction), without any retry from the chat backend. The engine's retry identities keep their current
scopes and are not widened to cover the sender: the 5-minute, process-memory inbound receipts
(D11), the per-request reply receipts and durable `answerID`s, and the stored steering row's id and
content check for as long as the run holds the row. "Delivered once" for a same-id retry in this
change means a retry inside those scopes. No durable cross-track receipt or reconciliation is built
in v1; it is an accepted follow-up, built only if the problem occurs in practice. CD-6518 remains batch-item passthrough only.

### Agent-facing text this change adds or reuses

The four engine strings of the cross-track contract: the unsupported-media-type note, the
image-omitted note, `unansweredQuestionNote` (all reused unchanged) and the new follow-up line "The
user sent these files with their answer.". The D7 name line `Attached file: <name> (<type>, <size>)`
is new as well. The agent-instructions track (CD-6471) keys its handling off these strings, so any
later wording change is agreed with it first. None of them ever reaches the client.

## Risks / Trade-offs

- [Session history grows past the model's request limit] Files replay on every turn and are not
  stripped. Two 15 MB files in one session make a request of about 40 MB of base64, over the
  provider's limit, and every later turn of that session fails. -> backend-mediated chats (the
  assistant chat and the run chat) get the chat backend's configured per-chat file budget, 20 MiB by
  default for all files of one conversation or run together (CD-6463 D3), which keeps such a
  session below the limit. Chats through the in-pod Slack and Telegram adapters never pass
  through the chat backend and get no per-chat budget: their history can exceed a provider's request
  limit as files accumulate. This change keeps the supported adapters, the existing ingress and
  in-flight limits (D1, D2) and history retention as they are, and the engine still does not evict
  or replace old files. As already settled, that is revisited only when a real session hits the
  provider limit.
- [Pod memory] Bodies up to 40 MiB are read and decoded, and history with files is loaded for each
  model call. -> D2 bounds concurrent reads and decodes and holds a byte reservation until the bytes
  leave memory, about 410 MiB in the worst case. Loaded history is bounded by the chat backend's budget
  only for backend-mediated chats, not by the engine; the history risk above covers the rest.
- [MySQL `max_allowed_packet`] A large steering payload or message row is refused by the database.
  -> Task 7.3 checks the deployed value. A refused write fails the queue call, which D10 reports.
- [Self-hosted Langfuse without media storage] Uploads fail and the placeholder shows. -> D8
  fallback; task 8.1 tracks enabling it.
- [First model call waits on uploads] Up to `uploadTimeoutSeconds` (15 s) in the worst case. -> The
  bound is total, not per file. A 20 MB PUT inside the region normally takes 1 to 2 s.
- [Orchestrator status for 413] The orchestrator may map 413 to `rejected` like 400. -> The chat
  backend validates limits before sending, so 413 means a limit drift between tracks. Task 9.2 checks
  the mapping.
- [Same file sent twice within 5 minutes without an item id] D11 drops the second copy unless
  it has text, the first answered a question and a newer question is pending, or the session was
  reset. -> The agent already has the file; the
  window only has to cover the orchestrator's retry. With an item id, a new id is a new message.
- [Rollout order] The retry identity and the failure correlation of the chat client rely on c2-agent
  forwarding `messages[].id` (CD-6518). -> Chat upload settings stay off until it has landed.

## Migration Plan

No data migration. New fields are `omitempty` and decode from old rows. The media policy is off by
default; enable it per agent in `.opencode.json` after self-hosted Langfuse media storage is
confirmed. Rollback: revert the release; stored payloads with attachments still decode on the old
build (unknown JSON fields are ignored), the old build drops their files as today, and it delivers a
stored `FollowUp` row as ordinary steering text.

## Open Questions

- **Resolved** — typed text plus files on a pending question. *"When a person types a reply to a
  pending question and attaches files in the same message, does the typed text answer the question
  (files follow as a follow-up item), or does the message close the question unanswered and arrive
  as queued input?"* The agreed rule is that typed text with files counts as the answer. The typed text
  answers the question and the files arrive right after it; a message with files and no text closes
  the question unanswered and the agent reads the files. D4, the MODIFIED requirements "Bound
  questions and steering" (`bridge-flow-sessions`) and "Plain-text input SHALL answer a pending
  question as before" (`interactive-step-inbox`) and the ADDED requirements on files apply it,
  with no exception for a question that takes no free text: its typed text is recorded as typed
  (D4, "How the typed answer is recorded").
  The decision is in the cross-track contract bullet "Typed text plus files on a pending
  question", which CD-6463 and CD-6471 carry word for word.
- **Resolved** — the raw text-steering failure reply (`Could not queue flow input: <err>`). The
  standing rule settles it: never leak raw errors to the UI, show a generic delivery failure
  message, keep the failure in the logs. The shared contract bounds those logs to allowlisted
  diagnostics. The engine sends no error text into the chat on the file path or the text path; it
  logs the reason code and correlation ids, never raw error text, and reports the failure with the
  `undelivered` relay frame (D10).
- **Resolved** — the per-conversation attachment total. The chat backend owns and enforces the
  per-conversation or per-run budget (CD-6463 D3). The engine does not evict or replace old files
  now, following the decision to iterate and fix proven problems; this is revisited only when a real
  session hits the provider limit. The agreed value is 20 MiB in total for all files of one chat
  together, kept as a setting. The engine's limits bound one message and the pod's memory (D1, D2),
  not the per-chat total, so they do not change.
- **Resolved** — message identity lives only in each batch item's `messages[].id`. c2-agent forwards
  batch items unchanged (CD-6518); receipts and failure correlation are per item. File-bearing items
  use content-sensitive D11 rules; text-only items keep legacy ID-only rules (D4, D11).
