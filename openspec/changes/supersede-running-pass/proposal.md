# Proposal

## Why

A step entered again through a `cycle: true` rule skips the "already started" guard and starts even when an earlier pass of the same step still runs. Both passes use the step's one agent session, so the new pass is refused with `ErrSessionBusy` and fails the run. This happens when a person goes back to an earlier step while a long build runs and continues again: the build takes minutes, and a retry that comes after a few seconds still finds the session busy.

## What Changes

- A `cycle: true` arrival from another step that finds passes of the target step unfinished in this run cancels their whole step context with the cause `flow.ErrStepSuperseded`, waits for them to return and for the session to be free, and then starts.
- A superseded pass has no outcome: no row write, no state or error event, no retry, park, fallback or rules.
- The wait is limited to 30 seconds. Past it the new pass fails with an error that names the reason; two passes never run at once.
- Unchanged: self-loops, postpones, fallback arrivals, a person's stop of one turn, an abort, a process shutdown, and a cycle re-entry of a step that has ended.

## Capabilities

### New Capabilities

- `flow-runtime-cycles`: what a `cycle: true` re-entry does when the step still runs.

## Impact

`internal/flow` (`step_pass.go`, `service.go`), `internal/app/flow_sessions.go` (the inbox acknowledgement of a step uses the run's context), `docs/flows.md`, the `flow-creator` skill. No config, flow schema, API or migration change.
