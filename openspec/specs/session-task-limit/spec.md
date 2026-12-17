# session-task-limit Specification

## Purpose

Bound how many `task`-tool subagents (sync and async together) an ordinary — non-flow — session may run concurrently, enforced across the session's whole life rather than within a single turn, and expose the agent's resolved configured value. A flow's own parallel-subagent limit (`internal/llm/tools.FlowTaskLimiter`, installed per flow run — only for a non-standalone dynamic flow, or a stored flow whose `record.Kind` is "generated") is unaffected and always takes precedence; a flow step that has no such limit of its own (a standalone dynamic flow, or a named/stored flow) is left exactly as unbounded as before this feature existed, never bound by a session's `maxParallelTasks`.

## Requirements

### Requirement: `maxParallelTasks` is configured per agent

The system SHALL accept `agents.<name>.maxParallelTasks` in `.opencode.json` and `maxParallelTasks` in agent markdown frontmatter: a non-negative integer, 0 (the default) meaning unlimited. A configuration value SHALL replace a frontmatter value when positive; an unset (zero) configuration value SHALL NOT clobber a positive frontmatter or markdown value. A negative value SHALL be warned about and treated as 0 (unlimited). The field SHALL appear in the generated configuration JSON schema.

#### Scenario: Negative value is rejected

- **WHEN** an agent configures `maxParallelTasks: -1`, in `.opencode.json` or in markdown frontmatter
- **THEN** a warning is logged and the agent runs with maxParallelTasks treated as 0 (unlimited)

#### Scenario: Zero override does not clobber a configured value

- **GIVEN** an agent whose markdown frontmatter sets `maxParallelTasks: 4`
- **WHEN** its `.opencode.json` entry does not set `maxParallelTasks` (so it unmarshals to the zero value)
- **THEN** the resolved value stays 4, not 0

### Requirement: The cap applies across the session's whole life, not one turn

A session whose root run's agent configures `maxParallelTasks > 0` SHALL have a task-subagent limiter attached to every turn's tool-execution context, keyed by the session's root session ID and created on first use.

#### Scenario: A slot held by an earlier turn is still counted

**Background for all scenarios in this requirement**

The SAME limiter instance SHALL be reused by every subsequent turn of that session (each of which runs with a freshly-constructed context) and by every subagent nested under it, so that a slot acquired by an async subagent in one turn is still counted as held when a later, independent turn checks the limit.

A limiter SHALL only ever be originated by the session's ROOT run (the run whose session has no parent session). A subagent's own run SHALL NEVER originate a limiter for its root, even when its own agent configures `maxParallelTasks` — it SHALL instead reuse whatever limiter (if any) is already registered for its root, so nesting cannot multiply the configured cap. A context that already carries a limiter — a flow's own, or one an earlier call in the same dispatch chain already attached — SHALL always be left as is. A context that is a flow step (`tools.StepScopedContext` non-nil) and does not already carry a flow's own limiter SHALL also be left as is — it SHALL NOT originate, nor reuse, a session-rooted limiter for its flow's root.

The limiter's size SHALL be fixed when the root session first creates it. A later change to `maxParallelTasks` (a configuration reload, or switching the session to another agent) SHALL NOT resize it for that session; it only applies to sessions that create their limiter afterwards.

**Example**

- **GIVEN** a session whose agent configures `maxParallelTasks: 1`
- **AND** turn 1 spawns an async subagent that has not yet completed
- **WHEN** turn 2 (a new turn, independent context) attempts to spawn another subagent
- **THEN** the attempt is refused, because the one slot is still held by turn 1's subagent

#### Scenario: A subagent's own configured limit is ignored once its root has one

- **GIVEN** a root session whose agent configures `maxParallelTasks: 1`, and a subagent type whose own agent configures `maxParallelTasks: 99`
- **WHEN** that subagent's own turn runs
- **THEN** it is bound by the root's limit of 1, not its own 99

#### Scenario: Changing the configured value mid-session does not resize an existing cap

- **GIVEN** a session whose limiter was created with `maxParallelTasks: 2`
- **WHEN** the agent's configured `maxParallelTasks` changes to 5 (or 0) and the session runs another turn
- **THEN** the session is still bound by its original cap of 2; only a new session picks up the new value

#### Scenario: A flow's limiter always wins

- **GIVEN** a step running inside a flow that installed its own parallel-subagent limit
- **AND** the step's agent also configures `maxParallelTasks`
- **THEN** the flow's limit governs; the agent's `maxParallelTasks` is not applied

#### Scenario: A flow step without its own flow limit stays unbounded

- **GIVEN** a step running inside a standalone dynamic flow, or a named/stored flow
  whose `record.Kind` isn't `"generated"` — neither of which installs its own
  parallel-subagent limit
- **AND** the step's agent, or the flow's root session, configures `maxParallelTasks`
- **THEN** no limiter is attached to the step and it is not bound by `maxParallelTasks`;
  a flow step is recognised by `tools.StepScopedContext` being non-nil, and never
  originates or reuses a session-rooted limiter for its flow's root

#### Scenario: `maxParallelTasks: 0` is unlimited

- **WHEN** an agent's `maxParallelTasks` is 0 (the default)
- **THEN** no limiter is attached and any number of task-tool subagents may run concurrently, as before this feature existed

### Requirement: The limit applies to both the sync and async task paths

`AcquireFlowTask` SHALL be consulted, and refuse once the cap is reached, on both the synchronous and the `async: true` branches of the `task` tool — the same mechanism a flow's own limiter already uses.

#### Scenario: Sync launch is refused while the cap is held

- **GIVEN** a session whose agent configures `maxParallelTasks: 1` and whose one slot is held by an in-flight subagent
- **WHEN** a synchronous `task` call is made
- **THEN** it is refused with a message naming the configured limit, without blocking

### Requirement: The refusal message names the configured limit

The limit-reached message returned by the `task` tool SHALL name the limiter's configured capacity and SHALL be worded so it reads correctly for a flow-installed limit or a session-installed one (it SHALL NOT say "Dynamic flow" specifically).

#### Scenario: Message includes the capacity

- **GIVEN** a limiter with capacity 2 that is fully held
- **WHEN** a `task` call (sync or async) is refused
- **THEN** the response text includes "2"

### Requirement: `GET /agent` exposes the resolved limit

Each agent entry returned by `GET /agent` and `POST /agent/select` SHALL include `maxParallelTasks`, the fully-resolved value (after config/markdown/frontmatter precedence) — 0 when unset.

#### Scenario: Configured agent reports its cap

- **GIVEN** an agent resolved with `maxParallelTasks: 4`
- **WHEN** a client calls `GET /agent`
- **THEN** that agent's entry includes `"maxParallelTasks": 4`
