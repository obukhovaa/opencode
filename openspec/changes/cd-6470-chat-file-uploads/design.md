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
  (`drainInbox` creates a text-only user message). Input with a message id closes a pending question
  with `unansweredQuestionNote` and follows the tool result as user messages.
- Session flows: `routeSessionFlowInput` (`session_flows.go`) answers any inbound with attachments
  with a fixed English sentence and drops the files. Text steering is stored as a
  `FlowSteeringMessage` JSON payload in `conversation_flow_inbox` (`LONGTEXT` on MySQL, `TEXT` on
  SQLite) and becomes user messages in `drainStoredInteraction`.
- Langfuse export is raw OTLP HTTP to `<base>/api/public/otel/v1/traces` (`internal/langfuse/
  client.go`). No SDK media handling happens, so the engine has to upload media itself. Generation
  input is capped at 400 KB (`span.go`) and shows `[binary attachment: <mime>, <N> bytes]`
  (`langfuse_io.go`). The trace input is the turn's text, or `[attachments only: N part(s)]`
  (`traceInputFor`).
- `message.Attachment.FileName` is dropped when the agent builds `BinaryContent`; only `FilePath`
  survives, and it is empty for external inbound.

Contract shared with the two sibling tracks (chat backend and frontend, agent instructions), which
this change keeps unchanged:

- Wire shape `{fileName, mimeType, content}` with base64 `content`, as the orchestrator's external
  inbound accepts it; inside the pod `bridge.Attachment{FilePath?, FileName, MimeType, Content}`.
- v1 types: `application/pdf`, `image/png`, `image/jpeg`, `image/gif`, `image/webp`, `text/csv`. The
  chat backend normalises the MIME type and refuses other types before sending. The engine does not
  filter types: the provider conversion and its note handle anything else, as today.
- Limits are owned by the chat backend (starting point about 20 MB raw and at most 5 files per
  message). The orchestrator allows 25 MiB raw and a 32 MiB body. The engine only has to accept that.
- The chat backend stores metadata only. The bytes live in the session history and in Langfuse
  media.

## Goals / Non-Goals

**Goals:**

- Every chat path that reaches an agent delivers the files or tells the agent why not. Nothing the
  engine writes about attachments reaches the client.
- One rule for files on interactive sessions, which matches how the chat UI already sends free
  text (as queued input that never answers a question).
- Langfuse shows the uploaded files, without changing what the model receives.

**Non-Goals:**

- No new file types, no type filtering and no change to `convertBinaryContent` or its notes.
- No removal of attachments from session history and no per-session size cap (see Risks).
- No change to the orchestrator. Message batches (`messages`) still carry text only; files always
  arrive on a single text-and-attachments inbound.
- No change to `POST /router/questions/{requestID}/reply`. It stays text and answers only.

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

### D2. Attachment byte budget on the inbound queue

`inboundCh` holds up to 64 inbounds. At 25 MiB each that is 1.6 GiB in one pod. `Service` keeps an
atomic count of attachment bytes accepted and not yet routed. `handleInbound` reserves the inbound's
bytes before the non-blocking send and refuses with the existing 429 body when the reservation would
pass `inboundAttachmentBudget = 128 << 20`. The reservation rides on the inbound as a `json:"-"`
field, like `DaemonAdmissionReserved`, and is released when `dispatchInbound` returns for it and on
every path that does not enqueue. A reservation is released exactly once, so a panic or an early
return cannot leak budget.

- Only the queue is budgeted. The interactive inbox keeps its 16-item cap per session, and a stored
  message lives in the database.
- 429 is what the orchestrator already retries, so no new contract.

### D3. Request-bound inbound may carry attachments

`validateInboundBody` refuses `questionRequestId` with `messages`, or with neither text nor
attachments. Text alone, attachments alone, and both are valid.

### D4. Files on an interactive session are queued input unless request-bound

The chat UI sends free text as `messages` batches, which never answer a question. A file message
arrives as a single inbound without an id. If its text answered the pending question, the same words
would answer the question with a file attached and close it as unanswered without one. So:

