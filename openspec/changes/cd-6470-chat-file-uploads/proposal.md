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
- The inbound route bounds the attachment bytes it holds in its queue. Past that budget it answers
  429 with `Retry-After`, as it already does when the queue is full.
- A request-bound inbound reply (`questionRequestId`) may carry attachments.
- On an interactive step, a reply with text and files answers the pending question with its text,
  and the files reach the agent as a user message right after the answer. A reply with files and
  no text does not answer the question: the question closes as unanswered and the files follow, as
  queued input does today. Input buffered between questions keeps its files.
- Session-flow steering carries files. The fixed refusal sentence is removed.
- New per-agent policy `telemetry.media`. When it allows the agent, every file in a user message is
  uploaded to Langfuse media once, de-duplicated by SHA-256. The trace input and the generation input
  show a Langfuse media token with the file name in place of the `[binary attachment: ...]`
  placeholder. The placeholder stays as the fallback when an upload fails or the policy is off.
- The file name of an attachment is kept on the stored message part, so telemetry can show it.
  What the model receives does not change.

## Capabilities

### New Capabilities

- `telemetry-media`: upload of user-message attachments to Langfuse media, the media token in trace
  and generation input, the per-agent `telemetry.media` policy, de-duplication and the fallback.

### Modified Capabilities

- `bridge-http-api`: per-route body limits with 413, the inbound attachment byte budget, and
  attachments on request-bound inbound replies.
- `interactive-step-inbox`: attachments on question replies and on buffered input; a reply with
  files and no text no longer answers a question.
- `bridge-flow-sessions`: steering carries attachments; no engine refusal reaches the client.

## Impact

- Code: `internal/bridge/service` (`http.go`, `http_inbound.go`, `question.go`,
  `interactive_inbox.go`, `native_flow_questions.go`, `session_flows.go`), `internal/inbox`,
  `internal/app/flow_sessions.go`, `internal/message` (file name on `BinaryContent`),
  `internal/llm/agent/agent.go`, `internal/llm/provider/langfuse_io.go`, `internal/langfuse`
  (media client and policy), `internal/config`.
- Config: new `telemetry.media` block; `cmd/schema/main.go` and `opencode-schema.json` regenerate in
  the same commit.
- Docs: `docs/bridge.md`, `docs/telemetry.md`.
- Storage: no migration. Steering payloads and session messages already hold attachment bytes as
  JSON; they now hold larger ones.
- External: the orchestrator needs no change; it already forwards `attachments` on external inbound.
  Self-hosted Langfuse must have media upload enabled; until it does, uploads fail and the
  placeholder is shown. This is tracked as an open task, not a precondition for merging.
- Out of scope: object storage for files, using an uploaded image as a brand logo or product
  image, video.
