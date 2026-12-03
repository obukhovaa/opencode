## 1. Engine

- [x] 1.1 `guardedRouteTargets`: follow every rule and fallback from the start step, and count a step only when a rule from another step without `cycle: true` or `postpone: true` enters it
- [x] 1.2 `planStart` refuses a parallel done step only when it is in that set

## 2. Docs

- [x] 2.1 `docs/flows.md` "Starting at a step": the join refusal leaves out rewinds, postpones, self-loops and fallbacks

## 3. Tests

- [x] 3.1 The acp-onboarding shape (a fork whose later step rewinds to the fork, a parked step, fallbacks) is accepted for a start at a forked step and for a start after the fork
- [x] 3.2 A chain that passes a `cycle: true` rule and then enters the done step through a plain rule is still refused
- [x] 3.3 A run started at a step that rewinds into a done parallel step runs that step's agent again
- [x] 3.4 The existing start-at tests pass unchanged
