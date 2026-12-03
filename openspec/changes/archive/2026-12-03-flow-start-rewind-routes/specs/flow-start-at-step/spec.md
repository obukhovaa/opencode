## MODIFIED Requirements

### Requirement: The supplied outputs route to the start step as a resume would walk them

Before writing anything, the engine SHALL walk from the flow's first step over the supplied outputs, evaluating each step's rules on its output at iteration 1, as the resume planner walks completed rows. Every step the walk reaches SHALL be a done step or `StartAt`; the walk SHALL reach `StartAt`; and every done step SHALL be reached. The first arrival at `StartAt` SHALL decide its args and predecessor. A done step the walk did not reach `StartAt` through SHALL be refused when `StartAt` can route to it through a chain of rules or fallbacks whose last edge is one the diamond-convergence guard checks: a rule from another step without `cycle: true` or `postpone: true`. Recorded as completed, such a step would never run after `StartAt`. A done step that `StartAt` can enter only through a `cycle: true` rule (a rewind), a postpone, a self-loop or a fallback SHALL be recorded, because the guard lets that arrival through and the step runs again.

#### Scenario: A gap before the start step is refused

- **WHEN** a flow `gather → draft → review` is started at `review` with an output for `gather` only
- **THEN** the run is refused, naming `draft`, and no flow state is written

#### Scenario: A stray done step is refused

- **WHEN** `DoneSteps` holds an output for a step the walk to `StartAt` never reaches
- **THEN** the run is refused

#### Scenario: A join on a parallel branch is refused

- **WHEN** a flow `a → [s, c]`, `s → join`, `c → join` is started at `s` with outputs for `a`, `c` and `join`
- **THEN** the run is refused, naming `join`, because `s` routes to it and it would never run

#### Scenario: A parallel branch the start step cannot reach is recorded

- **WHEN** a flow `a → [s, c]` with no join is started at `s` with outputs for `a` and `c`
- **THEN** `a` and `c` are recorded as done and the run enters `s`

#### Scenario: A rewind into a parallel branch is recorded

- **WHEN** a flow `h → [y, s]`, `s → p`, with `p → h` and `p → y` both `cycle: true`, is started at `s` with outputs for `h` and `y`
- **THEN** `h` and `y` are recorded as done and the run enters `s`, and a rewind from `p` runs `y` again

#### Scenario: A join reached through a rewind is still refused

- **WHEN** a flow `a → [s, c]`, `s → x` with `cycle: true`, `x → c` is started at `s` with outputs for `a` and `c`
- **THEN** the run is refused, naming `c`, because `x` enters it through a rule the guard checks

#### Scenario: Outputs that route nowhere are refused

- **WHEN** a done step's output makes none of its rules route on
- **THEN** the run is refused because `StartAt` is never reached

#### Scenario: A done step that routes back to itself is refused

- **WHEN** a done step's output routes the step to itself or to a postpone
- **THEN** the run is refused
