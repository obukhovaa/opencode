## ADDED Requirements

### Requirement: Session abort stops its async subagents

`POST /session/{id}/abort` SHALL, in addition to cancelling the session's own active agent run, cancel the active agent run of every descendant session in the conversation subtree rooted at the aborted session, and kill every running `task async` subagent anywhere in that same subtree — including subagents of subagents, to arbitrary depth. This is a distinct scope from `task.ScopeSessionAndChildren` (one level only, used by `tasklist`/`taskstop`/the foreground-wait redirect because parallel flow steps share one root): there is no sibling to protect here, so the whole subtree is in scope. An ordinary nested synchronous subagent needs no separate cancel of its own: it shares its spawning turn's context, so cancellation already cascades to it from its ancestor's cancel. But a descendant session's run can also have been started independently of any ancestor's context — auto-resumed (`task.ResumeSession`) on a fresh `context.Background()`-derived ctx after one of its own async subagents finished — so every descendant session SHALL still get its own cancel call, not just the aborted session named in the request.

Killing the subtree's async subagents (and marking each one's suppress-resume flag) SHALL happen BEFORE cancelling any session's own run in the subtree, INCLUDING the named session's. Cancelling a session's run can itself reach an in-flight async subagent that session owns (its run registers in the same cancellation ledger any other run does), racing that subagent's own completion against the suppress-resume flag being set; a lead session that launched async subagents itself owns tasks keyed by its own session ID, exactly like a descendant does, so cancelling it first is not safe either. Doing the kill-and-suppress pass first closes that window for every task that already exists; it SHALL be run again after the named session's own run is cancelled, before any OTHER descendant session's run is cancelled, which NARROWS (does not close) the window for a task spawned in the brief gap between the first pass and the cancellation actually taking effect: a spawn whose subagent run started before the second pass but whose registry registration lands after it is still missed.

A flow step's own session (created by `CreateFlowSession`, which sets the step's `RootSessionID` but never its `ParentSessionID` — parallel steps of one flow share a root rather than chaining as parent/child) SHALL NOT be reached by the descendant walk this requirement uses, since that walk follows `ParentSessionID` chains. A flow step's own stop path governs it instead.

Each killed task SHALL be marked so its terminal completion does not trigger the idle-session auto-resume (`Task.SuppressResume`) — the whole session was told to stop, so a fresh turn starting back up on it would defeat the abort. The kill SHALL still write the task's synthetic completion pair and SHALL still roll its spend up to its parent session, exactly as an ordinary `taskstop` kill does; a plain `taskstop` (not part of a session abort) is unaffected and continues to resume an idle session as before.

A `task async` subagent spawned under a flow step (`FlowOwned`) SHALL NOT be killed by this path — flows have their own stop path, bounded by the step rather than by a whole-session abort.

The bridge's `/stop` (and `/reset` when it owns the session) SHALL apply the same subtree abort, cancelling only the runs of sessions that are busy. The TUI's Esc deliberately still only interrupts the turn: async subagents survive it, like queued messages.

#### Scenario: Abort cancels a descendant session resumed on its own context

- **GIVEN** a root session whose subagent session was auto-resumed independently (its own async subagent finished and woke it on a fresh context not descended from the root's)
- **WHEN** the root session is aborted
- **THEN** the descendant session's resumed run is also cancelled, not just the root's

#### Scenario: A descendant's own task is already killed and suppressed before its run is cancelled

- **GIVEN** a root session with a descendant session that has a running `task async` subagent
- **WHEN** the root session is aborted
- **THEN** by the time the descendant session's own run is cancelled, its task is already in the killed state with its suppress-resume flag already set

#### Scenario: The named session's own task is already killed and suppressed before its own run is cancelled

- **GIVEN** a session with a running `task async` subagent it launched itself
- **WHEN** that same session is aborted
- **THEN** by the time its own run is cancelled, its task is already in the killed state with its suppress-resume flag already set

#### Scenario: A task spawned between the kill pass and the named session's cancellation is still caught

- **GIVEN** a session being aborted whose still-running turn spawns a new `task async` subagent after the first kill-and-suppress pass but before its own run is actually cancelled
- **WHEN** the abort proceeds
- **THEN** that task is still killed and marked suppress-resume by a second kill-and-suppress pass run after the session's own run is cancelled

#### Scenario: A flow step session is not reached by the descendant walk

- **GIVEN** a flow step session whose `RootSessionID` is the aborted session's but whose `ParentSessionID` is empty (as `CreateFlowSession` leaves it)
- **WHEN** the root session is aborted
- **THEN** the flow step session's own run is not cancelled by this path, and no task owned by it is killed by this path

#### Scenario: Abort kills a nested subagent's own async subagent

- **GIVEN** a root session with a running `task async` subagent A
- **AND** A itself spawned a running `task async` subagent B (A's own session is B's `session_id`)
- **WHEN** the root session is aborted
- **THEN** both A and B are killed, and neither of their completions auto-resumes its session

#### Scenario: Abort does not touch an unrelated session's tasks

- **GIVEN** two independent root sessions, each with a running `task async` subagent
- **WHEN** one of the two sessions is aborted
- **THEN** only that session's subagent is killed; the other keeps running

#### Scenario: Bridge /stop applies the same subtree abort

- **GIVEN** a root session with a descendant session, each owning a running `task async` subagent, and an unrelated session with its own
- **WHEN** the bridge's `/stop` runs on the root session while no session in the tree has a run in flight
- **THEN** both subtree subagents are killed with suppress-resume set, the unrelated session's subagent keeps running, and no session's run is cancelled

#### Scenario: A flow-owned async subagent survives a plain session abort

- **GIVEN** a `task async` subagent spawned under a flow step's step-scoped context (`FlowOwned`)
- **WHEN** the session is aborted through `POST /session/{id}/abort`
- **THEN** the flow-owned subagent is NOT killed by this path (the flow's own cancel handles it)
