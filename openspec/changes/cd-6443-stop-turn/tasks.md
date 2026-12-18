# Tasks

- [x] 1.1 `inbox.Box.Drop(sessionID)` keeps the delivery hook and watch; test
- [x] 1.2 `agent.ErrTurnStopped`, `CancelWithCause` (`agent.CauseCanceller`), `AgentEvent.Cause` and `AgentEvent.TurnStopped`; cause pinned by tests (plain cancel, caller cancel with and without a cause, a stop that lost the race)
- [x] 1.3 `Service.StopTurn`, `stopWait`, the `stopped` frame (`bridge.TurnStopNotifier`, `external` adapter), progress status `stopped`
- [x] 1.4 `POST /router/control` (`200`, `404 no_binding`, `400 unknown_kind` / `bad_request`), basic auth as `/router/inbound`
- [x] 1.5 `runStep`: a stopped turn of an interactive step waits on the inbox and runs again
- [x] 1.6 Tests: stop mid-stream, during a tool call (sequential, parallel, MCP, a tool ignoring its ctx), queues dropped with ids, pending question, `stopping` then the frame, plain `/stop` unchanged, the route's answers and auth, the interactive step (survives, cause pinned, flow cancel and shutdown still fail or leave it)
- [x] 1.7 `docs/bridge.md`, `docs/flows.md`
- [ ] 1.8 Once approved with CI green: push to the fork and open the upstream PR (`piano-agent-debug` "Contributing an OpenCode runtime change")
