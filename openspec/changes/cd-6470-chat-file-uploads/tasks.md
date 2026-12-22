## 1. Router HTTP limits and validation

- [x] 1.1 Give `readJSON` a per-route limit read through `http.MaxBytesReader`; answer an
  `*http.MaxBytesError` with 413 and `{error, bodyTooLarge: true, limitBytes}` (D1). Pass
  `40 << 20` from `handleInbound` and `1 << 20` from every other caller. Tests: a 30 MiB inbound
  with one PDF is accepted and the bytes arrive intact; a 41 MiB inbound gets 413 and nothing is
  enqueued; a 2 MiB `POST /router/send` gets 413.
- [x] 1.2 Add the body-read slots (D2.1): a non-blocking take of one of 4 slots before `readJSON`
  unless `Content-Length` is valid, known and at most 1 MiB, held through decode and validation.
  Tests: a fifth concurrent 30 MiB body gets 429 with `Retry-After: 1` and
  `dispatcherSaturated: true` before its body is read; a text-only inbound with a valid, known
  2 KiB length takes no slot; "Unknown-length small inbound during large reads" gets 429 before
  reading despite its eventual 2 KiB size; the slot is released on every refusal and after the
  reservation.
- [x] 1.3 Add the attachment byte budget (D2.2): an `*attachmentReservation` with a once-only
  `Release()`, reserved in `handleInbound`, carried through `inboundCh`, the dispatcher overflow,
  `inbox.Item.Release` and the steering path, and released when the bytes are persisted, delivered
  or dropped. Tests: over-budget inbound gets 429; bytes waiting in the overflow and in an undrained
  inbox still count; the budget is released after the user message or inbox row is stored, after an
  eviction and after `ClearSession`; text-only inbound is never refused by it; no leak after a
  client cancel, a 409 or a panic in the owner. Wire the `stop_turn` dispatcher discard and
  `Service.StopTurn`'s returned `Box.Drop` items to the same once-only release, without waiting for
  cleanup, acknowledging dropped items or removing the hook/watch. Already-drained items remain
  owned by the drain. Tests: "Stop frees the budget on a still-bound session" (queued dispatcher
  and inbox files, one release each, same byte volume accepted afterwards, old callbacks do not
  subtract new reservations) and "Stop races with an inbox drain".
- [x] 1.4 Keep `questionRequestId` validation (D3); add attachments to each `bridge.InboundMessage`.
  The only wire identity is `messages[].id`; remove top-level `messageId`. Each item accepts text,
  files, or both; existing request caps cover the entire batch. Tests parse one-item and multi-item
  batches, validate required item ids and reject empty items and request-bound batches.
- [x] 1.5 Add the retry identity (D11): `attachmentDigest` and the 5-minute receipt set (256
  entries, digests and ids only) in `handleInbound`, for inbounds with attachments and without
  `questionRequestId` only. For each file-bearing batch item the key is the peer and its item id: the same id and
  content is a retry, a new id with identical text and files is delivered, the same id with other
  content is routed on. Without one the key is derived from the peer, the binding generation (advanced
  by `/reset` and every other deletion of the binding), the text and `attachmentDigest`; that receipt
  records the question its inbound answered, and a match is routed only when it has non-empty text,
  its receipt records an earlier answered question and a question asked after the receipt is
  pending; every other match, every files-only one included, is suppressed. A receipt whose inbound fails to route is removed. Tests: "Forward retry after
  a lost 202" with and without an id (both 202, delivered once); "Deliberate resend"; "Same id,
  different file"; a different file with the same text and no id is delivered; the same text and
  file as request-bound replies to two question ids answer both; "Resend after a reset"; "Same
  answer and file for two questions"; "Files-only retry after a newer question" (Q2 stays pending
  and is not closed unanswered); "Text retry whose first delivery answered no question"; a
  same-id retry is suppressed and a new id with identical content is delivered when Q2 is pending;
  a resend after an `undelivered` failure is delivered; the
  receipt never holds text or bytes; no `clientMsgId` is read. Check existing keys first and
  atomically reserve receipt capacity before enqueueing a new key; never evict a live receipt.
  When all 256 are live, refuse new keys with the existing 429 saturation response and no new
  steering row id. Tests: "A full receipt set keeps the first retry" (with ids in free chat and
  without ids on steering), "Capacity becomes free", "Concurrent keys compete for the last receipt".
