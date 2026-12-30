# Spec Delta

## ADDED Requirements

### Requirement: A run's slot says which root session it serves

Once a run has read its session, its slot in the session-run ledger SHALL carry the session's root session id, whether the run is non-interactive, and the time it started, readable without a store query. A slot that does not carry them — a run that has not read its session yet, or an external lock — SHALL be skipped by a lookup for the runs under a root session. Claiming and releasing a slot SHALL work as before.

#### Scenario: Lookup by root session

- **WHEN** two flow steps of one flow are in flight on different sessions
- **THEN** a lookup for the flow's root session returns both runs with their start times, the earlier first

#### Scenario: Slot just claimed

- **WHEN** a run has claimed its slot and has not yet read its session
- **THEN** a lookup by root session does not return it, and `Run` on that session still returns `ErrSessionBusy`

#### Scenario: Cron lock

- **WHEN** the cron scheduler holds the lock for a session
- **THEN** a lookup by root session does not return that slot

### Requirement: A run's slot says what started its turn

A run's slot in the session-run ledger SHALL carry what started the run's turn — a person, an MCP event, a report of a remote MCP task, a schedule, or none of them — readable by the session's id without a store query. A subagent's run SHALL carry what started the run that spawned it.

#### Scenario: Turn started by an event

- **WHEN** an MCP event starts a turn on an idle session
- **THEN** the slot of that session's run says that an MCP event started the turn

#### Scenario: Subagent of such a turn

- **WHEN** a turn that an MCP event started spawns a subagent and the subagent's run is in flight
- **THEN** the slot of the subagent's session says that an MCP event started its turn

#### Scenario: Turn a person started

- **WHEN** a person's message starts a turn and that turn spawns a subagent
- **THEN** the slots of both runs say that a person started the turn
