# auto-compaction Specification

## Purpose
Defines when a session's history is compacted automatically, how the context size is counted for that decision, which threshold applies, what the summarizer is given, and how a call that failed near the window is reported.
## Requirements
### Requirement: A turn is checked before its first model call

The system SHALL, when `autoCompact` is enabled, count a session's history plus the incoming user message before the user message is persisted and before the turn's first model call, and SHALL compact the session synchronously when the count reaches the effective threshold. When it compacts, the system SHALL persist the user message after the summary message. The check SHALL apply to every agent run, regardless of entry point (chat bridge, daemon, ACP, CLI, TUI, flow step).

#### Scenario: Session over the threshold compacts before the first call

**Background for all scenarios in this requirement**

A compaction failure SHALL be logged as a warning and the turn SHALL continue. On an auto-resume turn the system SHALL keep the trailing synthetic completion messages after the summary in the turn's history. When an asynchronous summarization of the session is in flight on the same agent, the system SHALL wait for it (bounded) and count the history it leaves before deciding. The system SHALL also check the first model call after a non-interactive run re-enters its loop for drained background tasks.

**Example**

- **WHEN** a session whose history is over the effective threshold receives a new user message
- **THEN** the summarizer runs before the agent's first model call of that turn
- **AND** the first model request starts with the summary
- **AND** the persisted user message has a later sequence number than the summary message

#### Scenario: Session under the threshold is not compacted

- **WHEN** a session's history plus the incoming user message is under the effective threshold
- **THEN** no summarizer call is made before the turn's first model call

#### Scenario: Auto-resume turn

- **WHEN** a turn has no user content and no attachments (auto-resume)
- **THEN** only the existing history is counted, and no user message is persisted

#### Scenario: Auto-resume turn compacts

- **WHEN** an auto-resume turn's history, ending with a synthetic tool call and tool result for a finished background task, is over the effective threshold
- **THEN** the session is compacted before the first model call
- **AND** the first model request is the summary followed by that tool call and tool result

#### Scenario: Summarization already in flight

- **WHEN** a turn starts while an asynchronous summarization of the same session is running on the agent
- **THEN** the turn waits for it to finish before counting
- **AND** counts the history from the new summary, without starting a second summarization

#### Scenario: Non-interactive re-entry over the threshold

- **WHEN** a non-interactive run waits for its background tasks and their completions push the history over the effective threshold
- **THEN** the session is compacted before the model call that reacts to them
- **AND** that call's request is the summary followed by the completions' tool calls and tool results

#### Scenario: Cycle one is not compacted twice

- **WHEN** the pre-turn check compacts the session
- **THEN** the in-loop check does not compact again before the first model call of the same cycle

### Requirement: A forked flow step starts from its parent's summary

The system SHALL, when a flow step with `session.fork` copies a session that has a summary message, record the copy of that summary as the fork's summary message, so the fork's model requests start from the summary as the parent's do. A fork of a session without a summary SHALL have no summary message.

#### Scenario: Fork of a compacted step

- **WHEN** a flow step with `session.fork` starts after the previous step's session was compacted
- **THEN** the step's session holds a copy of every message of the previous session
- **AND** its first model request starts with the copy of the summary, not with the history the summary replaced

#### Scenario: Fork of an uncompacted step

- **WHEN** a flow step with `session.fork` starts after a previous step whose session was never compacted
- **THEN** the step's session has no summary message and its first model request carries the whole copied history

### Requirement: Compaction threshold is configurable per agent

The system SHALL accept `agents.<name>.compactionThreshold` in `.opencode.json` and `compactionThreshold` in agent markdown frontmatter, a number in (0, 1]. A value outside that range SHALL be warned about and ignored. The effective threshold SHALL be: the flow step's `compact.threshold` when set, else the agent's `compactionThreshold` when set, else 0.95. The per-agent value SHALL NOT enable compaction when `autoCompact` is off. The field SHALL appear in the generated configuration JSON schema.