- [x] 1.6 Request-bound replies on `/router/inbound` after settlement (D11): in
  `routeRequestQuestionReply` consult `settledReplies` for the request id, within its session
  scope and the conversation's existing authorization, before the `Questions.List()` live guard;
  record a receipt with the attachment digest for a files-only reply that closes its request
  unanswered. Tests: "Identical retry after settlement", "Changed attachment after settlement"
  (`reply_conflict`, second PDF not delivered), "Identical retry after a files-only closure",
  "Changed attachment after a files-only closure", "A settled request never reaches a newer
  question", "Receipt from another session"; a reply without a receipt and without a live request
  is refused as today.

## 2. Message parts and the inbox item

- [x] 2.1 Add `inbox.Attachment`, `Item.Attachments` and `Item.Release` (D5); keep the package a
  leaf. Tests: push, drain and eviction keep attachments; a files-only item is never popped as an
  answer; `Release` runs once on drain and on eviction; the stop caller releases `Drop` results
  without acknowledging them, while subsequent input still uses the retained hook/watch (1.3).
- [x] 2.2 Add `BinaryContent.Name` and set it in `agent.Run` from `FileName`, falling back to the base
  of `FilePath`, then to `attachment` (D7). Tests: a stored row from before the change decodes with
  an empty name; no provider reads `Name` (the Anthropic, OpenAI and Gemini request bodies built
  from the same parts are equal with and without a name).
- [x] 2.3 Add one helper that builds the parts of a user message from attachments: for each one the
  `Attached file: <name> (<type>, <size>)` text part, then its `BinaryContent` (D7). Use it in
  `agent.Run`, and stop `createUserMessage` from adding an empty first text part for a files-only
  prompt. Tests: "Five files, one unreadable" (the line sits before the image-omitted note),
  "Unnamed attachment", size formatting in B, KB and MB; `convertBinaryContent` output is unchanged.
- [x] 2.4 Make `drainInbox` store text (only when non-empty) plus the parts of 2.3. Test: a
  files-only item produces a user message with no empty text part.
- [x] 2.5 Make every provider's user-message conversion walk `Parts` in order (D7): the Anthropic
  converter (also used by Bedrock and Vertex AI), OpenAI, Gemini and Kimi, plus any other converter
  that reads `Content().String()` and `BinaryContent()` for a user message. A non-blank
  `TextContent` becomes a text block; a `BinaryContent` goes through `convertBinaryContent` at its
  position. Request-level tests on every provider: text plus two files and files only produce the
  name line directly before each file and no empty text block; a message with one text part and
  binaries produces the same request body as before the change.

## 3. Interactive-step question replies

- [x] 3.1 Copy attachments in `inboxItem`; `BufferInbound` keeps them. Test: scenario "File sent
  while the agent is working".
- [x] 3.2 In `TryHandleQuestionReply`, the buffered-answer path and the
  question-asked-while-input-waits path (D4): an inbound with text and attachments answers from its
  text and hands its files over with the answer (3.3); text that selects no option is recorded as
  typed even when the question accepts no free text (D4, "How the typed answer is recorded":
  `parseQuestionAnswers` keeps unmatched text for input with attachments); an inbound with
  attachments and no text closes the question with `unansweredQuestionNote` and follows it as a
  queued item; skip `wasRecentlyAnswered` for an inbound with attachments when no question is
  pending; a one-item file batch follows this answer path, while multi-item batches never answer; text-only batch behavior is unchanged. Tests: "Typed text with a file is the answer", "Typed text with a file on a question that takes no free text", "Typed text with a file and a message id is the answer", "One-item file batch answers a pending question", "File item replay across batch sizes", "Changed file bytes bypass ID-only suppression", "Multi-item file batch closes unanswered", "Files without text while a question is pending, with a message id", "Question asked while text and a file
  wait", and the scenarios of "Input with files and no answer SHALL reach the agent as queued input"
  and "Queued input with files SHALL keep every file and SHALL NOT be taken for a repeated click"
  (including "Yes, then Yes plus a PNG within 30 s").
