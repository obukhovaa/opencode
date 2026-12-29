## 1. Source

- [x] 1.1 `InboundSourceNotice`; `POST /router/inbound` accepts it with text only
- [x] 1.2 The question-reply routes skip a `notice`; no answer acknowledgement; no chat command
- [x] 1.3 A buffered `notice` never answers a question registered later (`inbox.PopFirstWhere`)

## 2. Hold

- [x] 2.1 A `notice` that arrives while a question is open is held in order and delivered as ordinary input after the question is settled

## 3. Tests and docs

- [x] 3.1 Tests for each item above
- [x] 3.2 `docs/bridge.md`, `CHANGELOG.md`
