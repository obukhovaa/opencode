# Flow Runtime Resume

## Purpose

Defines how the flow runtime behaves when a flow is re-triggered or a step ends badly. It covers choosing between resuming and restarting from prior step state (including `resume_on_failure`), keeping conversation context across restarts, and running steps non-interactively with a per-step `timeout` and a step-scoped context for detached subagents. It also covers recovery of a missing `struct_output` through a forcing turn and one bounded re-prompt.

## Requirements
### Requirement: Flow runtime selects resume vs restart based on prior step state

When `flow.Service.Run` is invoked for a `(sessionPrefix, flowID)` pair that already has `flow_states` rows in the orchestrator MySQL store, the runtime MUST decide whether to **resume** (route initial work via `collectResumableSteps`, honoring per-step cached outputs for previously-completed steps) or **restart** (route initial work to step 0 with a fresh `stepWork`).

#### Scenario: Re-trigger of cleanly-completed prior run restarts from step 0

**Background for all scenarios in this requirement**

The decision is governed by a "resumable work" predicate over the existing rows that folds two concerns:

**(a) Status-driven** — any row in an in-flight status short-circuits the predicate to true:

- `running` — crash recovery
- `postponed` — explicit pause point awaiting wake
- `waiting_for_input` — interactive step awaiting reviewer reply
- `failed` — opt-in only, controlled by `flow.session.resume_on_failure`