#### Scenario: Agent threshold applies to daemon turns

- **WHEN** `agents.neo.compactionThreshold` is 0.4 and a run carries no flow-step threshold
- **THEN** compaction triggers at 40% of the model's context window

#### Scenario: Flow step wins

- **WHEN** the agent's `compactionThreshold` is 0.4 and the flow step's `compact.threshold` is 0.7
- **THEN** the effective threshold is 0.7

#### Scenario: Invalid value

- **WHEN** the agent's `compactionThreshold` is outside (0, 1]
- **THEN** a warning is logged and the default 0.95 applies

### Requirement: Summarizer input is bounded

Summarizer input SHALL be bounded.

#### Scenario: Already-overflowed session recovers

**Background for all scenarios in this requirement**

The system SHALL build the summarizer's input from the history starting at the session's current summary message (the prior summary kept as the head), not from the full message log, rendered as a text transcript: each message becomes one text entry with its role kept, tool calls render as `[tool_call <name> id=<id>] <input>`, tool results as `[tool_result <name> id=<id>] <content>`, a server tool search as one line with its query and the tools it found (or its error), a tool result without a name takes its call's, reasoning is dropped, and each tool input or result over 2,000 estimated tokens keeps its head and tail around a marker naming the omitted size. The summarizer request SHALL be one user message holding the transcript followed by the compaction prompt, with no tool, tool-search or reasoning blocks. The budget SHALL be 90% of the summarizer model's context window, lowered to the effective `summarizerMaxInputTokens` when that is set and smaller. When the transcript plus the compaction prompt and the summarizer's system prompt reaches the budget, the system SHALL drop the oldest entries until it fits, SHALL NOT leave a tool result without its tool call at the head of the input, and SHALL log a warning with the number of dropped messages. The size SHALL be the local estimate, with the budget scaled by the session's reported usage when that usage exceeds the local estimate of the same raw history. When the dropped entries would include the turn's prompt (the latest user message that is not synthetic and has text), the system SHALL keep that entry, after the prior summary and before the note that reports the dropped messages, and SHALL count it in the budget, unless it alone exceeds half of the budget left after the prior summary and the fixed parts, or keeping it would leave the input over budget or no entry after the cut. A summarizer context window of 0 and no `summarizerMaxInputTokens` SHALL disable trimming.

**Example**

- **WHEN** a session's post-summary history exceeds the summarizer's window
- **THEN** the oldest messages are dropped, the summary is produced, and the next model call starts from the new summary

#### Scenario: The turn's prompt survives a trim

- **WHEN** the oldest messages are dropped and the cut passes the turn's prompt, such as a flow step's task
- **THEN** the summarizer input still carries that prompt, after the prior summary when there is one, followed by the note that reports the dropped messages

#### Scenario: Undercounting estimate is calibrated

- **WHEN** the local estimate of the history fits the summarizer's window but the session's reported usage for the same history does not
- **THEN** the oldest messages are dropped as if the history were the reported size

#### Scenario: Tool-heavy history with deferred tools and thinking

- **WHEN** the history holds tool calls, tool results, server tool-search blocks and signed thinking blocks
- **THEN** the summarizer request is one text-only user message: tool activity appears as tagged lines, the found tools as one line, and no thinking text

#### Scenario: Oversized tool result

- **WHEN** a tool result is larger than 2,000 estimated tokens
- **THEN** the transcript keeps its head and tail with an omission marker in between

### Requirement: Compaction leaves turn state intact

The system SHALL NOT send a forced tool choice to the summarizer, even when the turn that compacts forces one. A compaction before a turn's first model call SHALL NOT reduce the turn's task budget.

#### Scenario: Forced struct_output turn compacts

**Background for all scenarios in this requirement**

After a compaction, the system SHALL announce the session's deferred external tools again, once, in the first model request that runs from the new summary (inside the compacting turn when a turn compacted, before its first model call or between two of them; in the next turn after a compaction outside a turn), and SHALL NOT count an announcement made before the summary as already made.

