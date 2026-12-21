# Bridge HTTP API

## Purpose

Defines the HTTP surface for the chat bridge: routes mounted under `/router/*` on opencode's existing API mux, covering proactive send (`/router/send`), explicit session binding (`/router/bind`, `/router/unbind`), per-platform identity CRUD, per-identity groups toggle, and the bridge sub-tree of `/health`. All mutating endpoints persist via `config.UpdateCfgFile` and mutate `cfg.Router` in memory so the running bridge sees changes without a restart. Bare TS-bridge-era paths are intentionally not aliased.
## Requirements
### Requirement: HTTP surface mounted on existing opencode mux under `/router/*`

The bridge SHALL mount all HTTP routes on opencode's existing API mux (`internal/api/server.go`). The bridge MUST NOT start a second HTTP server, and MUST reuse opencode's existing auth middleware and the localhost-only default network posture. All bridge routes MUST live under the `/router/*` namespace.

#### Scenario: Routes available under /router/ on the existing port

**Background for all scenarios in this requirement**

The bridge MUST NOT expose bare `/send`, `/identities/*`, or `/config/groups` paths — the only published external consumer (the `openrouter-communication` skill) is updated in lockstep with this change.

**Example**

- **WHEN** `opencode serve --port 3456` runs with the bridge enabled
- **THEN** `POST /router/send`, `/router/identities/*`, `/router/bind`, `/router/unbind`, `/router/config/groups` are reachable on port 3456

#### Scenario: Bare paths return 404

- **WHEN** a client calls `POST /send` (the TS-bridge-era bare path)
- **THEN** the response is 404 — no implicit alias is provided

#### Scenario: No second listener

- **WHEN** the bridge starts
- **THEN** no additional `net.Listen` call occurs in `internal/bridge/`; routes are registered on the existing mux

### Requirement: POST /router/send for proactive delivery

The router SHALL support proactive delivery through `POST /router/send`.

#### Scenario: Send text to a configured peer

**Background for all scenarios in this requirement**

The bridge SHALL expose `POST /router/send` matching the functional contract of the TS bridge's `/send` endpoint at `health.ts`, with two intentional differences:

1. No `autoBind` field — explicit `/router/bind` is the only binding path.
2. Path is namespaced under `/router/`.

Request body specifies destination (channel, identity, peerId), message content, optional mention prefix, and optional attachments. Response includes per-recipient delivery status. Tests MUST cover the scenarios in `health-send.test.js` (446 LOC), adapted to the new path.

**Example**

- **WHEN** `POST /router/send` is called with `{channel:"slack", identity:"default", peerId:"D012345", text:"hi"}`
- **THEN** the request is dispatched to the Slack adapter and the response reports per-peer success/failure

#### Scenario: Send to a Slack user ID (auto-DM resolution)

- **WHEN** `POST /router/send` is called with `{channel:"slack", identity:"default", peerId:"U01ABC123", text:"hi"}`
- **THEN** the bridge calls `conversations.open` to obtain a DM channel and posts the message there; the response reports the resolved DM channel ID in `deliveredTo`

#### Scenario: Send with file attachments

- **WHEN** the request body includes a `files` array with local paths
- **THEN** the adapter uploads each file (subject to platform size limits per the adapter spec) and the response reports per-file delivery status

#### Scenario: Send with mention prefix

- **WHEN** the request body includes `{mention: "<@U01ABC>", text: "review please"}`
- **THEN** the outbound message text is `<@U01ABC> review please` (mention prepended)

#### Scenario: autoBind field rejected

- **WHEN** the request body includes `{autoBind: true}`
- **THEN** the request fails with 400 and a message pointing at `/router/bind` as the explicit binding endpoint

### Requirement: POST /router/bind and POST /router/unbind

The bridge SHALL expose `POST /router/bind` to associate one or more peers with an opencode session, and `POST /router/unbind` to dissociate. Both endpoints operate on the `bridge_sessions` table directly and start/stop the per-`sessionId` dispatch goroutine as appropriate.

#### Scenario: Bind a session to a single Slack DM

**Background for all scenarios in this requirement**

