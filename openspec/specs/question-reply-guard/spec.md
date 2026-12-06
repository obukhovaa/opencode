# question-reply-guard Specification

## Purpose

Give a person the agent’s visible answer before presenting a follow-up question after tool use.

## Requirements
### Requirement: Opt-in answer-before-question guard

An agent SHALL be able to set `answerBeforeQuestion` (boolean, default `false`) in `.opencode.json` or in
its markdown frontmatter. When it is `false` or absent, `question` calls SHALL behave as they do today.

#### Scenario: Agent without the flag

- **WHEN** an agent without `answerBeforeQuestion` calls `question` after a lookup, with no reply text
- **THEN** the question is shown as today

#### Scenario: Flag read from markdown frontmatter

- **WHEN** a markdown agent type declares `answerBeforeQuestion: true`
- **THEN** the loaded agent config has the flag on

### Requirement: Hold back an offer the person would see without an answer

For an agent with `answerBeforeQuestion: true`, in a session whose questions reach a person, the
runtime SHALL NOT show a `question` call when, among the assistant messages since the person's latest
message (the current one included), no text part has non-blank text and at least one tool other than
`question` was called. The runtime SHALL instead answer that call, without running it, with a
non-error tool result telling the model that the question was not shown, that its thinking is hidden
from the person, and that it should write its answer as reply text before it asks again.

Messages the runtime injects on the agent's behalf (synthetic messages, such as background task
completions) are not the person's messages and do not start a new window.

#### Scenario: Answer only in reasoning, then an offer (CD-5992)

- **WHEN** after the person's message the agent calls `read_onboarding_status`, then emits an assistant
  message with reasoning, no text and a `question` call
- **THEN** the question is not shown to the person
- **AND** the model receives a non-error tool result for that call saying to write the answer as reply
  text first
- **AND** nothing is posted to the chat for that held-back call, no `✗` line included

#### Scenario: The model recovers

- **WHEN** after the held-back call the model writes reply text and calls `question` again
- **THEN** the person sees the reply text, then the question

#### Scenario: Text already shown

- **WHEN** the agent wrote non-blank reply text earlier in the same window, then calls `question`
- **THEN** the question is shown

#### Scenario: Clarifying question before any lookup

- **WHEN** the only tool call since the person's message is `question`
- **THEN** the question is shown

#### Scenario: Auto-answered session

- **WHEN** the session's questions are auto-answered (auto-approve and unattended, not an interactive flow step)
- **THEN** the guard does not run

#### Scenario: Other calls in the same message

- **WHEN** the held-back `question` shares an assistant message with other tool calls
- **THEN** the other calls run and return their results as usual

### Requirement: At most once per user message

The guard SHALL hold back at most one `question` call per window since the person's latest message.
The held-back call SHALL NOT count as progress, and SHALL NOT reset loop detection.

#### Scenario: Model ignores the hint

- **WHEN** the guard already held back a `question` in this window and the model calls `question`
  again, still with no reply text
- **THEN** the question is shown

#### Scenario: New user message

- **WHEN** the person sends a new message after the guard fired
- **THEN** the guard can fire again in the new window

### Requirement: The question tool states that thinking is hidden

The `question` tool description SHALL tell every agent that the person sees only reply text and the
question, never the agent's thinking, and that any answer or finding belongs in the reply before the
question.

#### Scenario: Description

- **WHEN** any agent's tool list includes `question`
- **THEN** its description carries that note
