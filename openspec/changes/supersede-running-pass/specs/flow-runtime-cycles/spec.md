## ADDED Requirements

### Requirement: A cycle re-entry replaces the running pass of the step

When a rule marked `cycle: true` of another step enters a step that has an unfinished pass in the same run, the runtime SHALL cancel that pass's whole step context with the cause `ErrStepSuperseded`, SHALL wait until the pass has returned and the step's session is free, and SHALL then run the new pass with the new args. At most one pass of the step SHALL use the step's session at a time.

#### Scenario: Going back while a parallel step works

**Background for all scenarios in this requirement**

The new pass's iteration SHALL be one more than that of every earlier pass. The step's `flow_states` row SHALL carry the new args and iteration, with status `running`, from before the wait. A pass that has already started to report its own outcome SHALL NOT be cancelled; the new pass SHALL wait for it to return.

**Example**

- **GIVEN** a step `build` in iteration 1 is running its agent
- **WHEN** another step completes and its `cycle: true` rule enters `build`
- **THEN** iteration 1 is cancelled once, iteration 2 runs with the new args and completes, and the run ends completed

#### Scenario: Second re-entry during the wait

- **GIVEN** iteration 2 is waiting for iteration 1 to stop
- **WHEN** `build` is entered again through a `cycle: true` rule
- **THEN** iteration 2 ends without running its agent, and iteration 3 runs once iteration 1 has stopped

#### Scenario: Process shutdown during the wait

- **WHEN** the process shuts down while iteration 2 is waiting
- **THEN** the row stays `running` with iteration 2 and its args, so recovery continues the new entry

### Requirement: A superseded pass has no outcome

A superseded pass SHALL NOT write the step's row, publish a completed, failed or postponed state, emit an agent event on the run's channel, start another attempt, park the step, follow `fallback.to` or its rules, or set the run's error. This SHALL hold whatever its agent returns after the cancellation.

#### Scenario: Step with a retry and a fallback

- **GIVEN** `build` declares `fallback: {retry: 1, to: rescue}`
- **WHEN** its running pass is superseded and its agent reports the cancellation
- **THEN** the pass is not retried, `rescue` does not run and no `failed` state is published

#### Scenario: Agent answers in spite of the cancellation

- **WHEN** the superseded pass's agent returns a normal result
- **THEN** the result is dropped, and the steps after `build` run once, for the new pass

### Requirement: The wait for a superseded pass is bounded

The new pass SHALL wait at most 30 seconds. When an earlier pass has not returned or the session is not free by then, the new pass SHALL fail with an error that says its earlier pass did not stop, and SHALL NOT start its agent. The failure SHALL be handled like any other step failure.

#### Scenario: Tool that ignores the cancellation

- **WHEN** the superseded pass is still inside a tool call after 30 seconds
- **THEN** the new pass is recorded as `failed` with that error, and the late result of the old pass changes nothing

#### Scenario: Another re-entry while the old pass is still stuck

- **WHEN** the step is entered again after such a failure and the old pass still has not returned
- **THEN** the new entry waits for the old pass too, and never runs beside it

### Requirement: Other entries do not stop a running pass

A self-loop, with or without `cycle: true`, a postponed entry and a fallback arrival SHALL NOT supersede a pass. A person's stop of one turn, an abort and a process shutdown SHALL keep their behaviour.

#### Scenario: Self-loop marked as a cycle

- **WHEN** a step's own `cycle: true` rule routes back to it after it completed
- **THEN** the next iteration runs as before, and no pass is cancelled
