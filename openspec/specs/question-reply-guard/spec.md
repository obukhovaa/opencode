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

For an agent with `answerBeforeQuestion: true`, in a session whose questions reach a person, the runtime SHALL decide for each `question` call, in call order, whether it is shown, held back or dropped.

A call whose `message` argument is non-blank SHALL be shown. Otherwise the runtime SHALL hold the call back when, in the window since the person's latest message (the current assistant message's earlier calls included), some call of a tool other than `question` has no visible text after it.

#### Scenario: Answer only in reasoning, then an offer (CD-5992)

**Background for all scenarios in this requirement**

Visible text is a non-blank text part in a later assistant message, or a later `question` call that carried a non-blank `message` and was not held back or dropped. Text written in the same assistant message as a call does not count as after it.

A held-back call SHALL NOT run. The runtime SHALL answer it with a non-error tool result telling the model that the question was not shown, that its thinking and any text before the call may not have reached the person, and that it should call `question` again with its answer in `message`.

Messages the runtime injects on the agent's behalf (synthetic messages, such as background task completions) are not the person's messages and do not start a new window.

**Example**

- **WHEN** after the person's message the agent calls `read_onboarding_status`, then emits an assistant message with reasoning, no text and a `question` call without `message`
- **THEN** the question is not shown to the person
- **AND** the model receives a non-error tool result for that call saying to put the answer in the question's `message`
- **AND** nothing is posted to the chat for that held-back call, no `✗` line included

#### Scenario: The model recovers

- **WHEN** after the held-back call the model calls `question` again with its answer in `message`
- **THEN** the person sees the message, then the question

#### Scenario: Retry without a message is held back again

- **WHEN** after the held-back call the model calls `question` again, still without `message` and with no text
- **THEN** that call is held back as well

#### Scenario: Text already shown

- **WHEN** the agent wrote non-blank reply text in an assistant message after its latest lookup, then calls `question` without `message`
- **THEN** the question is shown

#### Scenario: Text before the lookup does not count

- **WHEN** the agent writes "Let me check" together with a lookup call, then calls `question` without `message` in a later assistant message with no text
- **THEN** the question is held back

#### Scenario: Clarifying question before any lookup

- **WHEN** the only tool calls since the person's message are `question` calls
- **THEN** the question is shown

#### Scenario: Auto-answered session

- **WHEN** the session's questions are auto-answered (auto-approve and unattended, not an interactive flow step)
- **THEN** the guard does not run

#### Scenario: Other calls in the same message

- **WHEN** the held-back `question` shares an assistant message with other tool calls
- **THEN** the other calls run and return their results as usual

#### Scenario: Two questions in one message

- **WHEN** after a lookup one assistant message carries two `question` calls, neither with `message`
- **THEN** both are held back

#### Scenario: Invalid question before a retry in the same batch

- **WHEN** a lookup is followed by an invalid question with a message and a valid question without a message in the same batch
- **THEN** the validation failure does not count as a visible answer and the second question is held back

#### Scenario: A later lookup re-arms the guard

- **WHEN** a question with `message` was shown, then the agent calls another lookup and a `question` without `message`
- **THEN** that question is held back

### Requirement: The question tool states that thinking is hidden

The `question` tool description SHALL tell every agent that the person never sees its thinking, that text written before the call may not reach them, and that any answer or finding belongs in the call's `message`, which is shown to them word for word directly above the question.

#### Scenario: Description

- **WHEN** any agent's tool list includes `question`
- **THEN** its description carries that note and names `message`

### Requirement: Question message argument

The `question` tool SHALL accept an optional string argument `message`. When the question reaches a person, the runtime SHALL deliver the trimmed message with the question request so that every surface shows it, word for word, directly above the question. An auto-answered question SHALL ignore it. The argument SHALL be available to every agent, with or without `answerBeforeQuestion`.

#### Scenario: Agent without the flag sends a message

- **WHEN** an agent without `answerBeforeQuestion` calls `question` with a `message` after a lookup
- **THEN** the question is shown and its request carries the message

#### Scenario: Schema

- **WHEN** a model reads the `question` tool schema
- **THEN** `message` is an optional string property and only `questions` is required

#### Scenario: Durable re-ask

- **WHEN** a flow step's question is asked again after a worker restart
- **THEN** the re-asked request carries the same message

### Requirement: Hold-backs are bounded since the person last saw an answer

The guard SHALL count the `question` calls it held back or dropped since the person last saw an answer: since the latest visible text in the window since the person's latest message, or the window's start when there is none. A round the model recovered from (visible text, or a shown `question` with a `message`) SHALL NOT count toward the bound.

#### Scenario: Model ignores the hint

**Background for all scenarios in this requirement**

A call the guard would hold back once three are counted SHALL be dropped instead: it SHALL NOT run, it SHALL be answered with a non-error tool result telling the model that the question is shown only with its answer in `message`, that it should call `question` again with `message` or give its answer as its final reply, and that another `question` without `message` ends its turn, and the runtime SHALL log a warning. A call the guard would hold back once a drop is counted SHALL NOT run either: it SHALL be answered with a non-error tool result saying the turn was ended, the runtime SHALL log a warning, and the run SHALL end after that message's tool results without another model call. A `question` with a non-blank `message` SHALL still be shown after a drop. Held-back and dropped calls SHALL NOT count as progress and SHALL NOT reset loop detection. Nothing is persisted beyond the tool results in the session.

**Example**

- **WHEN** after a lookup the model calls `question` without `message` four times, each in its own assistant message with no text
- **THEN** the first three calls are held back and the fourth is dropped with the drop result and a warning
- **AND** the question never runs, no tool result is an error, and the run ends normally when the model replies with text

#### Scenario: Model ignores the drop

- **WHEN** after a drop the model calls `question` without `message` again, in the same or a later assistant message
- **THEN** the call is not shown and is answered with the ended-turn result and a warning
- **AND** the run ends after that message's tool results, with no further model call and no error result

#### Scenario: Message after a drop

- **WHEN** after a drop the model calls `question` with a non-blank `message`
- **THEN** the question is shown with its message

#### Scenario: Recovered rounds

- **WHEN** within one user message the model runs four rounds of a lookup, a `question` without `message` and a `question` with `message` that the person answers
- **THEN** each round's first call is held back and its second is shown, and no call is dropped

#### Scenario: New user message

- **WHEN** the person sends a new message after the guard held back or dropped calls
- **THEN** the count starts again at zero in the new window
