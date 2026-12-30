# Tasks

- [x] 1.1 Per-pass context, outcome claim and the list of unfinished passes (`internal/flow/step_pass.go`)
- [x] 1.2 Scheduler: a cycle re-entry supersedes, records the new entry, waits and starts, or fails at the limit
- [x] 1.3 `runStep`, `handleStepError` and the transient-error park drop a superseded pass without an outcome
- [x] 1.4 Session-owned runs acknowledge step input on the run's context
- [x] 1.5 Tests: one cancel and a completed run, whatever the old pass returns; a second re-entry during the wait; a stuck pass; shutdown and abort during the wait; replaced during the forced struct_output turn; self-loop, postponed entry and fallback arrival unchanged; the session slot
- [x] 1.6 `docs/flows.md`, the `flow-creator` skill, `CHANGELOG.md`