**Example**

- **WHEN** a turn that forces the struct_output tool compacts the session
- **THEN** the summarizer request carries no forced tool choice

#### Scenario: Deferred tools after compaction

- **WHEN** a session whose deferred external tools were announced earlier is compacted before a turn's first model call
- **THEN** one new announcement follows the summary in that turn, and later turns add none

#### Scenario: Deferred tools after a compaction between model calls

- **WHEN** a turn whose deferred external tools were announced compacts the session between two of its model calls
- **THEN** the turn's next model request carries one announcement after the summary, and later turns add none

### Requirement: Call failures near the window are diagnosable

The system SHALL, when a model call fails for a reason other than cancellation and the last context count was at least 90% of the model's context window, log a warning naming a likely context overflow, with the session, agent, estimated tokens, context window, ratio and error.

#### Scenario: Stream reset on a near-full context

- **WHEN** a model call fails with a stream error and the last estimate was 97% of the window
- **THEN** a warning names the likely context overflow and suggests compacting or resetting the session

### Requirement: Summarizer input cap is configurable per agent

The system SHALL accept `agents.<name>.summarizerMaxInputTokens` in `.opencode.json` and `summarizerMaxInputTokens` in agent markdown frontmatter, a positive integer of estimated tokens. A negative value SHALL be warned about and ignored. The effective value for a compacting agent SHALL be its frontmatter/registry value, else its `agents.<name>` value, else the `summarizer` agent's value; unset means no cap beyond the window. The field SHALL appear in the generated configuration JSON schema.

#### Scenario: Cap below the summarizer window

- **WHEN** an agent's `summarizerMaxInputTokens` is 300,000 and its summarizer's window is 1,000,000
- **THEN** its compactions send at most about 300,000 estimated tokens, the oldest entries dropped first

#### Scenario: Set on the summarizer

- **WHEN** only `agents.summarizer.summarizerMaxInputTokens` is set
- **THEN** every agent's compaction uses it, and an agent with its own value keeps its own

### Requirement: Failed auto-compactions back off

The system SHALL track consecutive failed compactions per session, in memory. After a failure, automatic compaction SHALL be skipped for the rest of that turn and, in later turns, for 1 minute after the first failure, doubling with each further consecutive failure up to 30 minutes. A successful compaction SHALL reset the count.

#### Scenario: Summarizer keeps failing

- **WHEN** the summarizer fails on the first model call of a turn that makes four model calls
- **THEN** the summarizer is called once in that turn, and not in the next turn inside the backoff

#### Scenario: Wait doubles

- **WHEN** a session's second consecutive compaction fails
- **THEN** no automatic compaction runs for the next 2 minutes

#### Scenario: Backoff expires

- **WHEN** the first failure was 61 seconds ago and a new turn starts over the threshold
- **THEN** the summarizer is tried again, and a second failure sets the wait to 2 minutes

### Requirement: Growth and explicit requests override the backoff

The system SHALL attempt an automatic compaction despite the backoff when the context count has grown by at least 10% of the context window since the last failure, whether or not the failure happened in the current turn. A compaction requested explicitly SHALL ignore the backoff, and its success SHALL reset it.

#### Scenario: Session keeps growing

- **WHEN** a session in backoff grows by 10% of its context window since the last failure
- **THEN** the next check attempts compaction regardless of the wait

#### Scenario: Long turn keeps growing

- **WHEN** a compaction failed earlier in the turn and the tool loop has since grown the context by 10% of the window
- **THEN** the in-loop gate attempts compaction again in that turn

#### Scenario: Manual compaction

- **WHEN** a session in backoff is compacted on request and the summary succeeds
- **THEN** the backoff is cleared

### Requirement: Backoff decisions are logged

The system SHALL log a skipped automatic compaction at INFO with the reason, the count and the earliest next attempt: only a count over the threshold reaches the backoff, and the line explains a check over the threshold that no compaction follows. It SHALL log a failed compaction as a warning with the agent, the trigger, the failure count, the earliest next attempt, the estimated summarizer input and whether it was likely an overflow of the summarizer's window.

