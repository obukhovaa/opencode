## Context

A run has one scheduler goroutine that admits step entries, and one goroutine per admitted entry (a pass). All passes of a step share one session and one `flow_states` row.

## Goals / Non-Goals

- Goal: the newest entry of a step wins, and the run ends as if the replaced pass had not run.
- Non-goal: undoing what the replaced pass did. Messages stay in the session, and a side effect a tool already sent may still land.

## Decisions

**Cancel the pass, not the turn.** Each pass gets its own cancellable context, the parent of every attempt, retry delay, background subagent and wrap-up turn. Cancelling only the agent's turn would leave the step's retry to collide with the new pass.

**One claim on the outcome.** A pass either starts reporting its outcome or is superseded, decided under one lock. Without it a pass that has just finished could write `completed` and route on while the new one starts. A pass that already claimed its outcome is not cancelled: it ended on its own, its outcome stands, and the new pass waits for its last writes. The result does not matter: an agent that returns a normal answer after the cancel is dropped too.

**Wait for all unfinished passes, then for the session slot.** A pass that ignored its cancellation outlives the pass that gave up on it, so remembering only the latest one would let a third pass start beside the first. The agent releases the slot just after the turn's last event, so a returned pass is not enough. The wait comes before taking a `MaxParallel` slot, which the old pass may hold.

**30 seconds.** Model streams, MCP calls and shell commands return as soon as their context ends. What remains is cleanup on fresh deadlines of up to 5 seconds each (the message's finish marker, the interactive unbind). The limit covers those with room to spare and is short enough for a person who is waiting. It is a constant: no flow needs another value today.

**The new entry is recorded before the wait.** The scheduler puts the new args and iteration on the row as `running`. A process that dies during the wait then recovers the new choices, not the dropped ones. The iteration is one more than the highest of the row and the unfinished passes, because the old pass may not have written its row yet.

**Only `cycle: true` from another step.** It is the author's declaration that the step may be entered again. A self-loop is enqueued by the pass it follows, which has already reported.

**Inbox acknowledgement on the run's context.** In session-owned runs a failed acknowledgement cancels the whole run. On the pass's context, superseding it at that moment would do so.

## Risks / Trade-offs

- A tool that ignores its context can hold the new pass → The wait ends after 30 seconds and the new pass fails with an error that says its earlier pass did not stop. Later entries wait for the stuck pass too, so two passes never share the session. The run stays open until that tool returns, as after any cancel.
- Parallel tool calls and MCP calls are abandoned on cancel, not awaited, so one may still finish after the new pass has started → Accepted. The runtime cannot take back a call it has already sent, and the call carries nothing that identifies its pass. A save sent just before the cancel can therefore be accepted if it arrives once the new pass has started. The exposure is limited to calls in flight at the cancel.
- A rule that fires only on a step's first iteration does not fire if that pass is superseded → The `flow-creator` skill warns against hanging required work on such a rule.
- Two parallel branches that both enter a step through `cycle: true` now keep only the later pass → Accepted, intended: the newest entry wins. Before, the later one failed as busy.
