# Tasks

- [x] 1.1 `dispatchTool` marks a `question` call that the run's cancellation (not a deadline) cut off, logs it at info, and keeps its span out of `ERROR` (`Span.SetInterrupted`)
- [x] 1.2 A per-run `runTrace` on the run context records the last reply text and the interrupted wait; `traceFinishReason` reads `interrupted` and `traceRunOutput` keeps the last reply text
- [x] 1.3 Tests: the finish-reason table, an interrupted question wait end to end, and real failures that stay errors (a deadline during the wait, a cancelled tool that is not a human wait, a failing tool)
- [x] 1.4 `docs/telemetry.md`
- [ ] 1.5 Dev check after a fork release and the c2-agent bump: a question open during a `piano-ai` daemon redeploy shows no `ERROR` level and keeps the answer as the trace output