- Without `questionRequestId`, an inbound with attachments is queued input whether or not it has
  text. In `TryHandleQuestionReply` and the buffered-answer path it closes a pending question with
  `unansweredQuestionNote`, exactly as an id-bearing item does (the same code path, keyed on "has
  id or has attachments"), and is pushed to the inbox. `popBufferedLocked` never takes such an item
  as an answer.
- With `questionRequestId` and text, the text answers the addressed request through the existing
  codec. The files are pushed to the front of the session's inbox as one follow-up item with the
  text "The user sent these files with their answer.". The item is flagged so it can never become
  an answer or close a question, and has no id, so it is never acknowledged. The agent loop drains
  it right after the question's tool result, before the next model call.
- With `questionRequestId` and no text, the addressed request is closed as unanswered and the files
  are pushed as an ordinary queued item.
- Durable session-flow questions (`durableFlowReply`): the text answers as today. The files are
  queued as a `FlowSteeringMessage` targeted at the answering step (`TargetSessionID`,
  `TargetStepID`) with `NoQuestionRetarget` set. Its id is derived from the request id, so a retried
  reply hits the existing `GetInbox` de-duplication and stores the files once. Files without text
  are queued as plain steering, which closes the pending question as unanswered (existing rule).
- Daemon and non-interactive sessions keep today's behaviour: files ride on the prompt
  (`agent.Run`).

Alternatives considered:

- Attach the files to the `question` tool result. Rejected: tool-result media support differs by
  provider (no images or documents in OpenAI-style tool results), and a tool result is not where the
  instructions track expects client content.
- Let typed text with a file answer the question (Slack-style). Rejected for the inconsistency
  above; a Slack reviewer who attaches a file to an answer now gets the question re-asked if the
  agent still needs it, which is the documented queued-input behaviour.

### D5. The inbox item carries attachments

`internal/inbox` stays a leaf package and gains `type Attachment struct { Name, MIMEType string;
Data []byte }`, `Item.Attachments []Attachment` and an `Item.FollowUp bool` (never an answer, never
closes a question). `inboxItem` copies the inbound's attachments. `drainInbox` builds one user
message per item: a `TextContent` only when the text is non-empty, then one `BinaryContent` per
attachment. Message ids, acknowledgement and eviction notices work as before; an evicted item with
files gets the same audible notice.

### D6. Steering carries attachments

`FlowSteeringMessage` gains `Attachments []FlowAttachment` (`fileName`, `mimeType`, `content` as
base64 through `[]byte` JSON), `omitempty`, so stored payloads written before the change still
decode. `QueueFlowMessages` refuses a message only when it has neither text nor attachments.
`drainStoredInteraction` builds the same parts as D5. `routeSessionFlowInput` no longer replies
with the fixed sentence; it maps `in.Attachments` onto the message.

- Storage: a 25 MiB file becomes about 34 MiB of base64 in one `LONGTEXT` row. MySQL's
  `max_allowed_packet` must allow that; session messages already store attachment bytes as JSON in
  the same database, so the requirement is not new, only larger. Task 7.3 checks the deployed value.
- The existing failure reply `"Could not queue flow input: "+err` is a raw engine error on the text
  path too. It is not changed here; see Open Questions.

### D7. File name on the stored part

`message.BinaryContent` gains `Name string`. `agent.Run` sets it from `Attachment.FileName`, falling
back to `filepath.Base(FilePath)`. `BinaryContent` is persisted as JSON without tags, so old rows
decode with an empty `Name`. No provider reads `Name`, so the model request does not change.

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
one and ensures a media id for every hash not yet in the process cache. Uploads run concurrently and
are bounded together by `uploadTimeoutSeconds`. The trace input is then set again with media lines
(`SetTraceInput`). Attachments stored mid-run by an inbox drain go through the same ensure step
before the next model call. `genChatMessage` looks up each `BinaryContent` hash in the cache and
writes `<name>: <token>` on a hit and the existing placeholder on a miss.

- Cache: SHA-256 -> media id, bounded LRU (1024 entries), process-wide. Failures are not cached, so
  the next turn retries. After a restart the cache is empty; the next turn re-registers, Langfuse
  answers with no `uploadUrl`, and nothing is uploaded twice.
- Collecting the whole history, not only the new message, covers retries and restarts with one
  code path. Hashing 20 MB costs about 10 ms; history rarely holds more than a few files.
- The media for a replayed attachment stays linked to the trace that first registered it. Later
  traces reference it by token only. Re-registering per trace was considered and dropped: it adds a
  request per file per turn for a link the UI does not need to render the file.
- Gate (spec "Media upload SHALL be opt-in per agent"): `langfuse.ShouldUploadMedia(agentID)` =
  client enabled AND `telemetry.media.enabled` AND agent matches `telemetry.media.agents` AND
  `ShouldLogGenerationInput(agentID)`. The token only appears in input, so without input capture an
  upload would store a file nobody can reach from the trace.
- Redaction does not apply to media bytes. Text redaction stays in place for every text part. The
  per-agent opt-in is the control, which is why media is not folded into `telemetry.generations`.
- Logs on failure carry the MIME type, size, hash prefix and HTTP status, never the bytes or the
  presigned URL.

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

Example:

```json
{
  "telemetry": {
    "generations": { "enabled": true, "logInput": ["scenario-runner"] },
    "media": { "enabled": true, "agents": ["scenario-runner"] }
  }
}
```

### Agent-facing text this change adds or reuses

Reused unchanged: `unansweredQuestionNote` and the provider's unsupported-type note. New: the
follow-up line "The user sent these files with their answer.". The agent-instructions track keys
its handling off these strings, so any later wording change is agreed with it first. Neither ever
reaches the client.

## Risks / Trade-offs

- [Session history grows past the model's request limit] Files replay on every turn and are not
  stripped. Two 15 MB files in one session make a request of about 40 MB of base64, over the
  provider's limit, and every later turn of that session fails. -> Out of scope for this change.
  Flagged to the chat backend track (a per-conversation total) and listed in Open Questions.
- [Pod memory] A 40 MiB body is read whole, then decoded. -> D2 bounds the queue; the per-session
  inbox keeps its item cap.
- [MySQL `max_allowed_packet`] A large steering payload or message row is refused by the database.
  -> Task 7.3 checks the deployed value. A refused write fails the queue call as today.
- [Self-hosted Langfuse without media storage] Uploads fail and the placeholder shows. -> D8
  fallback; task 8.1 tracks enabling it.
- [First model call waits on uploads] Up to `uploadTimeoutSeconds` (15 s) in the worst case. -> The
  bound is total, not per file. A 20 MB PUT inside the region normally takes 1 to 2 s.
- [Orchestrator status for 413] The orchestrator may map 413 to `rejected` like 400. -> The chat
  backend validates limits before sending, so 413 means a limit drift between tracks. Task 9.2 checks
  the mapping.
- [Slack reviewer behaviour] A typed answer with a file attached no longer answers the question.
  -> Documented in `docs/bridge.md`; the agent re-asks if it still needs the answer.

## Migration Plan

No data migration. New fields are `omitempty` and decode from old rows. The media policy is off by
default; enable it per agent in `.opencode.json` after self-hosted Langfuse media storage is
confirmed. Rollback: revert the release; stored payloads with attachments still decode on the old
build (unknown JSON fields are ignored), the old build drops their files as today.

## Open Questions

- Should the raw text-steering failure reply (`Could not queue flow input: <err>`) also become
  agent- or frontend-voiced? It predates this change and affects text too; it needs a client-facing
  frame (for example an `undelivered` relay frame) that the chat backend renders in its own words.
- Per-conversation attachment total (Risk 1): which track owns it, and whether the engine should
  later replace older attachments with a short note once a session nears the provider's limit.