#### Scenario: Failure logged

- **WHEN** an automatic compaction fails
- **THEN** a warning names the failure count, when the next attempt may run, and the estimated input size

#### Scenario: Over the threshold and backed off

- **WHEN** a check is over the threshold while a failed compaction's backoff is in force
- **THEN** an INFO line says the compaction was skipped, with the reason and the retry time

### Requirement: Summarizer calls carry diagnostics

The system SHALL attach to the summarizer's telemetry generation the compaction trigger (`pre_turn`, `in_loop`, `overflow_retry` or `manual`), the estimated input tokens, the input message count, the trimmed message count, the truncated tool payload count and the consecutive failure count, without recording the input itself.

#### Scenario: Failed summarizer call

- **WHEN** a summarizer call fails with a stream reset
- **THEN** its generation shows the trigger, the input size and the failure count, and the input is not logged

### Requirement: Summarizer overflow is named

The system SHALL log a warning naming a likely context overflow when a summarizer call fails and its estimated input was at least 90% of the summarizer's context window.

#### Scenario: Summarizer input near its window

- **WHEN** a summarizer call fails with an estimated input at 95% of its window
- **THEN** a warning names the likely overflow and points at `summarizerMaxInputTokens`

### Requirement: The context count is the last reported usage

The system SHALL count the context size for every auto-compaction decision on a history a report covers as the usage reported for the session's last model call (`PromptTokens + CompletionTokens`) plus a local estimate of only the messages after the last message that report covers. It SHALL NOT send a token-count request or estimate the history before that message.

#### Scenario: Reported size over the threshold compacts

**Background for all scenarios in this requirement**

The estimate SHALL price text, tool calls and tool results at 4 bytes per token, and an attachment as the Anthropic and OpenAI converters send it: an image at 1,500 tokens, a PDF at 100 bytes per token with 1,500 as the floor, a text attachment as its text, anything else (audio, video, archives) as the short note that replaces it. An image tool result SHALL count 1,500 tokens where the provider sends it as an image, and its text elsewhere. A context window of 0 SHALL never trigger compaction.

**Example**

- **WHEN** the session's last call reported 756,968 tokens, the local estimate of the same history is 214,983, and the effective threshold is 0.4 of a 1,000,000-token window
- **THEN** the count is 756,968 plus the estimate of the messages after the last assistant message, and compaction triggers

#### Scenario: Reported size under the threshold

- **WHEN** the reported usage plus the delta is under the effective threshold
- **THEN** no summarizer call is made

#### Scenario: Cached prompt tokens are counted once

- **WHEN** a provider reports a prompt of which part was served from cache (Gemini `PromptTokenCount` includes `CachedContentTokenCount`)
- **THEN** the recorded usage counts the cached part once, as cache-read tokens, and the count equals the real prompt plus output

#### Scenario: Attachments in the delta

- **WHEN** the incoming user message carries an image, a 400 KB PDF, a 360 KB text log and a 19 MB voice note
- **THEN** the image adds 1,500 tokens, the PDF 4,000, the log about 90,000 and the voice note the few tokens of its note

#### Scenario: Image tool result

- **WHEN** a tool result since the report is a view_image result
- **THEN** it adds 1,500 tokens on a provider that sends it as an image, and the length of its base64 text on one that sends it as text

### Requirement: The report's last message is its anchor

The system SHALL mark the finished message of a model call whose usage it records as the session's report, and keep the mark when a later finish replaces the reason (a call cancelled during its tools).

#### Scenario: Anchored on the last assistant message

**Background for all scenarios in this requirement**

It SHALL take as the last message a report covers the last non-synthetic assistant message carrying the mark; for a message written before the mark existed, one finished with a reason other than error or canceled; or, when the report is a compaction's (`PromptTokens` 0, `CompletionTokens` above 0), the summary message. A call that failed, was cancelled while streaming, or never finished reports no usage, so the messages before it stay in the delta.