- [x] 3.3 Hand-off on a non-durable question (D4): `Questions.Reply` takes an optional
  `question.FollowUp`, records it with the answer under the same lock, and the waiting `question`
  tool call returns both; the agent loop stores the tool result, then the follow-up user message
  ("The user sent these files with their answer." plus the D5 parts), then drains the inbox, before
  the next model call. When `Reply` refuses, an inbound without `questionRequestId` becomes one
  queued item and a request-bound reply is refused as without files, with its reservation released.
  Use it from `TryHandleQuestionReply` and `routeRequestQuestionReply`; for input with attachments
  `routeRequestQuestionReply` skips the `IsCustomEnabled` `invalid_answer` check and records
  unmatched text as typed (D4); a request-bound reply with files and no text closes the request as
  unanswered. Tests: "Request-bound typed text with a file on a question that takes no free text",
  "Prose without a file on a question that takes no free text" (still `invalid_answer`), "Answer text and a brand book",
  "Request-bound files without text", "Agent wakes on the answer" (the next model request holds the
  files even when the agent is released at once), "Answer lost to queued input" (no follow-up text
  is delivered, and the text and file arrive as queued input).
- [x] 3.4 Text and files on a durable session-flow question (D4), on all three paths: request-bound
  (`durableFlowReply`), the question the conversation shows (`TryHandleQuestionReply` ->
  `replyFlowQuestion`) and the buffered answer (`popBufferedLocked` -> `replyFlowQuestion`).
  `replyFlowQuestion` gains the optional `*question.FollowUp` and passes it, with the attachment
  digest, to `AnswerQuestion` on a durable question and to `Questions.Reply` otherwise; both
  callers in `question.go` pass the follow-up built from the inbound or buffered item.
  `durableFlowReply` and `normalizeQuestionReply` record unmatched text as
  typed for input with attachments instead of refusing it as `invalid_answer`; extend `FlowRuns.AnswerQuestion` (SQLite and MySQL) to write the targeted `FollowUp`
  steering row in the same transaction as the answer; skip `FollowUp` rows in the `ErrInputPending`
  check, in `pendingFlowQuestion` retargeting and in the `before` hook; roll back when either write
  fails and then: `durableFlowReply` refuses with `question_store_unavailable`, the shown-question
  path reports the D10 failure signal and queues no steering, the buffered path puts the item back
  at the head of the inbox with its files. Add `AttachmentDigest` to
  `questionReplyInput` and to `DurableAnswer` (`omitempty`), so the durable `answerID` covers the
  files (D11) on every path. Tests: "Text and a file on a durable flow question", "Prose sent with a file to a durable question that
  takes no free text", "Follow-up write fails on a durable flow question", "Retried request-bound reply" (CSV stored once), "Same durable reply,
  different file" (`reply_conflict` after the 5-minute receipt has expired), "Shown durable
  question answered with a file", "Shown durable question, follow-up write fails", "Buffered
  answer with a file on a durable question", "Buffered durable answer, write fails", "Durable
  answer replayed" (on each path), and "Durable answer without files keeps its identity".
