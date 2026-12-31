## Decisions

### The source decides, never the text

The router reads only the `source` field. A `notice` that carries a `questionRequestId`, or whose text begins with an encoded flow-question value, is still a notice and answers nothing. Reading the text or a client id would let any text that happens to look like an answer settle a question.

### Hold, then deliver as ordinary input

While a question is open for the session, a `notice` is queued in the question router, per session and in arrival order, and the session gets one watcher. The watcher polls until no question is open and then hands each held notice to the input path a plain message takes after the question routes: flow steering, the interactive step's buffer, or the session's dispatcher. Polling covers every way a question is settled (an answer, a close, a cancelled turn, an expired request) without a new event on the question service. A question registered before the delivery holds the notices again, and a notice that arrives while earlier ones wait queues behind them, so order is kept.

A question counts as open when the question service lists a live request for the session. A router entry whose request is no longer live does not hold notices.

### A notice is text only

A messages batch settles a pending question as unanswered, so a `notice` batch would close the question it was meant to leave alone. `POST /router/inbound` rejects a `notice` with `messages` or attachments.

### Not changed

Questions owned by a flow run's child session are not counted as open for the conversation session: a `notice` for such a conversation takes flow steering as any non-answer text does, and only the answer routes are skipped. Holding for those is left for a follow-up if a caller needs it.
