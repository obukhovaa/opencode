## Why

A run that starts at a step refuses a done step on a parallel branch that the start step can route to, because a join's arrival would be dropped by the diamond-convergence guard and the step would never run after the start. The check follows every rule out of the start step, including the `cycle: true` rules a flow uses to rewind to an earlier step. A rewind is not a join: the guard lets a cycle arrival through, so the done step runs again. Any flow whose later step can rewind to the step that forks the parallel branches therefore refuses every start after the fork. Composer's acp-onboarding flow does this, so every card apply and re-entry into it fails (CD-5839): `holdout` forks into `your-agent`, `prepare-experience` and `tune-theme`, and `preview-and-approve` can rewind to `holdout` and to `your-agent`.

## What Changes

- The parallel-branch check refuses a done step only when the start step can enter it through an arrival the guard checks: a rule from another step without `cycle: true` or `postpone: true`. A done step that the start step can enter only through a rewind (`cycle: true`), a postpone, a self-loop or a fallback is recorded, because the guard lets that arrival through and the step runs again. The chain before that last edge may pass through any rule or fallback.
- Every start the check accepted before is still accepted: it now refuses a subset of what it refused. A run without `startAt` is unaffected.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `flow-start-at-step`: "The supplied outputs route to the start step as a resume would walk them" narrows the parallel-branch refusal to arrivals the guard checks.

## Impact

- `internal/flow/start_at.go`: `routeTargets` becomes `guardedRouteTargets`.
- `docs/flows.md`: "Starting at a step".
- No change to the API, flow YAML, config or the `.opencode.json` schema.
