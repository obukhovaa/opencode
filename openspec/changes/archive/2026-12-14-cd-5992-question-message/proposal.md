## Why

The chat assistant runs on an adaptive-thinking Claude model. On it, text written before a tool call can come back as a progress-update thinking block, which opencode rightly keeps hidden. So an answer written before `question` never reaches the person, and the v0.36 guard (`cd-5992-answer-before-question`) does not fix that: its retry asks for reply text before the call again, which is hidden again (trace 575cff1e), and it fires only once per user message and is disarmed by any early text such as "Let me check". Tool inputs come back verbatim, so the answer has to travel as a tool input.

## What Changes

- `question` gets an optional `message` string: the agent's answer or finding, shown to the person word for word as a plain chat message directly above the question. The tool description's last bullet points at it.
- The question request carries the message (`question.Request.Message`, durable flow descriptor, HTTP API `APIQuestionRequest.message`). Auto-answered sessions ignore it.
- The `answerBeforeQuestion` guard decides per `question` call: a call with a non-blank `message` always passes; otherwise it is held back whenever a non-question tool call since the person's latest message has no visible text after it. Visible text is non-blank reply text in a later assistant message, or a delivered question that carried a message. **BREAKING (guard behaviour only):** the guard no longer fires at most once per user message and early text before the lookup no longer disarms it.
- Hold-backs are bounded: the fourth would-be hold-back in a row since the person last saw an answer is dropped with a non-error result telling the model to call `question` again with `message` or answer as its final reply, and a warning is logged. A further call without `message` after a drop ends the turn.
- The chat bridge posts the message once per question request as a plain message before the question, after the intermediate text, including when the run was cancelled before the question could be shown. The external relay sees a `message` frame, then the `question` frame; the frame schema is unchanged.
- A cancelled or dismissed question posts no `✗` line. Full-verbosity tool cards no longer dump a question's input.
- The TUI shows the message above the question in the question dialog and as plain text above the question call in the transcript.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `question-reply-guard`: the hold-back rule (repeat until answered, `message` passes, bounded with a drop), the question `message` argument and the tool description.
- `chat-bridge`: the question's message is posted before the question, also on cancel; a cancelled question posts no failure line.

## Impact

`internal/llm/tools/question.go`, `internal/question`, `internal/llm/agent` (`question_guard.go`, sequential tool dispatch), `internal/app/flow_sessions.go` (durable re-ask), `internal/api` (question request DTO), `internal/bridge/service` (question router, dispatcher), `internal/tui` (question dialog, chat list), `docs/agents.md`, `docs/bridge.md`, `AGENTS.md`. No new `.opencode.json` field, no migration, no change to the external relay frame schema. Agents without `answerBeforeQuestion` only gain the optional argument.
