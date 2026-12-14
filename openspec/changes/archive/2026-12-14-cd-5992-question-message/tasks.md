## 1. Question message transport

- [x] 1.1 Add optional `message` to `questionParams` and the `question` tool schema; replace the description's last bullet with the `message` note
- [x] 1.2 Add `Request.Message`, `DurableDescriptor.Message` and the `WithMessage` / `MessageFromContext` ctx helpers; `Ask` copies the message into the request
- [x] 1.3 `Run` passes the trimmed message via ctx; the auto-answered path ignores it
- [x] 1.4 Durable flow re-ask keeps the message in the descriptor and sets it again on the re-asked request
- [x] 1.5 `APIQuestionRequest.Message`, mapped in `ConvertQuestionRequest`

## 2. Guard

- [x] 2.1 Rewrite `question_guard.go`: per-call pass / hold back / drop, window walk with visible-text rule, hold-back count, `maxQuestionHoldBacks = 3`, held-back and dropped messages
- [x] 2.2 Sequential dispatch in `agent.go`: drop the one-shot flag, count hold-backs and drops of the current message, log a warning on drop, keep both unexecuted and outside loop detection
- [x] 2.3 Rewrite the guard tests to the new rule and add the CD-5992 cases (held back twice, retry with message, two questions, text before lookup, text after latest lookup, model keeps omitting message, flag off with message)

- [x] 2.4 Count hold-backs only since the person last saw an answer (visible text or a shown question with `message`); test four recovered rounds in one user message
- [x] 2.5 A call without `message` after a drop ends the turn after its message's tool results (ended-turn result, warning, no further model call); drop text says a `question` with `message` still passes

## 3. Bridge

- [x] 3.1 `handleNewRequest`: flush intermediate text, post the message once per request ID, both before the liveness check and the queued-input and buffered-answer short-circuits; clear the posted set in `ClearSession`
- [x] 3.2 Flow-routed questions: post the message in the not-live branch of `flowQuestionBindings`
- [x] 3.3 Dispatcher: no `✗` line and no progress-card failure for a dismissed or cancelled `question` result; question tool cards summarise as `questions=N`
- [x] 3.4 Tests: message frame then question frame on the external relay; intermediate text, message, question order; cancelled request posts the message and no question; held-back, dropped and cancelled results post nothing

- [x] 3.5 The question follows its message into the thread a channel binding was rewritten to; test with a channel-only binding

## 4. TUI

- [x] 4.1 Question dialog renders the message above the question
- [x] 4.2 Chat list renders a question call's message as plain text above the call
- [x] 4.3 Tests for both

## 5. Docs and checks

- [x] 5.1 `docs/agents.md` `answerBeforeQuestion` row, `docs/bridge.md` question sections, `AGENTS.md` bullet, config and registry comments, `cmd/schema` description and `make schema` if it changes
- [x] 5.2 `go test` on the touched packages, `make test`, `./scripts/check_hidden_chars.sh`, `openspec validate --strict`
