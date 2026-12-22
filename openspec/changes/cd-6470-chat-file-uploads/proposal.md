# Proposal

## Why

Chat clients are about to send files to the agent: a brand book as a PDF, screenshots, a CSV of
prices. The daemon chat path already passes `attachments` through to the model, but four engine
gaps stop the files on the other paths or hide them from the people who debug the session:

1. `POST /router/inbound` reads at most 1 MiB of body. A file over about 0.75 MB is cut off, the
   JSON fails to parse and the route answers 400, which the orchestrator reports as `rejected`.
2. An interactive flow step reads a question's answer from `text` only, and buffers input between
   questions as text only. Files sent to an onboarding question never reach the step's agent.
3. Steering a running session flow with a file returns a fixed English sentence to the client
   ("Flow steering currently accepts text. ...") instead of delivering the file.
4. Langfuse shows `[binary attachment: application/pdf, N bytes]` where the file was. The trace
   cannot show what the client actually uploaded.

## What Changes

- `POST /router/inbound` accepts a body up to 40 MiB, enough for the orchestrator's 32 MiB external
  body cap plus the forwarding envelope. Every other `/router/*` route keeps its 1 MiB limit. A body
  over a route's limit gets 413 with a machine-readable body instead of a truncated parse and 400.
- The inbound route bounds how many large bodies it reads and decodes at once, and the attachment
  bytes it holds in memory until they are stored, delivered or dropped. Past either bound it answers
  429 with `Retry-After`, as it already does when the queue is full.
- Each batch item carries its sole identity in `messages[].id` (the client's chat entry id), and its own
  text and attachments. The chat client sends every file message as a one-item batch; c2-agent forwards items
  unchanged (CD-6518, a separate track). There is no top-level `messageId` or batch-level receipt.
  The engine keys each file-bearing item's retry receipt on its id: within the receiver's existing retry scopes
  (the 5-minute receipt, and the
  stored steering row while the run holds it) the same id is a transport retry and delivers the
  files once, a new id with
  identical text and files is a deliberate resend and is delivered again, and a different file under
  the same id is a conflict, not a replay. This is the engine's receiver dedup only; the chat backend never
  re-forwards a message whose verdict a crash left `unconfirmed`. Without an id the retry identity is derived from the peer,
  the text and the (type, SHA-256) of the files, as before; a files-only retry inside the window
  stays suppressed even when the agent has asked a newer question. Chat upload settings stay off
  until CD-6518 has landed.
- A request-bound inbound reply (`questionRequestId`) may carry attachments. A reply for a request
  that has already settled meets that request's receipt: an identical retry is a replay and a
  reply with other text or files is a `reply_conflict`; it never reaches a newer question.
- Typed text with files counts as the answer (shared with CD-6463 and CD-6471):
  on a pending question the text answers, for a one-item file batch or an in-pod reply with or without `questionRequestId`, and
  in a session flow too, on the request it names or the question the chat shows; text that selects
  no option is recorded as typed, even where the question takes no free text, never as an option
  and never as an unanswered closure; and the files reach
  the agent as a user message right after the answer. The
  answer and its files are handed over together, so the agent never wakes on the answer without
  them. On a durable session-flow question they are committed in one transaction, whether the
  reply names the request, answers the question the chat shows or was buffered. A message with
  files and no text does not answer the question: the addressed or shown question, and no other,
  closes as unanswered and the agent reads the files, as queued input does today. With no
  question shown, input with files closes no question. Input buffered between questions keeps its
  files.
- Multi-item batches retain queued-input semantics, never answer a question, and preserve every item's files in order. Text-only items retain legacy ID-only semantics in all batch sizes.
- Session-flow steering carries files on every delivery path, including steering that waits for
  the next step. Each delivery freezes its group of inbox items before it stores anything, so a
  crash before the acknowledgement, a new item arriving before recovery, or a retried step attempt
  never stores the files twice, and flow delivery events carry message
  metadata, never file bytes. The fixed refusal sentence is removed. A failure to queue chat input is logged with allowlisted diagnostics only, never raw error text, and
  reported as an `undelivered` relay frame that lists the failed input's `messages[].id`; no engine
  error text reaches the chat.
- New per-agent policy `telemetry.media`. When it allows the agent, every file in a user message is
  registered with Langfuse media, de-duplicated by (content type, SHA-256): at most once while the
  bounded cache holds it, with concurrent runs sharing one registration, and its bytes uploaded
  once. The trace input and the generation input
  show a Langfuse media token with the file name in place of the `[binary attachment: ...]`
  placeholder. The placeholder stays as the fallback when an upload fails or the policy is off.
- The file name of an attachment is kept on the stored message part, so telemetry can show it, and
  the model gets one text line `Attached file: <name> (<type>, <size>)` directly before each file.
  Each provider's user-message conversion walks the message's parts in order so the line can sit
  there. Nothing else about what the model receives changes.

## Capabilities

### New Capabilities

- `telemetry-media`: upload of user-message attachments to Langfuse media, the media token in trace
  and generation input, the per-agent `telemetry.media` policy, de-duplication and the fallback.

### Modified Capabilities

- `bridge-http-api`: per-route body limits with 413, the bound on concurrent body reads, the
  inbound attachment byte budget, per-item `messages[].id` and the retry identity of an inbound
  with files, and attachments on request-bound inbound replies.
- `interactive-step-inbox`: typed text with files answers and the files follow the answer; files
  without text close the question unanswered; attachments on buffered input; the line naming each
  file for the model.
- `bridge-flow-sessions`: steering carries attachments on every delivery path; typed text with
  files answers a pending flow question and the files follow; a queue failure reaches the chat as a
  signal that lists the message ids, never as error text.

## Impact

- Code: `internal/bridge/service` (`http.go`, `http_inbound.go`, `question.go`, `question_reply.go`,
  `interactive_inbox.go`, `native_flow_questions.go`, `session_flows.go`,
  `session_flow_questions.go`, `dispatch.go`), `internal/bridge/external` (`undelivered` relay
  frame), `internal/flowrun` (answer and follow-up in one transaction), `internal/inbox`,
  `internal/app/flow_sessions.go`, `internal/message` (file name on `BinaryContent`),
  `internal/llm/agent/agent.go`, `internal/llm/provider/langfuse_io.go`, `internal/langfuse`
  (media client and policy), `internal/config`.
- Config: new `telemetry.media` block; `cmd/schema/main.go` and `opencode-schema.json` regenerate in
  the same commit.
- Docs: `docs/bridge.md`, `docs/telemetry.md`.
- Storage: no migration. Steering payloads and session messages already hold attachment bytes as
  JSON; they now hold larger ones. Flow delivery events hold no attachment bytes.
- Session history: the chat backend's per-chat file budget covers the chats the chat backend mediates. History
  of chats through the in-pod Slack and Telegram adapters has no per-chat budget and can exceed a
  provider's request limit as files accumulate (design Risks); the engine adds no budget or
  eviction, as already settled.
- External: CD-6518 supplies unchanged batch-item passthrough, owned separately. Uploads stay off until it lands.
  Self-hosted Langfuse must have media upload enabled; until it does, uploads fail and the
  placeholder is shown. This is tracked as an open task, not a precondition for merging.
- Out of scope: object storage for files, using an uploaded image as a brand logo or product
  image, video.