**(b) Rule-walk-driven** — for `completed` rows, the runtime MUST evaluate the step's routing rules using the row's persisted args (merged with the row's struct output when `IsStructOutput` is true) and persisted iteration as `${step.iteration}`. The predicate is true if any rule evaluates to a target that is EITHER:

- the same step (self-route — the next iteration was never scheduled), OR
- a different step whose flow_states row is absent or non-terminal (`completed` and `failed`-without-resume are terminal; anything else is non-terminal).

A `completed` row whose rules produce no target (no rule matches; or no rules at all) does not contribute to the predicate. Rows for steps not present in `f.Spec.Steps` (stale state from a flow whose step IDs changed) are ignored.

`failed` rows do NOT participate in the rule walk: when `resume_on_failure` is true the status-driven branch above returns true unconditionally, and when it is false the failed row is treated as terminal. The implementation therefore exits via the status branch on every `failed` row and never reconstructs its rule context.

When the gate decides "resume" but the resume planner produces no work — possible when a self-loop's predicate depends on a caller arg that changed between the prior run and the re-trigger, so the gate's row-args walk matches but the planner's caller-args walk does not — the runtime MUST fall back to restart-from-step-0 instead of closing the channels empty. The gate is advisory in this direction; the planner's view of the current caller args is authoritative.

The runtime MUST call `collectResumableSteps` iff the predicate is true AND the caller did not pass `fresh = true`. Otherwise the runtime MUST construct initial work as a single `stepWork{step: f.Spec.Steps[0], args: copyArgs(args), iteration: 1}`.

**Crash recovery (`RunOptions.RecoverRunning`).** A `running` row is normally taken to mean another process is executing the flow right now, so the runtime fans the existing rows out to the `flowStates` channel without scheduling work (the `hasRunning` early return below). `Service.RunWithOptions(…, RunOptions{RecoverRunning: true})` is the caller's assertion that the owner of those rows is dead — an orchestrator has observed the pod executing the step get OOM-killed, evicted or deadline-killed. With it the runtime MUST skip the early return and let the running rows reach the predicate above, which treats them as in-flight; `collectResumableSteps` then MUST re-enter each running step in its own session with the row's persisted args and iteration, completed rows keep their cached outputs, and the runtime MUST delete nothing. `Run(…, fresh)` is the back-compat shim for `RunWithOptions(…, RunOptions{Fresh: fresh})`. A caller that cannot vouch for the owner's death MUST NOT set `RecoverRunning`: two live processes would execute the same step.

The runtime MUST NOT delete per-step sessions (`s.sessions.DeleteTree` or `s.sessions.Delete`) on the restart-from-step-0 path. Per-step sessions are deleted ONLY when the caller passes `fresh = true`.

The `fresh = true` path is unchanged from the prior contract: existing `flow_states` rows are deleted via `DeleteFlowStatesByRootSession`, the session tree is deleted via `s.sessions.DeleteTree(rootSessionID)`, `existingStates` is set to nil, and initial work is routed to step 0.

The existing `hasRunning` early-return path (where `Run` fans the existing in-progress rows out to the `flowStates` channel without spawning new step work) is preserved as-is — it serves the cross-process replay case where another instance of `Run` is currently executing the flow, distinct from the re-trigger case covered here.

**Example**

- **GIVEN** a flow `F` with `flow.session.prefix: "${args.k}"` and steps `[s0, s1, s2]`, and the orchestrator MySQL holds `flow_states` rows for `prefix-F-s0`, `prefix-F-s1`, `prefix-F-s2` all with `status = completed`, and the per-step sessions are non-empty
- **WHEN** `Run(ctx, sessionPrefix, F.ID, args, fresh=false)` is invoked
- **THEN** the runtime MUST emit a `flow.step.started` event for `s0` (restart from step 0), MUST NOT call `s.sessions.DeleteTree`, MUST NOT call `DeleteFlowStatesByRootSession`, and the per-step session for `s0` MUST retain its prior messages (cumulative LLM context)

#### Scenario: Re-trigger of run that ended in failure restarts when resume_on_failure is false

- **GIVEN** a flow `F` with `flow.session.resume_on_failure` unset (default `false`), and `flow_states` rows `[s0=completed, s1=failed]`
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST restart from step 0; the failed row for `s1` MUST NOT be re-used as the entry point

#### Scenario: Re-trigger of run that ended in failure resumes from failed step when resume_on_failure is true

- **GIVEN** the same `F` as the previous scenario except `flow.session.resume_on_failure: true`, with rows `[s0=completed, s1=failed]`
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST enter `collectResumableSteps`, MUST skip `s0` (status `completed` is routed via the existing skip path), and MUST schedule `s1` as initial work with the args persisted on its `failed` row

#### Scenario: Re-trigger of run with stuck running step recovers that step

- **GIVEN** rows `[s0=completed, s1=running]` (opencode pod crashed mid-step-1)
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST take the `hasRunning` early-return path and fan the existing rows out to the `flowStates` channel; the caller is expected to either let the existing process complete, call `Abort` and retry, or — when it knows the owning process is dead — re-run with `RecoverRunning: true` (next scenario). This scenario does NOT route to restart, because the in-progress row may represent work that is still active

#### Scenario: Orchestrator recovers a step whose pod was killed

- **GIVEN** rows `[s0=completed, s1=running]` and the orchestrator has observed the pod executing `s1` terminate (OOMKilled, evicted or deadline-killed)
- **WHEN** `RunWithOptions(…, RunOptions{RecoverRunning: true})` is invoked with the same session prefix
- **THEN** the runtime MUST NOT take the `hasRunning` early return; it MUST enter `collectResumableSteps`, skip `s0` via the completed path, and schedule `s1` as initial work with the args and iteration persisted on its `running` row, in `s1`'s existing session; it MUST NOT delete any flow state or session; `s1` runs to a terminal state

#### Scenario: Re-trigger wakes a postponed step

- **GIVEN** rows `[s0=completed, s1=postponed]` with `s1.iteration = 3` (the step parked itself awaiting an external event/timer)
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST enter `collectResumableSteps`; the first `stepWork` emitted MUST be for `s1` with `iteration = 3` and `prevStep` referencing the postponed row; `s0`'s completed output MUST be loaded into args via the existing skip-completed merge

#### Scenario: Re-trigger wakes a waiting_for_input step

- **GIVEN** rows `[s0=completed, s1=waiting_for_input]` (an interactive step awaiting reviewer reply)
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST enter `collectResumableSteps`; the first `stepWork` emitted MUST be for `s1`; the bridge bind (if any) is re-established via the existing interactive-step path

#### Scenario: fresh = true wipes everything regardless of status

- **GIVEN** any non-empty set of `flow_states` rows and a non-empty session tree under `rootSessionID`
- **WHEN** `Run(…, fresh=true)` is invoked
- **THEN** the runtime MUST call `DeleteFlowStatesByRootSession(rootSessionID)`, MUST call `s.sessions.DeleteTree(rootSessionID)`, MUST set the in-memory `existingStates` to nil, and MUST schedule initial work as a single `stepWork` for step 0; per-step sessions, including their messages, are gone

#### Scenario: First-ever run has no prior state

- **GIVEN** no `flow_states` rows for this `(sessionPrefix, flowID)`
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the runtime MUST schedule initial work for step 0 directly (the resumable-work predicate is false on an empty set); no resume logic engages

#### Scenario: Self-loop crash between iter-N-completed and iter-N+1-running resumes

- **GIVEN** a flow with a single step `loop` whose rules unconditionally self-route, and a single `flow_states` row `[loop: completed, iteration=2]` (the prior process completed iter 2 and died before writing iter 3's running row)
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the rule-walk branch of the predicate MUST evaluate `loop`'s rules against iteration=2, detect the self-route target `loop`, return true; the runtime MUST enter `collectResumableSteps`, which MUST schedule iter 3 (or trip `maxIterations` and route to the step's `fallback` when iter+1 exceeds the cap, preserving the contract of `TestSelfLoop_ResumeRespectsMaxIterationsCap` and `TestSelfLoop_ResumeAfterCompletedIterationCrash`)

#### Scenario: Self-loop terminated by predicate restarts on re-trigger

- **GIVEN** a flow with a step `loop` whose rule is `${step.iteration} != 3 → loop`, and a single completed row `[loop: completed, iteration=3]` (predicate flips false at iter 3, loop terminated normally)
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the rule-walk branch MUST find no matching rule at iter=3 and return no targets; the predicate MUST be false overall; the runtime MUST restart from step 0 (re-trigger semantics — the prior loop completed cleanly, a new trigger means a new run)

#### Scenario: Gate-vs-planner disagreement falls back to restart

- **GIVEN** a flow with a self-loop step `loop` whose rule is `${args.continue} == "yes" → loop`, a single completed row `[loop: completed, iteration=N, args={continue: "yes"}]` (the prior run was looping happily), and a re-trigger with `args = {continue: "no"}`
- **WHEN** `Run(…, fresh=false)` is invoked
- **THEN** the gate's rule-walk on the row's persisted `{continue: "yes"}` finds the self-route and returns true; `collectResumableSteps` walks the same rule with the CALLER's new `{continue: "no"}` and returns an empty work set; the runtime MUST detect the empty work set, log a `WARN`, and fall back to scheduling `[loop: iteration=1]` so the re-trigger executes against the new args instead of silently no-op'ing

### Requirement: FlowSession schema admits `resume_on_failure`

The `FlowSession` struct in `internal/flow/flow.go` MUST expose a `ResumeOnFailure bool` field tagged `yaml:"resume_on_failure,omitempty"`. The zero value (`false`) is the default behavior — `failed` rows count as terminal, and a re-trigger restarts from step 0.

`validateFlow` MUST accept `resume_on_failure` as a valid key inside the `session:` block AND MUST reject any other unrecognized key under `session:` with `ErrInvalidYAML`, naming the unknown key in the error message.

#### Scenario: Flow YAML with resume_on_failure: true is accepted

- **GIVEN** a flow YAML containing:
  ```yaml
  flow:
    session:
      prefix: "${args.build_id}"
      resume_on_failure: true
    steps: [...]
  ```
- **WHEN** the flow is loaded via the registry
- **THEN** `validateFlow` MUST succeed, and the loaded `FlowSpec.Session.ResumeOnFailure` MUST equal `true`

#### Scenario: Flow YAML with typo'd session key is rejected

- **GIVEN** a flow YAML containing `session: { prefix: "${args.x}", resume_on_fail: true }` (note the typo: missing trailing `ure`)
- **WHEN** the flow is loaded via the registry
- **THEN** `validateFlow` MUST return an error wrapping `ErrInvalidYAML`, and the error message MUST name the unknown key `"resume_on_fail"` so the author can fix the typo

#### Scenario: Flow YAML with no session block defaults to no failure resume

- **GIVEN** a flow YAML with no `session:` block at all
- **WHEN** the flow is loaded
- **THEN** `FlowSpec.Session.ResumeOnFailure` MUST be `false`, and a re-trigger of a failed run MUST restart from step 0 per the gating requirement above

### Requirement: Restart-from-step-0 preserves cumulative LLM context

The motivating use case for stable `session.prefix` is that successive re-triggers of the same external event-keyed flow accumulate LLM conversation history per step. The runtime MUST preserve this invariant.

#### Scenario: Re-trigger preserves per-step messages

**Background for all scenarios in this requirement**

When `Run` takes the restart-from-step-0 path under `fresh = false`:

- The runtime MUST NOT call `s.sessions.Delete`, `s.sessions.DeleteTree`, or any other operation that removes the messages, files, or other content of any per-step session.
- Each step's session is reused. When `runStep` resolves the session via `s.resolveSession`, the existing session is found and its message history is intact.
- The agent invoked at step 0 sees the prior turns as conversation context when the runtime calls `agent.Run` on that session.
- The `flow_states.status` row for each step transitions from `completed` → `running` (overwritten at `Run` entry, lines around the initial-work loop) → `completed` (overwritten at step end), so a future `ListFlowStatesByRootSession` reflects the latest run's outcomes.

**Example**

- **GIVEN** a completed prior run for a flow with a single step `s0`, and `messages` table contains 10 rows for the session `prefix-F-s0`
- **WHEN** `Run(…, fresh=false)` is invoked again with new args
- **THEN** before `s0`'s agent runs, the session `prefix-F-s0` MUST still contain its 10 prior messages; after `s0`'s agent runs, the count MUST be strictly greater (the new run added its own turns)

#### Scenario: fresh = true wipes per-step messages

- **GIVEN** the same setup as the previous scenario
- **WHEN** `Run(…, fresh=true)` is invoked
- **THEN** `s.sessions.DeleteTree(rootSessionID)` MUST be called, which cascades to delete the messages; after `s0`'s agent runs, the message count for `prefix-F-s0` reflects only the new run's turns (the prior 10 are gone)

### Requirement: A step's session and flow state exist before its setup can fail

The runtime SHALL create the step session and flow state before starting fallible setup.

#### Scenario: Fresh run on MySQL writes the initial row

**Background for all scenarios in this requirement**

`flow_states.session_id` is a foreign key to `sessions(id)` (`fk_flow_states_session`); MySQL always enforces it. A step's setup — agent id and model templating, `NewAgent` (which may resolve a Langfuse-managed agent prompt) and the step's own `langfusePromptPath` — can fail before any model call, and the failure is recorded on the step's `flow_states` row. The runtime MUST therefore create the step's session and a `running` row before that setup runs:

- `Run` MUST create each initial step's session (via `resolveSession`, so a `session.fork` copy still happens exactly once) before inserting that step's initial `running` row. It MUST NOT insert a `flow_states` row whose session does not exist.
- `runStep` MUST, before any setup that can fail, create the session and a `running` row for a step that has no row yet (a fallback target, a routed next step). An existing row MUST be left untouched there: its output may be the parked output a resumed postpone still needs, which only the entry-time write may replace.
- A step failure MUST be recorded as a `failed` row. When the row is missing anyway, the failure MUST be inserted rather than lost, without re-creating a missing session (a missing session means a concurrent run's fresh start deleted it).
- A failure MUST be published on the `flowStates` channel, with its error event, whether or not it could be persisted, so the API still emits `flow.step.failed` and `flow.failed` when the database refuses writes.

**Example**

- **GIVEN** a fresh run (`fresh = true`) of a flow on MySQL
- **WHEN** step 0's agent is built
- **THEN** step 0's session exists and its `flow_states` row is `running`, and no `fk_flow_states_session` error was logged

#### Scenario: Startup failure of a step and of its fallback

- **GIVEN** step `start` with `fallback.to: run-failed`, and setup of both steps fails before any model call (agent construction or prompt resolution)
- **WHEN** the run ends
- **THEN** `flow_states` holds a `failed` row for `start` and for `run-failed`, each with the setup error as output

#### Scenario: Persistence unavailable

- **GIVEN** a database that refuses every session and `flow_states` write
- **WHEN** step `start` and its fallback `run-failed` both fail
- **THEN** a `failed` FlowState and an error event are published for each step

### Requirement: Flow steps invoke `agent.RunWith` with `NonInteractive: true`

Every flow step that delegates to the agent SHALL invoke the new `agent.Service.RunWith` entry point with `RunOptions{NonInteractive: true}`. This ensures the agent's end-of-turn wait engages for background tasks the step's agent spawns, so the step's `AgentEvent` (and any `struct_output` it produces) reflects the post-completion state rather than the immediate pre-completion ack.

#### Scenario: Per-step agent invocation in flow.Service.Run

**Background for all scenarios in this requirement**

Headless `cmd/flow.go`, `cmd/acp.go` one-shot invocations, and any other entry point whose lifetime ends with a single `agent.Run` return MUST also set `NonInteractive: true`. Interactive entry points (TUI loop, `internal/bridge/service/dispatch.go`) MUST leave the flag false (the default) so their existing auto-resume semantics are preserved.

**Example**

- **GIVEN** a flow definition with a step whose agent spawns a background task
- **WHEN** the flow runner reaches that step
- **AND** invokes `agentSvc.RunWith(ctx, sessionID, prompt, step.MaxTurns, RunOptions{NonInteractive: true})`
- **THEN** the resulting `AgentEvent` delivered to the flow runner MUST reflect the agent's response AFTER the background task completed
- **AND** the flow runner MUST advance to the next step using that post-completion response

#### Scenario: Headless CLI flow invocation

- **WHEN** the user runs `opencode flow <name>` from the shell (non-TUI mode)
- **AND** the flow's steps use background tasks
- **THEN** the CLI entry point MUST set `NonInteractive: true` on every per-step agent invocation
- **AND** the CLI MUST exit only after every step's background work has completed (subject to the step / env-var timeout chain — see next requirement)

#### Scenario: ACP one-shot agent invocation

- **WHEN** an ACP client triggers a one-shot agent invocation via the ACP server
- **AND** the agent spawns background tasks
- **THEN** the ACP server MUST set `NonInteractive: true` on the `agent.RunWith` call
- **AND** the SSE stream MUST emit the synthetic completion `message.created` events AND the post-completion final assistant message
- **AND** the response delivered to the ACP client MUST be the post-completion state

### Requirement: Per-step `timeout` field bounds the non-interactive wait

Per-step `timeout` field SHALL bound the non-interactive wait.

#### Scenario: Step.Timeout caps the wait

**Background for all scenarios in this requirement**

The `Step` struct in `internal/flow/flow.go` SHALL gain a `Timeout` field, parseable from step YAML as a Go duration string (e.g. `"15m"`):

```yaml
steps:
  - id: integration-test
    agent: coder
    prompt: "Run the integration suite and produce a struct_output with results"
    timeout: 30m
```

When `Step.Timeout > 0`, the flow runner SHALL wrap the agent invocation's ctx with `context.WithTimeout(parentCtx, step.Timeout)` before calling `agent.RunWith`. The deadline applies to the entire `RunWith` invocation — including the inner agentic loop AND the non-interactive end-of-turn wait — and cascades through to `WaitForActiveTasks`.

**Example**

- **GIVEN** a flow step with `timeout: 30s` whose agent spawns a 10-minute background bash task
- **WHEN** the model emits `struct_output` and the non-interactive wait begins
- **THEN** the wait MUST unblock at the 30-second mark via `ctx.Err()`
- **AND** the synthetic Assistant timeout note MUST be injected into the session
- **AND** the outer agentic loop MUST break and `agent.RunWith` MUST return

#### Scenario: Step without timeout inherits ENV default if set

- **GIVEN** `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT=5m` is set in the process environment
- **AND** a flow step has no explicit `timeout` field
- **WHEN** the flow runner builds the ctx for this step
- **THEN** the runner MUST apply `context.WithTimeout(parent, 5m)` to bound the step
- **AND** the wait inside `agent.RunWith` MUST respect that 5-minute deadline

#### Scenario: Step timeout always wins over ENV default

- **GIVEN** `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT=5m` is set
- **AND** a step has `timeout: 1h`
- **WHEN** the flow runner builds the ctx
- **THEN** the runner MUST apply `context.WithTimeout(parent, 1h)` (the step value)
- **AND** the ENV default MUST be ignored for that step

#### Scenario: Neither step timeout nor ENV default = unbounded wait

- **GIVEN** no `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT` is set
- **AND** the step has no `timeout` field
- **WHEN** the flow runner builds the ctx
- **THEN** the runner MUST pass the parent ctx unwrapped (only the orchestrator's surrounding deadline applies)
- **AND** if no orchestrator deadline exists, the wait blocks until the work completes or the process exits

### Requirement: Interactive entry points leave `NonInteractive: false`

The TUI loop, the chat bridge dispatch loop, and the auto-resume callback in `task.deps.ResumeSession` MUST NOT set `NonInteractive: true`. These callers rely on the existing auto-resume semantics where background completions trigger a fresh `agent.Run` that publishes a new assistant message to the broker. Forcing the wait inside these callers would unnecessarily serialize work that the message broker already handles asynchronously.

#### Scenario: TUI agent.Run uses the original 4-arg signature

- **WHEN** the TUI submits user input to the agent
- **AND** invokes `agentSvc.Run(ctx, sessionID, content, maxTurns)` (or `RunWith` with zero-value options)
- **AND** the agent spawns a background task
- **THEN** `Run` MUST return as today (immediately after the inner agentic loop exits)
- **AND** the eventual synthetic completion MUST auto-resume via `task.deps.ResumeSession`

#### Scenario: Bridge dispatch uses the original 4-arg signature

- **WHEN** the chat bridge receives an inbound message
- **AND** invokes `agentSvc.Run(ctx, sessionID, content, maxTurns)` via its dispatch loop
- **AND** the agent spawns a background task
- **THEN** `Run` MUST return as today
- **AND** the eventual synthetic completion MUST auto-resume, with the new assistant message fanned out to the chat platform via the existing parts-broker subscriber

### Requirement: Flow runner exposes a step-scoped context for detached subagents

The flow step runner SHALL make available a **step-scoped context** that lives for the duration of a single flow step and is bounded by the step's deadline (the `Step.Timeout` value, or the `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT` default, or the surrounding orchestrator deadline — same precedence chain used for the non-interactive wait). This context MUST be distinct from the per-turn context that `agent.RunWith` cancels at the end of each agentic turn.

#### Scenario: Step-scoped context outlives a turn but not the step

**Background for all scenarios in this requirement**

Detached background work spawned during the step — specifically `task async` subagents — MUST derive its context from this step-scoped context (see `task-async-mode`), so that:
- a single turn ending does NOT cancel in-flight subagents, but
- the step's deadline (or the step completing) DOES cancel them.

This replaces the previous behavior in which async subagents ran on an unbounded `context.Background()` and could outlive the step (and even the job) indefinitely.

**Example**

- **GIVEN** a flow step with `timeout: 15m` whose agent spawns async subagents
- **WHEN** the agent's current turn ends
- **THEN** the step-scoped context MUST remain live and the subagents MUST keep running
- **WHEN** the step's 15-minute deadline subsequently elapses
- **THEN** the step-scoped context MUST be cancelled and all subagents derived from it MUST be cancelled

#### Scenario: Step without an explicit timeout falls back to the env/orchestrator deadline

- **GIVEN** a flow step with no `timeout` field
- **WHEN** `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT` is set
- **THEN** the step-scoped context MUST be bounded by that env default
- **AND** when neither is set, the step-scoped context is bounded only by the surrounding orchestrator context (unbounded within the job)

### Requirement: Schema-bearing step that ends in prose triggers a forcing wrap-up turn

When a non-interactive flow step declares an `output.schema` and the step's agent finishes without a usable `struct_output`, the flow runner SHALL issue exactly one additional bounded "forcing" turn — re-invoking the same step agent and session with the `struct_output` tool forced (via the provider forced-tool-choice mechanism), bounded to a single turn — before the step's result is accepted or the step is failed.

#### Scenario: Prose result is upgraded to struct_output

**Background for all scenarios in this requirement**

This applies to three finish shapes:

1. **Prose:** a non-empty text response with no `struct_output` (the original behavior). The forcing turn is attempted on the success path before the text fallback is accepted.
2. **Empty:** neither `struct_output` nor any text. The forcing turn is attempted before the step is recorded as failed.
3. **Errored/cancelled:** the agent run returned an error, **and** the parent context is still alive (`ctx.Err() == nil`), **and** the error is not a transient provider error already handled by the postpone path. The forcing turn is attempted before the step is recorded as failed.

For the empty and errored/cancelled shapes the forcing turn MUST run under a short bounded deadline (not a fresh full step timeout), so a step that already exhausted its step-scoped budget cannot re-hang for another full budget. On a successful rescue of an errored/empty run the runner MUST publish a fresh successful (`Response`-typed) result carrying the `struct_output`, not the pending error result.

If the forcing turn yields a non-empty `struct_output`, the runner MUST use it as the step result so downstream conditional routing rules see the structured fields (clearing the pending error for the empty/errored shapes). If the forcing turn errors or still yields no non-empty `struct_output`, the runner MUST fall back to the prior behavior for that shape — the text fallback for the prose shape, or the terminal failure for the empty/errored shapes — without any additional forcing turn.

The forcing turn MUST NOT run during the step's normal agentic turns (which keep the provider's default tool choice), MUST be attempted at most once per step execution, MUST NOT apply to interactive steps, MUST NOT be attempted when the parent context is already cancelled (a forced turn could not run), and MUST NOT be attempted when the run ended because its turn budget was exhausted (the run has no budget left to spend; on the inner max-turns gate the agent loop has additionally already spent its own forced `struct_output` wrap-up turn — see the forced-tool-choice capability).

**Example**

- **WHEN** a schema-bearing non-interactive step's agent ends with a non-empty text response and no `struct_output`
- **THEN** the runner issues one forcing turn with `struct_output` forced on the same session
- **AND** on receiving a non-empty `struct_output`, uses it as the step result

#### Scenario: Empty result triggers a forcing turn before failing

- **WHEN** a schema-bearing non-interactive step's agent produces neither `struct_output` nor any text, and the parent context is still alive
- **THEN** the runner issues one forcing turn with `struct_output` forced on the same session before recording any failure
- **AND** on receiving a non-empty `struct_output`, uses it as the step result and does not fail the step

#### Scenario: Errored run with the parent context alive triggers a forcing turn

- **WHEN** a schema-bearing non-interactive step's agent run returns an error that is not a transient provider error, and the parent context is still alive
- **THEN** the runner issues one forcing turn with `struct_output` forced on the same session before recording the failure
- **AND** on receiving a non-empty `struct_output`, uses it as the step result and does not fail the step

#### Scenario: Parent context already cancelled skips the forcing turn

- **WHEN** a schema-bearing step's run has failed and the parent context is already cancelled
- **THEN** the runner MUST NOT attempt a forcing turn
- **AND** records the terminal failure as before

#### Scenario: Graceful fallback when the forcing turn yields nothing

- **WHEN** the forcing turn errors, or still returns no non-empty `struct_output` (e.g. a provider that does not honor forced tool choice)
- **THEN** the runner falls back to the prior behavior for that shape (text fallback for prose; terminal failure for empty/errored)
- **AND** the step does not gain a second forcing turn

#### Scenario: At most one forcing turn per step execution

- **WHEN** the forcing turn itself ends without `struct_output`
- **THEN** the runner does NOT issue any further forcing turns for that step execution

#### Scenario: Turn-budget exhaustion skips the forcing turn

- **WHEN** a schema-bearing non-interactive step's run ended because the agentic loop exhausted its turn budget, producing no `struct_output` and no text
- **THEN** the runner MUST NOT attempt a forcing turn
- **AND** records the terminal failure as before

### Requirement: Missing struct_output is recoverable by one bounded re-prompt

A step's `output.schema` constrains the shape of a produced document; it cannot express "a document must arrive". The runner therefore detects a missing `struct_output` only after the turn is over, and SHALL NOT treat that detection as immediately terminal.

When a step declares `output.schema` and its run returns with **neither** a usable `struct_output` **nor** any assistant text, the flow runner SHALL spend exactly **one** bounded re-prompt on the same session before recording a failure.

#### Scenario: Empty interactive turn is rescued by the re-prompt

**Background for all scenarios in this requirement**

The re-prompt MUST state that the step requires a `struct_output` call and MUST name the schema's fields (its `required` entries when present, otherwise its `properties` keys) — on interactive and non-interactive steps alike.

A `struct_output` call the schema **rejected** SHALL count as not usable everywhere on this path: the runner MUST treat it as a missing result for the purposes of the re-prompt, the forcing turn, and the terminal-failure check, MUST NOT publish the rejection text as the step's output, and MUST NOT set `isStructOutput` for it. The recorded error SHALL distinguish a rejected call from an absent one.

For an **`interactive: true`** step the re-prompt:

- MUST additionally state that `question` is the only primitive that reaches the bound peer and waits for a reply, and that assistant text neither reaches the peer nor blocks;
- MUST NOT force the `struct_output` tool choice — forcing it makes `question` unreachable, so an agent that stopped because it needed information from the reviewer could not ask for it;
- MUST be issued while the step's bridge binding and interactive-session flag are still in effect, so a `question` call in the re-prompt reaches the peer. (The interactive unbind is deferred to the step's own return rather than to the end of the agent run, which is what makes this possible; a re-prompt MUST NOT be moved after the unbind.)
- SHALL receive the step's own turn budget (`maxTurns`) and timeout, so a full `question` round-trip fits.

The re-prompt MUST be capped at one per step execution in code, including across `fallback.retry` attempts (which re-run the step but do not refill the re-prompt budget), and MUST NOT be attempted when the parent context is already cancelled or when the run ended on turn-budget exhaustion.

Spending the re-prompt SHALL emit an in-flight `retrying` step transition on the flow-state stream so orchestrators observe the recovery rather than inferring it from timing. That transition MUST NOT be persisted to `flow_states` — the step has not reached a terminal status, and a `retrying` row would not be understood by the resume gate.

The transition and the one-per-step budget SHALL be spent only once the re-prompt has actually been accepted by the agent runtime. A re-prompt that cannot start (the session is still busy after the short start-retry budget, or the run fails to start) MUST NOT emit a `retrying` transition, MUST NOT consume the budget, and MUST NOT be described in the step error as having run.

Both the re-prompt and the forcing turn re-enter `agent.Run` on a session whose previous run has only just terminated. The session's run slot is held in the process-global session-run ledger (see the `session-run-exclusivity` capability) and released in the outermost defer of the finishing run's goroutine — *after* its terminal event has been delivered — so the runner MUST tolerate a transient `ErrSessionBusy` on this call and retry over a short bounded budget rather than treating it as terminal.

That budget MUST stay short. Since the ledger is process-wide, `ErrSessionBusy` here can also originate from a holder the step does not own (a cron synthetic-commit lock, a bridge-dispatched run, an auto-resume), and those outlast any budget worth spending; giving up quickly and leaving the re-prompt unspent is the correct outcome. The runner MUST NOT extend the budget to cover them.

Correspondingly, a re-prompt or forcing turn MUST install the step-scoped context value on the run it issues, so background work it spawns is flow-owned and cannot auto-resume the session out from under the step (see `task-notifications`, "Flow-owned tasks never auto-resume").

**Example**

- **WHEN** an `interactive: true` step declaring `output.schema` has its agent end a turn with no `struct_output` call and no text, the turn budget is not exhausted, and the parent context is alive
- **THEN** the runner issues exactly one unforced re-prompt naming the required schema fields and the `question` primitive
- **AND** on receiving a valid `struct_output` from that re-prompt, uses it as the step result so its fields merge into args for downstream steps

#### Scenario: Bridge stays bound across the re-prompt

- **WHEN** the re-prompt for an `interactive: true` step is issued
- **THEN** the step's session is still bound to its resolved peers and still flagged as an interactive session
- **AND** a `question` call made during the re-prompt reaches the bound peer rather than being auto-approved past them

#### Scenario: Turn-budget exhaustion is not re-prompted

- **WHEN** a schema-bearing step's empty run ended because the agentic loop exhausted its turn budget
- **THEN** the runner MUST NOT issue a re-prompt
- **AND** fails the step, recording that the budget was exhausted

#### Scenario: One re-prompt per step across fallback retries

- **WHEN** a schema-bearing step with `fallback.retry: 2` returns an empty run on every attempt
- **THEN** the runner spends exactly one re-prompt across the whole step execution, not one per attempt

#### Scenario: Re-prompt is observable on the event stream

- **WHEN** the runner spends the re-prompt
- **THEN** an in-flight `retrying` step transition is emitted for the step
- **AND** no `retrying` row is written to `flow_states`

### Requirement: Terminal missing-struct_output failure carries the agent's last words

When a schema-bearing step is finally failed for producing no `struct_output` and no text, the step error SHALL retain its existing prefix (`step "<id>" expects structured output but agent produced empty response`) and SHALL append the most recent non-empty assistant text from the step's session, when one exists.

The failing turn says nothing by construction, so the lookup MUST scan backwards through session history past it.

#### Scenario: Step error explains itself

**Background for all scenarios in this requirement**

The appended text MUST be collapsed to a single line and truncated to a bounded byte length, cutting on a UTF-8 rune boundary — `flow_states.output` is a `utf8mb4` column on MySQL and rejects invalid sequences, and that write is the one that records the terminal status. The error SHALL also record whether the failure was a turn-budget exhaustion or followed a spent re-prompt. Unavailability of session history (no message service, a failed read, or a session with no assistant prose) MUST degrade to the bare error rather than fail the step differently.

**Example**

- **WHEN** a schema-bearing step fails because its agent produced no `struct_output` and no text, and an earlier turn in that session said "I have no tool that can list this client's products, so I cannot present them."
- **THEN** the step error contains both the historical prefix and that assistant text

#### Scenario: History unavailable degrades to the bare error

- **WHEN** the same failure occurs but session history cannot be read
- **THEN** the step error is recorded with the historical prefix alone

#### Scenario: A schema-rejected struct_output is treated as missing

- **WHEN** a schema-bearing step's agent calls `struct_output` with a payload the schema rejects, and produces no assistant text
- **THEN** the runner treats the step as having produced no result — spending the re-prompt (interactive) or the forcing turn (non-interactive)
- **AND** never publishes the rejection text as the step's output, nor sets `isStructOutput` for it
- **AND** if the step is finally failed, records that its `struct_output` call was rejected rather than absent

#### Scenario: A re-prompt that never started is not claimed

- **WHEN** the re-prompt cannot be started because the session is still busy after its start-retry budget
- **THEN** no `retrying` transition is emitted
- **AND** the one-per-step re-prompt budget is left unspent
- **AND** the step error does not report that a re-prompt was spent

#### Scenario: A transient busy slot from the just-finished run is retried, a foreign one is not

- **WHEN** the re-prompt (or the forcing turn) calls `agent.Run` while the finishing run's goroutine has not yet released the session's slot in the process-global ledger
- **THEN** the runner retries over its short bounded budget and the call succeeds
- **WHEN** instead the slot is held by a run the step does not own (cron, bridge, auto-resume)
- **THEN** the runner exhausts that same short budget and gives up, leaving the re-prompt unspent and emitting no `retrying` transition

