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
