## Context

A chat button needs to cancel one turn while preserving the conversation and the interactive step. The existing chat commands end the step and send a reply.

## Goals / Non-Goals

Keep the session, binding and inbox delivery hook available for later input. Preserve command behavior and existing flow cancellation and shutdown rules.

## Decisions

- Resolve the binding once and check pool ownership against that session ID. Discard waiting input before cancellation so queued messages cannot restart the agent.
- Publish a cause-aware cancellation function and completion channel together in the process-wide session slot. Capture them before closing the question and cancelling descendants. The slot can belong to a different agent instance. A second lookup could cancel a successor.
- Wait for the captured turn and dispatcher progress close. Return `stopping` after ten seconds and finish the relay notification in a supervised worker.
- Use the same interactive wait and resume loop for the initial invocation and structured output recovery. Each invocation gets its normal step timeout. The enclosing flow context bounds the wait for reviewer input.

## Risks / Trade-offs

The relay is best effort. A cancelled client may miss the HTTP result, and a process exit may interrupt the deferred frame. The bridge keeps the existing binding and uses the caller's request ID for correlation.
