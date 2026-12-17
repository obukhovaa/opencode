## MODIFIED Requirements

### Requirement: A run's trace records how it ended

When a run ends, the system SHALL record `turns_used` and `finish_reason` on its trace, namespaced like `max_turns`.

`turns_used` SHALL count the model calls the run's agent made, summed across non-interactive re-entries after background tasks, the forced max-turns wrap-up included. A compaction's summarizer call SHALL NOT be counted.

#### Scenario: Natural finish

**Background for all scenarios in this requirement**

`finish_reason` SHALL be:
- `canceled` when the run returned a cancellation error;
- `error` when it returned any other error, or panicked;
- otherwise `turns_exhausted` when a turn-budget gate ended the run;
- otherwise `canceled` when the run's context was cancelled, or `error` when its deadline passed, by the time the run returned a result;
- otherwise `permission_denied` or `canceled` when the final message finished that way;
- otherwise `max_tokens` when the final message stopped on the output-token limit;
- and `end_turn` for every other finish, an accepted `struct_output` included.

A run that would read `canceled` SHALL read `interrupted` instead when its cancellation cut off a tool call waiting for a person's input (a `question`).

**Example**

- **WHEN** the model ends its turn on the first call
- **THEN** the trace carries `turns_used = 1` and `finish_reason = end_turn`

#### Scenario: Budget exhausted

- **WHEN** a run with `max_turns = 1` keeps calling tools and gets the forced wrap-up call
- **THEN** the trace carries `turns_used = 2` and `finish_reason = turns_exhausted`

#### Scenario: Truncated final reply

- **WHEN** the run's last model call stops on the output-token limit
- **THEN** the trace carries `finish_reason = max_tokens`

#### Scenario: Truncated reply the run re-entered past

- **WHEN** a non-interactive run's model call stops on the output-token limit, the run waits on a background task, and its next call ends the turn
- **THEN** the trace carries `finish_reason = end_turn`

#### Scenario: Rejected permission prompt

- **WHEN** a tool call's permission prompt is rejected and the run ends
- **THEN** the trace carries `finish_reason = permission_denied`

#### Scenario: Provider failure

- **WHEN** the model call fails and the run returns the error
- **THEN** the trace carries `finish_reason = error`

#### Scenario: Interrupted background-task wait

- **WHEN** a non-interactive run ends its turn, waits on a background task, and is cancelled (or hits its step deadline) before the task finishes
- **THEN** the run returns its last result with no error, and the trace carries `finish_reason = canceled` (or `error` for the deadline)

#### Scenario: Question open during a redeploy (CD-5615)

- **WHEN** the process shuts down, or the caller cancels the run, while a `question` waits for the user's answer
- **THEN** the run still returns the cancellation error, and the trace carries `finish_reason = interrupted`

#### Scenario: Question wait past the step deadline

- **WHEN** a step's deadline passes while a `question` waits for the user's answer
- **THEN** the trace carries `finish_reason = error`

#### Scenario: Panic

- **WHEN** the run panics
- **THEN** the trace carries `finish_reason = error` and the panic still reaches `RunWith`'s recovery

## ADDED Requirements

### Requirement: An interrupted wait for the user's answer is not a failure

When a run's cancellation (not a deadline) cuts off a tool call waiting for a person's input, the system SHALL record that tool's observation without level `ERROR` and without an error span status, with the reason in its status message. The trace output SHALL prefer the interrupted question's non-blank `message`, then the last non-blank assistant reply, then a neutral marker. It SHALL NOT be the cancellation error.

#### Scenario: Answer, then a follow-up question, then a redeploy

**Background for all scenarios in this requirement**

The model and the session SHALL still receive the same error tool result as before, and the run SHALL still return the cancellation error. A real tool failure, a deadline, and the cancellation of a tool that does not wait for a person SHALL stay errors.

**Example**

- **WHEN** the agent writes "Your plan renews on 1 January." and calls `question`, and the pod gets SIGTERM before the user answers
- **THEN** the `question` observation is not at level `ERROR`, its status message says it was interrupted, and the trace output is "Your plan renews on 1 January."

#### Scenario: A tool that fails

- **WHEN** a tool call returns an error while the run goes on
- **THEN** its observation is at level `ERROR` and the run's `finish_reason` is unaffected

#### Scenario: A cancelled tool that does not wait for a person

- **WHEN** the run is cancelled while a tool other than `question` runs
- **THEN** that tool's observation is at level `ERROR`, the trace carries `finish_reason = canceled`, and the trace output is the cancellation error
