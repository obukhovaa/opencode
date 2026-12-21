## ADDED Requirements

### Requirement: POST /router/control SHALL stop the current turn of a peer's session

The bridge SHALL protect `POST /router/control` with the same HTTP Basic authentication as `/router/inbound`. A request with `kind: "stop_turn"`, a nonempty `requestId` and an inbound `peer` (channel, identity and peerId) SHALL end only the current turn. The binding, session and interactive step remain usable. The existing `/stop`, `/cancel` and `/abort` commands SHALL keep their behaviour.

#### Scenario: Peer rebound in pool mode

- **WHEN** a peer points to a session the process does not own at lookup and then moves to an owned session
- **THEN** the bridge returns `404 {"error":"no_binding"}` and leaves both sessions untouched

#### Scenario: Refusals

- **WHEN** a peer has no binding or the pool does not own the bound session
- **THEN** the answer is `404 {"error":"no_binding"}`
- **AND** an unknown kind returns `400 {"error":"unknown_kind"}` and other malformed bodies return `400 {"error":"bad_request"}`

### Requirement: Stop ordering and outcome

The bridge SHALL drain the app queue, dispatcher and inbox, close the pending question unanswered, then cancel the run, async subagents and background tasks. It SHALL wait up to ten seconds for the run and its progress card to finish. The 200 response SHALL include `outcome` and `droppedMessageIds`, an array of unread batch IDs. The codes are stable and the timeout is a code constant.

#### Scenario: A successor starts before the stop settles

- **WHEN** the stopped run releases its slot and another turn starts on the same session
- **THEN** the stop finishes without cancelling or waiting for the successor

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
- **THEN** none of it starts or joins a run, the answer has outcome `stopped` and lists its ids, and input pushed afterwards is delivered and acknowledged as before

### Requirement: A stopped run SHALL close its progress as stopped and the relay SHALL get a stopped frame

A run cancelled with `ErrTurnStopped` SHALL end its progress card with status `stopped`, omit error details and send no failure line or partial reply. After its last frame the relay peer SHALL receive one `stopped` frame carrying `{requestId, outcome, droppedMessageIds}`. If the HTTP answer was `stopping`, the frame SHALL carry `stopped` after completion.

#### Scenario: Stop mid-stream

- **WHEN** a run is stopped while the provider stream is open
- **THEN** its last progress frame has status `stopped`, the assistant message is stored as cancelled, and the `stopped` frame follows that progress frame

#### Scenario: Another cancel keeps its status

- **WHEN** a run is cancelled with `/stop`
- **THEN** its progress closes with status `error` as before and no `stopped` frame is sent
