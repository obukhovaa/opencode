# Proposal

## Why

A person chatting with the agent (an onboarding run's interactive step, or a Piano AI daemon
conversation) has no way to stop only the agent's current turn (CD-6443). The `/stop` text commands
answer in chat, are subject to the channel's command allowlist, fail an interactive flow step (its
`runStep` reads the cancelled run as a failed attempt) and leave inbox items that the next run would
deliver. The orchestrator and the SPA need a typed request that ends the turn, says what it dropped,
and leaves the session and the step usable.

## What Changes

- `POST /router/control` with `kind: "stop_turn"`: drops the input waiting for the peer's session (app
  queue, dispatcher queue, session inbox), closes a pending question unanswered, cancels the run with
  the cause `agent.ErrTurnStopped`, and answers `{outcome, droppedMessageIds}` with outcome `stopped`,
  `nothing_running` or `stopping` (the run had not ended within a code constant of 10 s).
  Refusals are `404 {"error":"no_binding"}` and `400 {"error":"unknown_kind"|"bad_request"}`.
- A relay frame of kind `stopped` (`requestId`, `outcome`, `droppedMessageIds`) after the stopped
  run's last frame; the run's progress card closes with the new status `stopped`, with no error.
- `agent.CancelWithCause` (optional interface `agent.CauseCanceller`) and `agent.ErrTurnStopped`: the
  run context is made with `context.WithCancelCause`, and the terminal event carries `Cause`;
  `Cancel` keeps its behaviour.
- `inbox.Box.Drop`: drops the queue and keeps the session's delivery hook and watch.
- `runStep`: a run that ended with `ErrTurnStopped` does not fail an interactive step, consume an
  attempt, re-prompt, fall back to prose or emit `flow.step.failed`; the step waits on its inbox and
  runs again on the same session.
- Unchanged: the `/stop`, `/cancel` and `/abort` commands, `Cancel`, every other way a run is cancelled,
  and the configuration (no new key).

## Impact

`internal/inbox`, `internal/llm/agent` (`agent.go`, `session_locks.go`, `newfortest.go`),
`internal/bridge` (`bridge.go`), `internal/bridge/external` (`relay.go`, `adapter.go`),
`internal/bridge/service` (`stop_turn.go`, `http_control.go`, `dispatch.go`, `cancel.go`,
`progress.go`, `interactive_inbox.go`), `internal/flow` (`turn_stop.go`, `service.go`),
`docs/bridge.md`, `docs/flows.md`. No config, schema or migration change.
