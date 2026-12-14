# Proposal

## Why

On 13 Dec the `piano-ai` daemon pod got SIGTERM for a redeploy while a `question` call was open
(CD-5615). The person had already read the answer the agent wrote before the question. The trace
nevertheless read as a failure: the `question` tool at level `ERROR` ("context canceled"),
`finish_reason=canceled`, and trace output `error: context canceled` in place of the answer. The
frustration watch read that as "the agent's only reply was an error" and filed it to support.

## What Changes

- A run cancelled while a `question` waits for the user's answer (a process shutdown, a redeploy, the
  caller's cancel) records `finish_reason = interrupted` instead of `canceled`.
- Its trace output is the last reply text the run wrote, not the cancellation error. A run that wrote
  no reply text before the wait gets a neutral marker.
- The `question` tool observation cut off that way keeps level `DEFAULT`, with the reason in its status
  message. It is no longer at level `ERROR`.
- Unchanged: a real tool failure, a step deadline that ends the wait, and the cancellation of any tool
  that does not wait for a person stay errors. The model and the session still get the same error tool
  result, which durable question recovery reads, and the run still returns the cancellation error.

## Impact

`internal/llm/agent` (`tool_dispatch.go`, `trace_run_metadata.go`, `agent.go`), `internal/langfuse`
(`Span.SetInterrupted`), `docs/telemetry.md`. No config, schema or migration change.
