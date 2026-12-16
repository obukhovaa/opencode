## 1. Router HTTP limits and validation

- [ ] 1.1 Give `readJSON` a per-route limit read through `http.MaxBytesReader`; answer an
  `*http.MaxBytesError` with 413 and `{error, bodyTooLarge: true, limitBytes}` (D1). Pass
  `40 << 20` from `handleInbound` and `1 << 20` from every other caller. Tests: a 30 MiB inbound
  with one PDF is accepted and the bytes arrive intact; a 41 MiB inbound gets 413 and nothing is
  enqueued; a 2 MiB `POST /router/send` gets 413.
- [ ] 1.2 Add the inbound attachment byte budget (D2): reserve in `handleInbound`, release exactly
  once when routing ends and on every non-enqueue path. Tests: over-budget inbound gets 429 with
  `Retry-After: 1` and `dispatcherSaturated: true`; budget is released after routing; text-only
  inbound is never refused by it; no leak after a client cancel or a 409.
- [ ] 1.3 Change `validateInboundBody` for `questionRequestId` (D3). Tests: text, attachments and
  both are accepted; `messages` or neither gets 400.

## 2. Message parts and the inbox item

- [ ] 2.1 Add `inbox.Attachment`, `Item.Attachments` and `Item.FollowUp` (D5); keep the package a
  leaf. Tests: push, drain and eviction keep attachments; a `FollowUp` item is never popped as an
  answer.
- [ ] 2.2 Add `BinaryContent.Name` and set it in `agent.Run` from `FileName`, falling back to the base
  of `FilePath` (D7). Tests: a stored row from before the change decodes with an empty name; the
  Anthropic, OpenAI and Gemini request bodies are equal with and without a name.
- [ ] 2.3 Make `drainInbox` store text (only when non-empty) plus one `BinaryContent` per attachment.
  Test: a files-only item produces a user message with no empty text part.

## 3. Interactive-step question replies

- [ ] 3.1 Copy attachments in `inboxItem`; `BufferInbound` keeps them. Test: scenario "File sent
  while the agent is working".
- [ ] 3.2 Treat an inbound with attachments and no `questionRequestId` as queued input in
  `TryHandleQuestionReply`, the buffered-answer path and the question-asked-while-input-waits path
  (D4). Tests: the four scenarios of "Input with files SHALL reach the agent as queued input", and
  "Typed text with a file is not an answer".
- [ ] 3.3 Request-bound reply with files on a non-durable question (`routeRequestQuestionReply`):
  text answers, files follow as a front-pushed `FollowUp` item with "The user sent these files with
  their answer."; files without text close the request as unanswered. Tests: "Answer text and a
  brand book", "Request-bound files without text".
- [ ] 3.4 Request-bound reply with files on a durable session-flow question: queue the files as
  targeted steering with an id derived from the request id (D4). Test: "Retried request-bound reply"
  stores the CSV once.

## 4. Session-flow steering

- [ ] 4.1 Add `FlowSteeringMessage.Attachments` (`omitempty`), relax the empty-text check in
  `QueueFlowMessages`, build parts in `drainStoredInteraction` (D6). Tests: a payload stored before
  the change decodes; a files-only message is accepted and delivered.
