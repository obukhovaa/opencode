# Spec Delta

## MODIFIED Requirements

### Requirement: Detached work inherits the requester

Detached work SHALL inherit the requester.

#### Scenario: Background task

**Background for all scenarios in this requirement**

Work that outlives or is detached from the turn that started it SHALL keep that turn's requester: a detached async subagent SHALL run with the requester of the turn that spawned it; the first turn's session-title generation SHALL carry the turn's requester, resolved as the turn's own trace resolves it (a non-blank `requester` flow arg, else the run context's requester); a chat-bridge `/compact` SHALL run its compaction with the command author's requester, resolved as for a chat turn; and a background task (async `task`, `bash` with `run_in_background`, `monitor`, a tool call answered with a remote MCP task) SHALL record its spawning turn's requester so the turn its completion starts — an auto-resume, or a wake turn through the chat bridge's dispatcher — runs with it.

A turn started by an MCP event has no spawning turn: it SHALL run without a run-context requester, so its traces carry the configured `telemetry.requester` or none.

**Example**

- **WHEN** a turn attributed to a person spawns an async subagent
- **THEN** the subagent's traces carry that person as requester

#### Scenario: Auto-resumed turn

- **WHEN** a background task spawned by a turn attributed to a person completes while its session is idle
- **THEN** the auto-resumed turn's traces carry that person as requester

#### Scenario: Title generation

- **WHEN** the first turn of a session is attributed to a person
- **THEN** the title-generation trace carries that person as requester

#### Scenario: Title generation in a flow step

- **WHEN** the first turn of a session is a flow step with a non-blank `requester` flow arg
- **THEN** the title-generation trace carries the flow arg value as requester

#### Scenario: Bridge compaction

- **WHEN** a person runs `/compact` in a bound chat
- **THEN** the compaction's summarizer trace carries that person as requester

#### Scenario: Wake turn for a remote task

- **WHEN** a remote MCP task created by a turn attributed to a person completes and its report starts a wake turn on the bound chat session
- **THEN** the wake turn's traces carry that person as requester

#### Scenario: Turn started by an event

- **WHEN** an MCP event starts a turn on a session
- **THEN** the turn's traces carry `telemetry.requester` when it is set and no requester otherwise