- [x] 3.5 Files and no text in a request-bound reply to a durable question (D4): `durableFlowReply`
  skips answer normalization and queues the files through `QueueFlowMessages` as steering targeted
  at the addressed question's step, passing the request id as `AddressedRequestID` so
  `QueueFlowMessages` keeps that target instead of choosing `pendingFlowQuestion` (D4, "Explicit
  targets through `QueueFlowMessages`"), with the id `rb-<hex SHA-256 of the request id and the attachment
  digest>`. Tests: "Request-bound files without text on a durable flow question" (no
  `invalid_answer`, the step's tool result states that the user has not answered, and the PDF
  follows it); "Retried request-bound files without text on a durable flow question" (a retry while
  the question is pending and one after it closed store the files once); "Files without text
  addressed to a question the conversation does not show" (Q1 closed, Q2 untouched).

## 4. Session-flow steering

- [x] 4.1 Add `FlowSteeringMessage.Attachments` and `FollowUp` (`omitempty`), relax the empty-text
  check in `QueueFlowMessages`, add the attachment digest to the `GetInbox` conflict check, and build
  the 2.3 parts in `drainStoredInteraction` and `persistRootFlowInputs` (D6). Change the
  `persistRootFlowInputs` replay guard to compare the complete expected parts, not
  `Content().String()` with `input.Text`. Tests: a payload stored before the change decodes; a
  files-only message is accepted and delivered; "Same text, different file" is
  `flowrun.ErrConflict`; "Files-only steering replayed" (the replay of an acknowledged files-only
  delivery is idempotent on the root copy).
- [x] 4.2 Remove the fixed refusal in `routeSessionFlowInput`, map `in.Attachments` and set the D11
  id: `att-<hex SHA-256 of the item id>` for each file-bearing batch item, else `att-<receipt id>`.
  Tests: no reply is sent to the peer and the step receives text plus file ("Screenshot sent while a
  flow runs"); "Retried file steering" stores the CSV once; "Retried file steering after a restart"
  (the same `messages[].id`, receipt set empty, stored once); without an id a retry after a restart is
  delivered again; "Resent after the window" (the same text and file, no id, resent after the
  receipt expired, with the first row already delivered, is stored and delivered again).
- [x] 4.3 Make `tryFlowQuestionReply` answer from the typed text of an inbound with attachments
  (D4): the target is the request `questionRequestId` names or, without one, the question the
  conversation shows (`flowVisible[conversation]`, the question its steering would close); the
  option-matching candidate filter does not apply to input with attachments. The target gets the
  text as its answer, recorded as D4 "How the typed answer is recorded" defines, and the files as
  the follow-up (3.3, or 3.4 on a durable question). No other pending question is answered or
  closed. With no request named and no question shown, the input is steering with its files that
  closes no question: for input with attachments an empty visible hint sets `NoQuestionRetarget`
  explicitly in `QueueFlowMessages`, so a live but hidden question cannot claim it; text steering
  without attachments keeps today's targeting. Files without text stay steering with their files; prose without files stays
  steering as today. Tests: "Option number sent with a file", "Prose sent with a file", "Prose sent
  with a file to a question that takes no free text" (the regression: answered as typed, the PNG
  follows at once, no steering queued), "Two pending questions", "Request id names a question the
  conversation does not show", "Files without text on a pending flow question", "No question
  shown while one is live", "Files without text while no question is shown".
- [x] 4.4 Untargeted steering with files (D6): the `before` hook collects the attachments of
  untargeted items as step attachments, the step runner passes them to `agent.Run`, the root copy
  holds the same parts, and `ackStoredInbox` runs only after that user message is stored. Freeze
  the delivery group: the hook writes `_flow_inbox_group` (step session id, iteration, ordered
  inbox ids, no bytes) into the step args in place of `_flow_inbox_ids`, so `runStep` persists it
  in the `running` flow-state row before the first attempt; the flow service passes the step
  session id and iteration to `BeforeStep` on its context; on re-entry with a persisted group for
  the same step session and iteration the hook keeps that group and its `user_steering`, takes only
  the group's still-pending rows and adds no new row; any other entry selects anew. Give the
  delivery a durable identity from the frozen group: `agent.Run` takes the delivery message id
  `steer-<hex SHA-256 of the run id, the step session id and the frozen group's ordered inbox
  ids>`, looks it up in the step session before storing and stores nothing again when it exists;
  `ackStoredInbox` acknowledges the group, stores the root copy and the metadata-only event in one
  `AckInboxEvent` transaction under an event id derived from the same group; a later attempt of
  the same step sends its prompt without the attachments once the delivery message is stored.
  Targeted items keep their one `drainStoredInteraction` transaction. Tests: "Files-only steering
  reaches the next step" (no pending question, files only, acknowledged after the message is
  stored; a failure before storing leaves the item queued); "Crash between storing and
  acknowledging" (stop after the store, recover, the step session, the model request and the root
  copy hold the PDF once); "New steering arrives before recovery" (the regression: A stored, stop
  before the acknowledgement, B queued, recover; A once in the step session, the model request and
  the root copy, acknowledged once; B once at its next selection, after A); "New steering arrives
  after the group is persisted, before the message is stored"; "New steering arrives before the
  group is persisted"; "A sender's unconfirmed message brings no new inbound"; "Step attempt
  retried" (the CSV once in the session and in the retry's model request); "Targeted steering
  after a crash" (stop before and after the transaction commits, B queued, each file once);
  "Untargeted delivery event replayed after recovery".
- [x] 4.5 Report a failed `QueueFlowMessages` as D10 defines: log one warning with the allowlisted
  diagnostics only (status, the reason code, conversation, run and message ids, file count, media
  types, sizes) and never the error text, remove the `"Could not queue flow input: "` reply, send
  the `undelivered` relay frame, with each failed batch item's id in
  `messageIds`, to external peers and the generic copy to in-pod adapters. Apply the same rule to
  the accepted-input warnings in `QueueFlowMessages` that log `err` today. Tests: "Steering store
  refuses the write", "Slack peer", "Single inbound without an id", "Batch", "Sentinels stay out
  of operational diagnostics" (capture the log output); no error text in any frame or message.
- [x] 4.6 Metadata-only delivery events (D6): `ackStoredInbox` and `drainStoredInteraction` build
  `FlowRunEvent.Messages` from a projection of each `FlowSteeringMessage` without `Attachments`,
  with `attachmentDigest` when it had files, before the event is serialized into
  `conversation_flow_events` and before it is published on SSE. The inbox row, the stored step and
  root messages and Langfuse keep the full files. Tests: "Stored delivery event" (the DB event
  payload holds no attachment `content` or base64), "Published delivery event" (the SSE event holds
  none and equals the stored one), "Replayed delivery event" (no `ErrConflict`); the step's
  stored user message still holds the bytes.

## 5. Config and schema

- [x] 5.1 Add `MediaTelemetryConfig` and `TelemetryConfig.Media` (D9); a negative timeout warns and
  falls back to 15.
- [x] 5.2 Declare the block in `cmd/schema/main.go` and regenerate `opencode-schema.json` with
  `go run cmd/schema/main.go > opencode-schema.json` in the same commit as 5.1; `make schema-check`
  passes.
- [x] 5.3 Add a `viper.Unmarshal` round-trip test for `telemetry.media` under `internal/config/`.

## 6. Langfuse media

- [x] 6.1 Check the media API (`POST /api/public/media`, presigned `PUT`, `PATCH
  /api/public/media/{mediaId}`) field names against the OpenAPI of the deployed Langfuse version and
  adjust D8 in this change if they differ.
- [x] 6.2 Implement the media client in `internal/langfuse` with the exporter's base URL and
  credentials. `httptest` tests: upload when `uploadUrl` is set; no `PUT` when it is null; 4xx,
  5xx and timeout return an error; logs hold only the status, the reason code, the media type and
  the size, never bytes, the file name, a hash, the presigned URL or Langfuse's error text.
- [x] 6.3 Add `ShouldUploadMedia(agentID)` (D8 gate) and check it on every cache lookup and render
  for the run's agent. Tests: the four scenarios of "Media upload SHALL be opt-in per agent",
  including "Another agent replays an uploaded file".
- [x] 6.4 Add the bounded (MIME type, SHA-256) -> media id LRU (1024 entries, no other registry)
  and the ensure step after `startRunTrace` and after an
  inbox drain, bounded by `uploadTimeoutSeconds` and single-flight per (MIME type, SHA-256) so
  concurrent runs share one registration; a key is registered at most once while cached and may be
  registered again after eviction, relying on Langfuse to answer without `uploadUrl` for stored
  content; set the trace input again with media lines (replacing
  `[attachments only: N part(s)]` for uploaded files). Tests: "Brand book in the first turn",
  "Replay on a later turn", "Same file sent twice", "Same bytes with a different type", "Slow
  upload", "Two runs hold the same file at once", "The leading registration fails", "Registered
  again after eviction" (a second registration, no second `PUT`), "Two runs re-register an
  evicted file at once", and a failed upload retried on the next turn.
- [x] 6.5 Write `<name>: <token>` in `langfuse_io.go` on a cache hit and keep the placeholder on a
  miss. Test: "Model request unchanged" (provider request equal with the policy on and off).

## 7. Docs and checks

- [x] 7.1 Update `docs/bridge.md`: per-route limits and 413, the attachment budget, files on
  interactive steps (typed text answers and the files follow, in session flows too, also on a
  question without free text, where the text is recorded as typed; files without
  text close the question unanswered; request-bound replies), steering with files, the optional
  `messages[].id` and the retry identity, the `undelivered` relay frame and its `messageIds`, the line naming each file and the part-order conversion.
- [x] 7.2 Update `docs/telemetry.md`: `telemetry.media`, its gate, the fallback, and that redaction
  does not cover media bytes.
- [x] 7.3 Check, read-only, the `max_allowed_packet` of the MySQL database the deployed agents use and
  record the value in the MR description; flag it if below 64 MiB. On 2026-12-22 both dev and production reported 67,108,864 bytes (64 MiB) for the global and session settings.
- [x] 7.4 Add `scripts/test/router-inbound-large-body.sh`: a freshly built binary with the bridge on
  accepts a 30 MiB external inbound and answers 413 for 41 MiB.
- [x] 7.5 Run `make test` and `./scripts/check_hidden_chars.sh`.

## 8. Self-hosted Langfuse media storage (open task, routed by the deployment owner)

- [ ] 8.1 Confirm with the infrastructure team that media upload is enabled on the self-hosted Langfuse
  instance with `LANGFUSE_S3_MEDIA_UPLOAD_*` set, the bucket host publicly
  resolvable, which bucket and region (EU), and `LANGFUSE_S3_MEDIA_MAX_CONTENT_LENGTH` of at least
  20 MiB, the per-message maximum. The implementer does not contact the infrastructure team; the deployment owner routes the question.
- [ ] 8.2 After 8.1, enable `telemetry.media` for the selected agents in their
  deployment config (outside this repo).

## 9. Cross-track alignment

- [x] 9.1 Confirm with the agent-instructions track (CD-6471) the four engine strings of the
  cross-track contract and the line `Attached file: <name> (<type>, <size>)` before release.
- [x] 9.2 Confirm how the orchestrator reports 413 and 429 from `POST /router/inbound` on external
  inbound, and that its forward retry span fits in the 5-minute window of D11; no orchestrator change
  is expected beyond the batch-item passthrough of CD-6518.
- [x] 9.3 No engine work for the per-chat file budget: the chat backend owns and enforces it (CD-6463 D3).
  The budget is 20 MiB in total for all files of one chat, kept as a setting; the engine's
  per-message and memory limits do not refer to it and stay as they are.
- [x] 9.4 Confirm the `undelivered` relay frame fields (D10), including that `messageIds` carries
  the batch item ids (`messages[].id`, chat entry ids), with the chat backend track (CD-6463), which renders
  its own generic delivery failure message.
- [x] 9.5 Before release, check that the cross-track contract's "Typed text plus files on a pending
  question" bullet reads word for word the same in CD-6463, CD-6470 and CD-6471 (agreed rule:
  typed text with files is the answer, files follow it; files without text close the question
  unanswered).

- [ ] 9.6 Rollout prerequisite: c2-agent forwarding batch items with attachments unchanged (CD-6518, c2-agent MR !365) belongs
  to the Chief of Staff's track, which this change neither drives nor implements. Before any chat
  upload setting is switched on, confirm that CD-6518 has landed; until then the settings stay off.
- [x] 9.7 No engine work for the chat backend's sender outcome (design "Sender outcome and the receiver's
  recovery boundary"): the persisted `unconfirmed` outcome, its single budget reservation and the
  no-forward replay are CD-6463's. The engine's retry identities keep their current scopes, its
  inbox recovery (4.4) needs no sender retry, and no durable cross-track receipt is built in v1.

## 10. Test plan (dev and internal apps only; read-only on client production apps)

- [ ] 10.1 Assistant page chat on a dev app: send a brand book PDF of 10 to 18 MB, two screenshots
  (PNG and JPEG) and a price CSV, one message each and then all in one message. The agent reads each
  file; the client sees no engine-written text.
- [ ] 10.2 Onboarding step chat on a dev app: while the agent waits on a question, send typed text
  with a file from the chat input (the text is the answer and the file follows it), then a file with
  no text (the question closes unanswered and the agent reads the file), and, where the UI sends
  `questionRequestId`, a file through the question reply. The step continues and the session holds
  each file once.
- [ ] 10.3 Send a screenshot while a session flow step runs; the step receives it at its next
  boundary and the client gets no refusal.
- [ ] 10.4 A file just under the chat backend's limit is delivered; an oversized one is refused by
  the chat backend before sending, never with a 413 from the engine.
- [ ] 10.5 In the Langfuse session view, each file renders from its media token in the trace input
  and the generation input; later turns show the same media id; with media storage not enabled the
  placeholder shows and every turn still completes.
- [ ] 10.6 After CD-6518 has landed, on a dev app: send the same file twice as two chat messages
  (both reach the agent), and retry one send with the same chat entry id (the agent gets it once).

Task 9.4 contract acknowledgement: CD-6463 comment 982133, corrected by comment 982143, confirms `{kind:undelivered, undelivered:{messageIds:[...], reason:flow_input_rejected}}` with batch item ids. The chat backend intentionally ignores the reason and renders its existing generic failure copy. This acknowledgement is not a downstream runtime test.

Amendment checks: all file-item receipts and delivered-cache checks compare text and attachment digests;
there is no batch-level receipt. Multi-item delivery preserves ordered per-item attachments and exactly-once
reservation release. Tests cover a changed-content durable conflict, retry across batch sizes, one-item
answer/files-only behavior, multi-item unanswered closure, cancellation and correlated delivery/failure.

Implementation amendment validation: parsed-batch regressions and both complete race-enabled make test gates pass (60 packages each, 58.6% statement coverage). The offline loopback fixture accepts 30 MiB and refuses 41 MiB inbound and 2 MiB send bodies; hidden-character checks pass. Task 9.2 was rechecked statically at c2-agent 434b38e9744925b939406b4853578240a57181a0: final429 remains runner_busy, final413 conservatively maps to502 runner_unreachable, with a configured 10.5-second HTTP/retry allowance. This is not a deployed-runtime assertion. External ownership remains with CoS/PDA:7.3 packet size;8.1/8.2 storage and deployment (OFF);9.6 CD-6518;10.1–10.6 live proofs after downstream rollout. No live tenant or deployment changes are part of this engine work.
