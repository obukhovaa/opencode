## Context

See proposal.md - Why. The v0.36 guard lives in `internal/llm/agent/question_guard.go` and phase 1 of `streamAndHandleEvents` (`agent.go`). Its state is derived from the session: the window starts after the last non-synthetic user message and the guard's own marker results in it. Every question reaches a surface through `question.Service.Ask`, which publishes a `question.Request`; the bridge's `QuestionRouter.handleNewRequest` fans it out, the TUI shows `dialog/question.go`, and the HTTP API exposes `APIQuestionRequest`. The external relay frame shape is a pinned contract with the orchestrator.

## Goals / Non-Goals

**Goals:**
- An answer reaches the person through a tool input, which no provider hides.
- The guard holds back until the answer is visible, never loops forever, and never surfaces as a failure.
- The message is shown wherever the question is shown, and also when the run is cancelled before it.

**Non-Goals:**
- No new `.opencode.json` field, no prompt or relay schema change.
- No persistence of guard state beyond tool results already in the session.

## Decisions

- **Ctx helpers instead of a new `Ask` parameter.** `question.WithMessage` / `MessageFromContext` mirror `WithToolCallID`; `Ask` copies the message into the request. The `Service` interface, its mocks and its call sites stay unchanged. Alternative: an `Ask(ctx, sessionID, message, questions)` signature, which touches every caller and mock for one optional field.
- **Per-call decision from the window, no flag.** Immediately before each sequential `question` call the guard walks the window in order with one `pending` bit: a non-question call sets it, non-blank text in a later assistant message or a delivered question with a message clears it. Text parts precede tool calls in a message, so text in the lookup's own message does not clear it. Held-back count = marker results since the latest visible text, plus calls held back or dropped earlier in the current message (kept per call id, since those results are not in history yet); visible text resets it, so a recovered round does not use up the bound. Alternative: keep the one-shot flag and change only the hint, which is what failed in trace 575cff1e.
- **Bound of 3, then drop with a non-error result.** A model that never fills `message` would otherwise loop until `maxTurns`. The drop tells it to call `question` again with `message` or answer as its final reply; a warning makes it visible in logs and Langfuse. A further call without `message` after a drop ends the turn after that message's tool results, so the stop does not depend on the model following the drop text and never shows an unanswered question. Both results are non-error because the bridge posts every error result as a `✗` line. They stay `unexecuted`, so they neither count as progress nor reset loop detection.
- **Bridge posts the message before the liveness check.** `handleNewRequest` resolves the bindings, flushes intermediate text, then posts the message once per request ID (tracked in the router, cleared by `ClearSession`), and only then checks that the request is still pending. A cancelled run therefore still shows the answer. When a flow controller is configured, `flowQuestionBindings` decides liveness first; its not-live branch posts the message to the conversation's bindings before returning. A deferred flow question (another question of the conversation is visible) posts its message when it surfaces, so message and question stay together. An already-answered durable replay posts nothing.
- **Plain `svc.Send` for the message.** It yields a `kind:"message"` relay frame and an ordinary chat post on native adapters. Alternative: a `message` field on the question frame, which changes the pinned relay contract.
- **No `✗` for a cancelled question.** The dispatcher treats a `question` error result whose content is the tool's dismissed text or the agent's cancelled-call text as not failed: no `✗` line and no failure on the progress card. A content check is used because the result reaches the parts goroutine before the run's terminal event, so the run's cancel error is not known yet. Other tools are unaffected.
- **Full-verbosity tool cards summarise a question as `questions=N`.** Before, the unknown-tool fallback dumped the raw input, which would repeat the message.
- **TUI.** The dialog renders the message wrapped to its width between the title and the question. The chat list renders a question call's message as plain assistant text above the call, so it stays in the transcript after the dialog closes.

## Risks / Trade-offs

- [The model keeps omitting `message`] → three hold-backs, then a drop that asks for a final text reply; the person then sees text, not a question.
- [Content-based cancel check misses a reworded result] → the dismissed text is an exported constant of the question tool and the cancelled text an exported constant of the agent package; tests pin both.
- [Message posted, question then auto-answered from buffered or queued input] → the person sees the answer, which is the point; the question was never theirs to answer anyway.
- [Durable re-ask after restart shows the message again] → intended: the message belongs with its question.

## Migration Plan

Ships in the next opencode release; the c2-agent pin bump and a Piano AI daemon redeploy roll it out. Rollback is the previous pin: old binaries ignore the extra argument because the tool schema is theirs. One exception: a durable flow question that carries a `message` and is still pending at rollback is never posted again. The old binary re-asks it without `message`, and `PutQuestion` rejects the changed descriptor as a conflict. Answer or cancel such questions before rolling back.