`POST /router/bind` request body:

```json
{
  "sessionId": "sess-uuid",
  "peers": [
    {
      "channel":  "slack",
      "identity": "default",
      "peerId":   "D012345",
      "mention":  "<@U01ABC>"
    }
  ]
}
```

`POST /router/unbind` request body — either form is valid:

```json
{ "sessionId": "sess-uuid" }                    // unbind ALL peers
{ "sessionId": "sess-uuid", "peers": [...] }    // unbind specific peers
```

**Example**

- **WHEN** `POST /router/bind` is called with `{sessionId: "S", peers: [{channel: "slack", identity: "default", peerId: "D012345"}]}`
- **THEN** a `bridge_sessions` row exists with the specified values; the per-`S` dispatch goroutine starts; subsequent inbound from `D012345` resolves to session `S`

#### Scenario: Bind a session to multiple reviewers

- **WHEN** `POST /router/bind` is called with two peer entries across Slack and Telegram
- **THEN** two `bridge_sessions` rows are created, both with `session_id == "S"`; outbound for session `S` fans out to both

#### Scenario: Bind a Slack channel without thread (mutation on first outbound)

- **WHEN** `POST /router/bind` is called with `peers: [{channel: "slack", identity: "default", peerId: "C0DEF456"}]` AND the session subsequently emits an agent message
- **THEN** the bridge posts to channel `C0DEF456`, captures the returned `ts`, and mutates the `bridge_sessions.peer_id` to `C0DEF456|<ts>` so future outbound posts in-thread and future inbound from that thread resolves correctly

#### Scenario: Bind a Slack user ID (auto-DM resolution before persistence)

- **WHEN** `POST /router/bind` is called with `peers: [{channel: "slack", identity: "default", peerId: "U01ABC123"}]`
- **THEN** the bridge calls `conversations.open` to obtain a DM channel ID `D012345`, substitutes it, and persists the row with `peer_id = "D012345"`; the response reports the resolved value

#### Scenario: Unbind all peers for a session

- **WHEN** `POST /router/unbind` is called with `{sessionId: "S"}` only
- **THEN** all rows in `bridge_sessions` with `session_id = "S"` are deleted; the per-`S` dispatch goroutine exits

#### Scenario: Partial unbind

- **WHEN** `POST /router/unbind` is called with `{sessionId: "S", peers: [{channel: "slack", identity: "default", peerId: "D1"}]}` while session `S` is bound to three peers
- **THEN** only the matching row is deleted; the other two bindings persist; the dispatch goroutine continues running

### Requirement: Identity CRUD endpoints under /router/identities/*

The bridge SHALL expose identity CRUD endpoints at the following paths:

- `GET|POST|DELETE /router/identities/telegram[/:id]`
- `GET|POST|DELETE /router/identities/slack[/:id]`
- `GET|POST|DELETE /router/identities/mattermost[/:id]`

Every `POST` and `DELETE` MUST persist the resulting `.opencode.json` via `config.UpdateCfgFile` AND mutate the in-memory `config.cfg.Router` so the running bridge sees the change immediately without process restart.

#### Scenario: Add a new Slack identity

- **WHEN** `POST /router/identities/slack` is called with valid bot and app tokens for id `secondary`
- **THEN** `.opencode.json` is updated atomically with the new identity, `config.cfg.Router.Channels.Slack.Apps` contains `secondary`, and the Slack adapter starts the new identity without a process restart

#### Scenario: Delete an identity

- **WHEN** `DELETE /router/identities/telegram/default` is called
- **THEN** `.opencode.json` is updated atomically removing the identity, `config.cfg.Router.Channels.Telegram.Bots` no longer contains `default`, the corresponding adapter is stopped, and any `bridge_sessions` rows referencing the removed identity are deleted (cascading cleanup of orphaned bindings)

### Requirement: Per-identity groupsEnabled toggle under /router/config/groups

The bridge SHALL expose `GET|POST /router/config/groups`. The request body of `POST` MUST specify the identity scope (`{channel, identityId, enabled}`); there is no global `groupsEnabled` setting in the Go bridge. The endpoint persists the change to `.opencode.json` and updates `cfg.Router` in memory.

