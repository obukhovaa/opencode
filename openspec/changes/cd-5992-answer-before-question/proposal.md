# Proposal

## Why

A client-facing agent on an adaptive-thinking Claude model looked an answer up, wrote that answer only
in its thinking block, then called `question` to offer a next step (CD-5992). The chat bridge shows text
parts only, which is right, since reasoning is private. So the person saw the offer and no answer.
Prompt wording alone did not stop it.

## What Changes

- New per-agent opt-in `answerBeforeQuestion` (boolean, default `false`), in `.opencode.json` and in
  markdown agent frontmatter. Flow steps inherit it from their agent.
- When it is on, and questions reach a person, phase 1 of tool dispatch answers a `question` call
  without running it when, since the person's latest message, the agent has called another tool but
  written no non-blank reply text. The result is a fixed, non-error hint: the question was not shown,
  thinking is hidden, write the answer as reply text, then ask again. At most once per user message;
  the held-back call is no progress and does not reset loop detection. Other calls in the same message
  run normally.
- One sentence in the `question` tool description for every agent: the user sees only reply text and
  the question, never the agent's thinking.

## Impact

`internal/config`, `internal/agent` (registry), `internal/llm/agent` (dispatch), `internal/llm/tools`
(question description), `cmd/schema` and `opencode-schema.json`, `docs/agents.md`. No migration.
Agents without the flag see only the new description sentence.
