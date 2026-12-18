## ADDED Requirements

### Requirement: POST /router/control SHALL stop the current turn of a peer's session

The bridge SHALL expose `POST /router/control` behind the same HTTP Basic authentication as `/router/inbound`. Its body SHALL be `{"kind": "stop_turn", "peer": {"channel", "identity", "peerId"}, "requestId": "..."}`, with `peer` in the form `/router/inbound` carries it. A stop SHALL end only the current turn of the session the peer is bound to: the binding, the session and an interactive flow step SHALL stay usable, and the next message SHALL start a new run.

In this order, a stop SHALL drop the input waiting for the session (the app queue, the dispatcher's queue and the session inbox, whose delivery hook and watch stay registered), close the session's pending question as unanswered, and cancel the run with the cause `ErrTurnStopped` together with the session's async subagents and background tasks. It SHALL then wait for the run to end and for its progress card to close, for at most 10 seconds (a code constant, not a configuration key).

It SHALL answer `200 {"outcome": ..., "droppedMessageIds": [...]}` with `droppedMessageIds` always an array of the ids of the `messages` batches it dropped unread. `outcome` SHALL be `stopped` when a run was cancelled and has ended or input was dropped, `nothing_running` when there was no run and nothing to drop, and `stopping` when the run was cancelled but had not ended in time. It SHALL answer `404 {"error": "no_binding"}` when the peer has no binding, or under `--pool-mode` its session is not owned by a live interactive step; `400 {"error": "unknown_kind"}` for a kind it does not know; and `400 {"error": "bad_request"}` for any other malformed body. The `error` codes SHALL NOT change. `/stop`, `/cancel` and `/abort` SHALL keep their behaviour.

#### Scenario: A run is stopped

- **WHEN** a run is in flight on the peer's session and a `stop_turn` request arrives
- **THEN** the run ends with the cause `ErrTurnStopped`, the answer is `200` with outcome `stopped`, and the session is idle

#### Scenario: Nothing to stop

- **WHEN** the peer's session has no run and nothing queued
- **THEN** the answer is `200 {"outcome": "nothing_running", "droppedMessageIds": []}`

#### Scenario: The run does not end in time

- **WHEN** the cancelled run has not ended after 10 seconds
- **THEN** the answer is `200` with outcome `stopping`, and the `stopped` frame is sent when the run ends

#### Scenario: Queued input is dropped

- **WHEN** a dispatcher queue and the session inbox hold input with message ids at the stop
- **THEN** none of it starts or joins a run, the answer lists its ids, and input pushed afterwards is delivered and acknowledged as before

#### Scenario: Refusals

- **WHEN** the peer is not bound, or the kind is unknown, or the body is malformed
- **THEN** the answers are `404 {"error": "no_binding"}`, `400 {"error": "unknown_kind"}` and `400 {"error": "bad_request"}`

### Requirement: A stopped run SHALL close its progress as stopped and the relay SHALL get a stopped frame

The progress card of a run stopped with `ErrTurnStopped` SHALL end with status `stopped`, not `error`, and SHALL name no error; the `stopped` run SHALL post no failure line and none of the text it had written before the stop. A peer whose adapter relays frames SHALL then receive one frame of kind `stopped` with a `stopped` object `{requestId, outcome, droppedMessageIds}`, sent after the run's last frame, so a consumer that applied every earlier frame can close the turn on it. A stop answered `stopping` SHALL send the frame, with outcome `stopped`, when the run ends.

#### Scenario: Stop mid-stream

- **WHEN** a run is stopped while the provider stream is open
- **THEN** its last progress frame has status `stopped`, the assistant message is stored as cancelled, and the `stopped` frame follows that progress frame

#### Scenario: Another cancel keeps its status

- **WHEN** a run is cancelled with `/stop`
- **THEN** its progress closes with status `error` as before and no `stopped` frame is sent