#### Scenario: Enable groups for one Mattermost instance

- **WHEN** `POST /router/config/groups` is called with `{channel:"mattermost", identityId:"default", enabled:true}`
- **THEN** `cfg.Router.Channels.Mattermost.Instances["default"].GroupsEnabled` is set to `true`, persisted, and the running Mattermost adapter starts accepting group-DM messages for that identity

#### Scenario: Request without identity scope rejected

- **WHEN** `POST /router/config/groups` is called without an `identityId`
- **THEN** the request fails with 400 and a message indicating per-identity scope is required

### Requirement: Extended /health reports per-identity bridge status

The `GET /health` endpoint SHALL include a `bridge` object with overall status, per-identity adapter status, and per-identity binding count.

#### Scenario: All adapters healthy

**Background for all scenarios in this requirement**

The per-identity entry MUST include at minimum `status` (one of `running`, `degraded`, `disabled`, `error`), `lastError` (string or null), `lastInboundAt` (unix-millis timestamp or null), `lastFailureAt` (unix-millis timestamp or null — distinct from `lastInboundAt` so transient delivery failures surface independently of inbound flow), and `boundSessions` (count of active bindings for this identity).

**Example**

- **WHEN** `GET /health` is called and all enabled identities are running
- **THEN** the response includes `bridge.status == "ok"` and `bridge.adapters[<id>].status == "running"` for every enabled identity

#### Scenario: One adapter degraded

- **WHEN** the MySQL `GET_LOCK`-holding connection for Slack `default` has dropped and is being reacquired
- **THEN** `bridge.adapters["slack:default"].status == "degraded"` and `lastError` carries a clear message

#### Scenario: Per-peer outbound failure surfaces

- **WHEN** a fan-out delivery to one of three bound peers fails (DM closed)
- **THEN** the identity's `lastFailureAt` is updated, `lastError` carries a redacted description of which peer failed and why; `status` remains `running` (single-peer failures don't degrade the whole adapter)

#### Scenario: Bridge disabled

- **WHEN** `cfg.Router == nil` or no channel is enabled
- **THEN** `bridge.status == "disabled"` with no `adapters` map

### Requirement: All mutating endpoints persist via UpdateCfgFile

Every mutation endpoint that changes `.opencode.json` MUST persist via `config.UpdateCfgFile` (the exported, atomic temp-write + rename + parent-dir fsync version shipped under the `config-atomic-writeback` capability) AND mutate the in-memory `cfg` alongside per that capability's documented contract. The bridge MUST NOT write `.opencode.json` directly.

#### Scenario: Crash mid-CRUD leaves prior or new file, never truncated

**Background for all scenarios in this requirement**

`/router/bind` and `/router/unbind` do NOT modify `.opencode.json` — they only touch the `bridge_sessions` table — and are exempt from this requirement.

**Example**

- **WHEN** a `POST /router/identities/slack` request is interrupted by SIGKILL during the writeback
- **THEN** `.opencode.json` on disk is either the prior contents or the new contents — never a truncated/invalid JSON

#### Scenario: Bridge sees its own write without restart

- **WHEN** `POST /router/identities/telegram` returns 200 for a new identity
- **THEN** the Telegram adapter for that identity is observably running before the next process restart, because the handler mutated `cfg.Router` in memory alongside the file write

#### Scenario: Bind does not touch .opencode.json

- **WHEN** `POST /router/bind` is called
- **THEN** `.opencode.json` is not modified; only the `bridge_sessions` table is updated

### Requirement: Auth and network posture preserved

The bridge endpoints MUST use opencode's existing API middleware for authentication and MUST inherit the localhost-only default network posture of the existing API server. No new auth scheme is introduced.

#### Scenario: Unauthenticated request rejected

- **WHEN** an unauthenticated request reaches `POST /router/identities/slack`
- **THEN** opencode's existing API middleware rejects it with the same status code as other authenticated endpoints

### Requirement: Pool-mode inbound is delivered only to an owned interactive session

