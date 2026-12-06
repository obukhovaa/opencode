# Tasks

- [x] 1.1 `answerBeforeQuestion` on `config.Agent` and `AgentInfo` (frontmatter), merged by config overlay and markdown merge; schema regenerated; viper round-trip test
- [x] 1.2 Guard in phase 1 of `streamAndHandleEvents` (`question_guard.go`): opt-in, not auto-answered, window since the latest non-synthetic user message, no visible text, a non-question tool called, not fired yet in the window
- [x] 1.3 Agent tests, one per scenario (`question_guard_test.go`)
- [x] 1.4 Bridge test: the held-back call posts nothing, the recovered text precedes the question
- [x] 1.5 `question` description note
- [x] 1.6 `docs/agents.md`
