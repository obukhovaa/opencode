## 1. Tool text

- [x] 1.1 The fan-out sends no tool cards to relay peers
- [x] 1.2 `deliverProgress` sends relay peers no failure lines when `SendProgress` fails
- [x] 1.3 A run without a card relays its progress from the first failure to the terminal state

## 2. Progress frame

- [x] 2.1 `lastFailureReason` is a fixed text after a failure

## 3. Attribution envelope

- [x] 3.1 Skip a send that is empty after the strip and has no attachments
- [x] 3.2 Strip the envelope of the `external` channel

## 4. Tests and docs

- [x] 4.1 Tests for each item above; Slack output unchanged
- [x] 4.2 `docs/bridge.md`

## 5. Run errors

- [x] 5.1 The run failure reply reaches relay peers without the reason
- [x] 5.2 The reply for a run that cannot start is the same fixed sentence for relay peers; the sanitised reason is logged
- [x] 5.3 The heartbeat failure line reaches relay peers without the reason
- [x] 5.4 Tests for each item above; Slack text unchanged
- [x] 5.5 `docs/bridge.md`