When `opencode serve` runs with `--pool-mode`, `POST /router/inbound` SHALL accept an inbound only when the peer has a binding whose session the flow engine has marked interactive in the current process. Otherwise it SHALL respond `409` with a JSON body carrying `sessionNotOwned: true` and SHALL NOT enqueue the inbound. In pool mode, the inbound dispatcher SHALL NOT hand an inbound to the workspace default agent.

#### Scenario: Container restarted mid-step

**Background for all scenarios in this requirement**

The flow engine SHALL set the interactive marker before it binds a step's peers and clear it only after they are unbound. Without `--pool-mode`, behaviour is unchanged.

**Example**

- **WHEN** a pool pod's process restarts while an interactive step was waiting, the peer's binding survives, and the orchestrator forwards a reply
- **THEN** the endpoint responds `409` with `sessionNotOwned: true` and no agent runs

#### Scenario: Owned interactive session

- **WHEN** an interactive flow step in this process has bound the peer
- **THEN** the endpoint responds `202`, including for a reply forwarded the instant the binding is registered

#### Scenario: Step ends between accept and dispatch

- **WHEN** an inbound is accepted but the step completes before the inbound is dispatched
- **THEN** the inbound is dropped and the default agent does not run

#### Scenario: Non-pool pod

- **WHEN** `opencode serve` runs without `--pool-mode` and the peer has no binding
- **THEN** the endpoint responds `202` and a session is allocated as before

### Requirement: POST /router/inbound 429 carries Retry-After and saturation body

A rate-limited `POST /router/inbound` SHALL return 429 with Retry-After and a saturation response.

#### Scenario: Channel full returns enriched 429

**Background for all scenarios in this requirement**

When `POST /router/inbound` returns `429 Too Many Requests` because the shared inbound
channel is full (`default:` branch in the non-blocking select), the response SHALL include:

1. A `Retry-After` header with an integer value (seconds) indicating the minimum wait
   before retrying. The value SHALL be derived from the expected drain rate; a value of
   `1` (one second) is a safe conservative default for v1.
2. A JSON response body of the form:
   ```json
   {
     "error": "inbound dispatcher full",
     "retryAfterSeconds": <N>,
     "dispatcherSaturated": true
   }
   ```
   The `dispatcherSaturated: true` field is a stable machine-readable signal that allows
   mediators to distinguish a capacity-related 429 from a rate-limiting 429 that might
   originate from other middleware.

The existing `"inbound dispatcher full; retry"` string is replaced by the structured body
above. Callers that parse only the status code are unaffected (they still receive 429).

**Example**

- **GIVEN** the shared `inboundCh` (cap 64) is full when `POST /router/inbound` arrives
- **WHEN** the non-blocking select takes the `default:` branch
- **THEN** the response is `429 Too Many Requests` with:
  - `Retry-After: 1` (or the computed value) in the response header
  - JSON body `{"error":"inbound dispatcher full","retryAfterSeconds":1,"dispatcherSaturated":true}`

#### Scenario: Normal enqueue returns 202 Accepted unchanged

- **GIVEN** the shared `inboundCh` has capacity
- **WHEN** `POST /router/inbound` arrives with a valid body
- **THEN** the response is `202 Accepted` with `{"ok":true}`; no behavior change

#### Scenario: Mediator observes dispatcherSaturated to distinguish from rate-limit

- **GIVEN** an orchestrator mediator receives a 429 from `POST /router/inbound`
- **WHEN** the mediator inspects `dispatcherSaturated` in the response body
- **THEN** `true` indicates a capacity constraint (retry after the header-specified delay);
  absent or `false` would indicate a different 429 origin (distinguishing future cases)

### Requirement: POST /router/inbound SHALL accept a batch of messages with ids

`POST /router/inbound` SHALL accept an optional `messages` array of `{id, text}` objects as an alternative to `text`. Each `id` and `text` SHALL be non-empty. A body that carries both `messages` and `text` or attachments, or neither, SHALL be rejected with 400. A batch SHALL enter the session in one step, never split across sessions or interleaved with other input.