**Example**

- **WHEN** the history ends with an assistant message and the tool results of its calls
- **THEN** the tool results are the delta and nothing before them is estimated

#### Scenario: After compaction

- **WHEN** the session's report is a compaction's summary output
- **THEN** the count is that output plus the estimate of the messages after the summary message

#### Scenario: Background-task completion after the report

- **WHEN** synthetic completion messages follow the last reported assistant message
- **THEN** they are counted in the delta

#### Scenario: A call failed after the report

- **WHEN** a call reported its usage, its tool results pushed the context past the window, and the next call failed with a prompt-too-long error
- **THEN** the next turn's count includes those tool results and the failed message, and the session compacts before calling again

#### Scenario: A call cancelled during its tools

- **WHEN** the last assistant message's call completed and was then cancelled while its tools ran
- **THEN** it is the anchor

#### Scenario: A call cancelled while streaming

- **WHEN** the last assistant message's call was cancelled before it completed
- **THEN** the messages before it are counted in the delta

### Requirement: A history without a report is counted by the provider

The system SHALL, when no report covers the history (no usage recorded, no message to anchor the report, or a compaction whose summary reported no output), count the history with the provider's token count for that check (the provider's count endpoint, or its local estimate when the endpoint is unavailable, which undercounts) and decide on it.

#### Scenario: Forked flow step over the threshold

- **WHEN** a forked flow step's session carries its parent's whole message log and no usage, and the provider counts it over the threshold
- **THEN** it compacts before its first model call

#### Scenario: No report under the threshold

- **WHEN** a session has no recorded usage and the provider counts it under the threshold
- **THEN** no compaction triggers, and the first response's usage decides the next check

#### Scenario: Provider that reports no usage

- **WHEN** every response of a provider carries zero usage
- **THEN** each check counts the history with the provider, as before reported usage decided

### Requirement: A response's summed sampling passes are recorded as its last pass

The system SHALL, when a response sampled more than once (a server-side tool such as tool search runs inside one response, and its usage sums every pass), record the usage of its last pass as the session's last-call usage: from the response's per-pass `usage.iterations` when the upstream sends them, otherwise the input, cache-creation and cache-read counts divided by the number of passes, with the output whole.

#### Scenario: Tool search on a cold cache

**Background for all scenarios in this requirement**

The passes SHALL be counted as one plus each run of server tool results the model sampled after. A streamed response's counts SHALL be divided only when its `message_delta` reported the cumulative input counts; before that they are one pass's. The cost and the session totals SHALL keep the billed, summed counts. A call's cache read SHALL NOT be bounded by the previous call's report.

**Example**

- **WHEN** a response ran one tool search over a 9,612-token cached prefix and reports cache creation 9,612 and cache read 9,612
- **THEN** the recorded last-call usage counts the prefix once

#### Scenario: Tool search on a warm cache

- **WHEN** the same response reports a cache read of 19,224 and no cache creation
- **THEN** the recorded cache read is 9,612

#### Scenario: A stream cut off after a tool search

- **WHEN** a tool-search response's stream ends before its `message_delta`
- **THEN** the recorded usage is the counts it carries, not halved

#### Scenario: A cache read above the previous report

- **WHEN** a retried call reads from cache the prompt its stalled first attempt cached, more than the previous call's prompt plus output
- **THEN** the cache read is recorded as reported

#### Scenario: First call after a compaction

- **WHEN** the call after a compaction reads the system prompt and tools from cache, more than the summary's output
- **THEN** the cache read is recorded as reported

### Requirement: A prompt above the window is recorded at the window

The system SHALL record a last-call prompt larger than the model's context window at the window, lowering the cache read first, then cache creation, then input, and SHALL log a warning naming the reported counts. No single pass can be larger than the window, and counted at the window the session compacts.

#### Scenario: Prompt above the window

- **WHEN** a call reports a prompt larger than the model's context window
- **THEN** the recorded prompt equals the window and the next check compacts