- [ ] 4.2 Remove the fixed refusal in `routeSessionFlowInput` and map `in.Attachments`. Test: no
  reply is sent to the peer and the step receives text plus file ("Screenshot sent while a flow
  runs").
- [ ] 4.3 Make `tryFlowQuestionReply` treat an inbound with attachments and no `questionRequestId`
  as steering even when its text matches an option. Test: "File sent while a flow question is
  pending".

## 5. Config and schema

- [ ] 5.1 Add `MediaTelemetryConfig` and `TelemetryConfig.Media` (D9); a negative timeout warns and
  falls back to 15.
- [ ] 5.2 Declare the block in `cmd/schema/main.go` and regenerate `opencode-schema.json` with
  `go run cmd/schema/main.go > opencode-schema.json` in the same commit as 5.1; `make schema-check`
  passes.
- [ ] 5.3 Add a `viper.Unmarshal` round-trip test for `telemetry.media` under `internal/config/`.

## 6. Langfuse media

- [ ] 6.1 Check the media API (`POST /api/public/media`, presigned `PUT`, `PATCH
  /api/public/media/{mediaId}`) field names against the OpenAPI of the deployed Langfuse version and
  adjust D8 in this change if they differ.
- [ ] 6.2 Implement the media client in `internal/langfuse` with the exporter's base URL and
  credentials. `httptest` tests: upload when `uploadUrl` is set; no `PUT` when it is null; 4xx,
  5xx and timeout return an error; logs never contain bytes or the presigned URL.
- [ ] 6.3 Add `ShouldUploadMedia(agentID)` (D8 gate). Tests: the three scenarios of "Media upload
  SHALL be opt-in per agent".
- [ ] 6.4 Add the SHA-256 -> media id LRU and the ensure step after `startRunTrace` and after an
  inbox drain, bounded by `uploadTimeoutSeconds`; set the trace input again with media lines
  (replacing `[attachments only: N part(s)]` for uploaded files). Tests: "Brand book in the first
  turn", "Replay on a later turn", "Same file sent twice", "Slow upload", and a failed upload retried
  on the next turn.
- [ ] 6.5 Write `<name>: <token>` in `langfuse_io.go` on a cache hit and keep the placeholder on a
  miss. Test: "Model request unchanged" (provider request equal with the policy on and off).

## 7. Docs and checks

- [ ] 7.1 Update `docs/bridge.md`: per-route limits and 413, the attachment budget, files on
  interactive steps (queued-input rule, request-bound replies), steering with files, and the change
  for a Slack reviewer who attaches a file to a typed answer.
- [ ] 7.2 Update `docs/telemetry.md`: `telemetry.media`, its gate, the fallback, and that redaction
  does not cover media bytes.
- [ ] 7.3 Check, read-only, the `max_allowed_packet` of the MySQL database the C3 agents use and
  record the value in the MR description; flag it if below 64 MiB.
- [ ] 7.4 Add `scripts/test/router-inbound-large-body.sh`: a freshly built binary with the bridge on
  accepts a 30 MiB external inbound and answers 413 for 41 MiB.
- [ ] 7.5 Run `make test` and `./scripts/check_hidden_chars.sh`.

## 8. Self-hosted Langfuse media storage (open task, routed by the C3 Chief of Staff)

- [ ] 8.1 Confirm with AI Platform that media upload is enabled on the self-hosted Langfuse
  (`langfuse.ai.pianocore.net`): `LANGFUSE_S3_MEDIA_UPLOAD_*` set, the bucket host publicly
  resolvable, which bucket and region (EU), and `LANGFUSE_S3_MEDIA_MAX_CONTENT_LENGTH` of at least
  25 MiB. The implementer does not contact AI Platform; the C3 Chief of Staff routes the question.
- [ ] 8.2 After 8.1, enable `telemetry.media` for the C3 agents in their deployment config (outside
  this repo).

## 9. Cross-track alignment

- [ ] 9.1 Confirm with the agent-instructions track the reused notes and the new line "The user sent
  these files with their answer." before release.
- [ ] 9.2 Confirm how the orchestrator reports 413 and 429 from `POST /router/inbound` on external
  inbound; no orchestrator change is expected.
- [ ] 9.3 Report the per-conversation attachment total (design Risk 1) to the chat backend track.

## 10. Test plan (dev and internal apps only; read-only on client production apps)

- [ ] 10.1 Piano AI page chat on a dev app: send a brand book PDF of 10 to 18 MB, two screenshots
  (PNG and JPEG) and a price CSV, one message each and then all in one message. The agent reads each
  file; the client sees no engine-written text.
- [ ] 10.2 Onboarding step chat on a dev app: while the agent waits on a question, send a file from
  the chat input (queued-input path) and, where the UI sends `questionRequestId`, through the
  question reply. The step continues and the session holds the files once.
- [ ] 10.3 Send a screenshot while a session flow step runs; the step receives it at its next
  boundary and the client gets no refusal.
- [ ] 10.4 A file just under the chat backend's limit is delivered; an oversized one is refused by
  the chat backend before sending, never with a 413 from the engine.
- [ ] 10.5 In the Langfuse session view, each file renders from its media token in the trace input
  and the generation input; later turns show the same media id; with media storage not enabled the
  placeholder shows and every turn still completes.