#### Scenario: Valid batch accepted
- **WHEN** an inbound with `messages: [{id: "a", text: "Make my discounts steeper"}, {id: "b", text: "except for Premium"}]` is posted for an owned interactive session
- **THEN** the response is 202 and both messages enter the session's inbox in order

#### Scenario: Mixed body rejected
- **WHEN** an inbound carries both `text` and `messages`
- **THEN** the response is 400 and nothing is enqueued

#### Scenario: Empty id rejected
- **WHEN** a `messages` entry has an empty `id`
- **THEN** the response is 400 and nothing is enqueued

### Requirement: Request-bound question replies preserve router state

`POST /router/questions/{requestID}/reply` SHALL use existing router HTTP authentication and require an expected sessionId and exactly one of answers or text. Text SHALL use the existing single-prompt label/numeric/multiple/custom codec inside the runner. Answer counts, multiplicity, canonical labels and Custom permission SHALL be validated before settling the exact request/session through the in-process service.

#### Scenario: A recovered selected answer settles the router

**Background for all scenarios in this requirement**

Pending/nudge state SHALL be cleared; only canonical option labels SHALL enter stale-click suppression. Malformed input SHALL return 400; lifecycle/session conflicts SHALL return 409, with a machine-readable code. An unavailable router SHALL return 503. No refusal SHALL enqueue generic inbound.

**Example**
- **WHEN** a live request is answered with its exact session
- **THEN** Ask receives canonical answers, future nudge sweeps do not remind for it, and duplicate choice clicks are suppressed

#### Scenario: Custom text is repeated deliberately
- **WHEN** an accepted custom answer is followed by a plain message with the same text
- **THEN** that message is not swallowed by the new route's stale-click cache

#### Scenario: Invalid answer shape or disallowed custom value
- **WHEN** an answer count or multiplicity is wrong, or a value is not allowed by its prompt
- **THEN** the route returns 400 with answer_shape or invalid_answer, and the request stays pending

#### Scenario: Reply arrives before fan-out
- **WHEN** a bound reply settles a request before the router processes the request's Created event
- **THEN** the delayed event sends no widget and restores no pending question or nudge

#### Scenario: Reply races buffered fan-out
- **WHEN** a bound reply settles a request before a buffered auto-answer finishes
- **THEN** the buffered message is requeued at the head of the inbox as follow-up, ahead of later buffered messages, and no settled pending request or nudge is restored

#### Scenario: The step unbinds during a buffered answer
- **WHEN** ClearSession ends ownership while a buffered reply is in progress
- **THEN** its failure cannot restore pending state or input to the ended step

#### Scenario: Queued input precedes fan-out
- **WHEN** id-bearing queued input is already waiting when a bound reply arrives before fan-out
- **THEN** the question closes as unanswered, the reply returns 409 queued_input_pending, and the queued input remains

### Requirement: Settled replies have bounded idempotent acknowledgements

The runner SHALL retain at most 256 settled reply receipts for five minutes, with request/session identity and a digest of the submitted representation, never prompt/answer text. An identical replay within that window SHALL return 200 with alreadyAnswered true without another Reply, including while a replacement question is pending. A different session or payload SHALL conflict. First success SHALL return alreadyAnswered false.

#### Scenario: Applied answer response is lost

**Background for all scenarios in this requirement**

Receipt expiry, eviction or process loss SHALL NOT allow an old request to answer a newer question.

**Example**
- **WHEN** the same exact request/session/payload is retried while its receipt remains
- **THEN** the caller gets 200 alreadyAnswered true and no second answer occurs, without requiring the old pending request to exist

#### Scenario: Old request conflicts with a replacement
- **WHEN** a changed answer is submitted for an old settled request while a replacement is pending
- **THEN** the route returns 409 reply_conflict and the replacement stays pending

#### Scenario: Receipt no longer available
- **WHEN** a settled request has no retained receipt or live service request
- **THEN** it returns 409 without another answer; the caller must inspect run state rather than use a generic fallback

#### Scenario: Older runner lacks the route
- **WHEN** a caller reaches an older runner without this operation
- **THEN** it fails closed and SHALL NOT fall back to raw question-service HTTP or generic inbound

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