### Requirement: Compaction checks are logged

The system SHALL log every compaction check at INFO with the session, the agent, the reported tokens, the delta, the total, the threshold and whether the count is over it, or, without a report, the provider's count. With auto-compaction disabled the check only sizes `max_tokens` and SHALL log at DEBUG.

#### Scenario: Check under the threshold

- **WHEN** a check counts 350,000 reported and 125 delta tokens against a 400,000-token threshold
- **THEN** one INFO line names those numbers and that the count is not over the threshold

### Requirement: The response budget is lowered per call

The system SHALL size each request's `max_tokens` from the context count, halving the configured value until the count plus `max_tokens` fits the window, and SHALL start from the configured value on every call whose count is under the window, so that a lowered value does not carry over to the next call of another session. The value SHALL reach the request on every provider, Bedrock's wrapped client included.

#### Scenario: A smaller session after a near-full one

- **WHEN** a call near the window lowered `max_tokens` from 64,000 to 32,000, and the next call of the same agent is for a 50,000-token session
- **THEN** that call is sent with `max_tokens` 64,000

### Requirement: A call rejected as too long recovers once

When `autoCompact` is enabled and a turn's main model call fails in the provider stream with a classified context overflow, the runtime SHALL compact history and retry the call at most once per agent run. Recovery requires an active run within its deadline and compaction backoff that allows a retry. Cancellation SHALL NOT trigger recovery.

#### Scenario: Recovered turn

**Background for all scenarios in this requirement**

When the main model call of a turn fails in the provider's response stream (not after the turn's tools ran), the error is not a cancellation, the run is neither cancelled nor past its deadline, `autoCompact` is on, and the failure is classified as a context overflow — the error carries a known provider overflow message (`prompt is too long`, `input is too long`, `exceed context limit`, `context_length_exceeded`, `maximum context length`, `exceeds the context window`, `exceeds the maximum number of tokens`, `exceeded model token limit`, LiteLLM's `ContextWindowExceededError`), or the last context count was at least 90% of the window and the error is neither one the provider already retried as transient (a rate limit or an overload after retries, a 503/529, Bedrock's throttling or unavailable exceptions) nor a timeout (the HTTP client's, a deadline on the request, a stalled stream) — the system SHALL, if the compaction backoff allows it, run one auto-compaction with trigger `overflow_retry` and send the same call again on the compacted history. The failed call's message SHALL be finished as an error, with error results for any tool calls it streamed, before compacting. The retry SHALL NOT count as a turn. At most one such recovery SHALL run per agent run. When the compaction fails, or the retry fails for a reason other than cancellation, the run SHALL fail with the original error and the retry's error SHALL be logged. The recovery SHALL log its cause.

**Example**

- **WHEN** a call fails with `prompt is too long` and the compaction succeeds
- **THEN** the summarizer is called once and the same call is retried on a history headed by the summary, ending with the turn's user message (or the previous tool call and result)

#### Scenario: Overflow again

- **WHEN** the retry also fails with `prompt is too long`
- **THEN** the run fails with the original error after exactly two model calls and one summarizer call

#### Scenario: Transient failure near the window

- **WHEN** a call fails with `maximum retry attempts reached for HTTP 429`, or with an HTTP client timeout, and the last context count was 92% of the window
- **THEN** no compaction runs and the run fails with that error

#### Scenario: Overflow message at any size

- **WHEN** a call fails with `prompt is too long` and the last context count was 10% of the window
- **THEN** the turn compacts once and the call is retried

#### Scenario: Stream reset near the window

- **WHEN** a call fails with a peer HTTP/2 stream reset and the last context count was 92% of the window
- **THEN** the turn compacts once and the call is retried

#### Scenario: No recovery

- **WHEN** `autoCompact` is off, the backoff forbids a compaction, the compaction fails, the error is not an overflow far from the window, the error came after the turn's tools ran, or the run is past its deadline
- **THEN** no retry is made and the run fails with the original error

