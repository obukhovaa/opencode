## Why

The `external` channel's consumer shows message text to an end user. The bridge still sends it tool activity as text: per-call cards at `full` verbosity, a `✗` card when a tool fails in a run without a progress card, and failure lines when a progress frame is rejected. That text can hold arguments, result bodies and raw errors, not only tool names. The `progress` frame also carries the raw error in `lastFailureReason`. When the run itself fails or cannot start, the reply quotes its error too.

The spec requires every failure to surface, so the text cannot simply be dropped: a failure needs another way to the consumer.

## What Changes

- Peers whose adapter takes structured progress (`ProgressRelayer`, only `external` today) never get tool cards or failure lines as text.
- A failure reaches them as a `progress` frame. In a run without a card (tool updates off, or started at `full`) the frames start at the first failure and end with the run's terminal state. A run with no failure sends none, as today.
- `lastFailureReason` on the frame is the fixed text `tool call failed` after a failure. The key and its empty value before a failure stay.
- When a run fails or cannot start, they get a fixed sentence without the error. The same goes for a failed heartbeat turn.
- An outbound message that is only an echoed attribution envelope is not sent, and the envelope is also recognised for the `external` channel.
- Slack, Telegram and Mattermost are unchanged.

## Capabilities

### Modified Capabilities

- `chat-bridge`: where tool activity and failures go for relay peers, and what the progress frame and the run failure reply say about a failure.
- `bridge-heartbeat`: the failure line of a relay peer has no reason.

## Impact

- `internal/bridge/service` (`progress.go`, `dispatch.go`, `send.go`, `attribution.go`), `internal/bridge/external/adapter.go`, `internal/heartbeat`, `docs/bridge.md`.
- **Relay contract:** same keys and types. `lastFailureReason` no longer holds the tool's error. A consumer that wants it reads the session store or telemetry. A relay that rejects `progress` frames no longer gets failures as text.
- No `Config` change, so `opencode-schema.json` is not regenerated.
