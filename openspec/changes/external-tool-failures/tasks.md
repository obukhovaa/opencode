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
