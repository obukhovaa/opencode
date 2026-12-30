## Why

A client that talks to the bridge through `POST /router/inbound` sometimes sends automatic context the person did not type, such as a line saying which screen they opened (CD-6560). The bridge reads any plain text that arrives while a question is pending as that question's answer, and a question that allows a custom answer accepts any text. So the automatic line answers the question, and the person's real reply arrives as a new message.

A caller can already name how an inbound was produced, but the bridge knows no source for text that is not an answer. The bridge also keeps plain messages that arrive while no question is pending and answers the next question from the oldest of them, which would take such a line too.

## What Changes

- A new inbound source `notice` marks automatic context. The caller names it; the bridge never infers it from the text or from a client id.
- A `notice` inbound never answers a question. It skips the request-bound reply route, the flow-question reply route and the pending-question route, whatever its `questionRequestId` or text holds, and it gets no answer acknowledgement.
- A `notice` inbound that arrives while a question is open is held in order, and delivered as ordinary input for the next turn once no question is open, however the question was settled. A question registered before the delivery holds it again.
- A `notice` inbound buffered while no question is pending is never taken to answer a question registered later. It stays queued for the agent loop.
- `POST /router/inbound` accepts `source: notice` with text only. A `notice` that carries a messages batch or attachments is rejected with 400, because a batch closes a pending question unanswered.
- A `notice` inbound is never run as a chat command.

## Capabilities

### Modified Capabilities

- `bridge-http-api`: the `notice` source on `POST /router/inbound`.
- `interactive-step-inbox`: a `notice` never answers a question and waits for the question to be settled.

## Impact

- `internal/bridge` (`InboundSourceNotice`), `internal/bridge/service` (`inbound.go`, `http_inbound.go`, `question.go`, `notice_hold.go`), `internal/inbox` (`PopFirstWhere`).
- Wire contract: a new value of the existing `source` field. A caller that does not send it is unaffected. A peer that forwards inbounds to this bridge must accept the value before callers send it.
- No `Config` change, so `opencode-schema.json` is not regenerated.
