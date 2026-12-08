## MODIFIED Requirements

### Requirement: Bounded declarative input

A read plan SHALL accept `steps`, `return` and optional boolean `parallel`. Each step SHALL contain a unique `id`, exact `tool`, literal object `arguments`, required `select` and optional `bindings`. A binding SHALL contain `target`, an earlier `step` and `pointer`; it SHALL replace an existing argument location with that earlier projected value. Targets SHALL be distinct, nonoverlapping RFC6901 pointers below the argument root. Value selection SHALL contain `fields`, or `rows`, `fields` and `limit`: 1–32 named RFC6901 field pointers and, for rows, an array pointer and limit of 1–100. Row pointers SHALL be relative to each row. Missing required values SHALL fail; null SHALL remain valid. Numeric JSON IDs SHALL retain their exact value and numeric type through child requests and model-visible tool-call history.

IDs SHALL match `[A-Za-z][A-Za-z0-9_-]{0,63}`; tool names SHALL be nonempty and at most 256 UTF-8 bytes, projection field names 1–64 UTF-8 bytes, and pointers at most 1024 UTF-8 bytes. When present, `return` SHALL contain 1–8 distinct existing IDs. Only a one-step plan MAY omit it, returning that step. Multi-step omission and mixed discovery/execution SHALL fail preflight with specific hints. Pointer overlap SHALL be checked after escape decoding; array indices SHALL be canonical nonnegative decimal indices without leading zeros, and `-` SHALL NOT be an array target. Literal target existence SHALL be checked before execution; earlier-result pointer existence SHALL be checked when that result is available.

The tool SHALL reject unknown keys, duplicate JSON keys, invalid references, invalid pointers and invalid selection shapes before the first child call. The original outer input SHALL be validated before pre-hook normalization and rewritten input SHALL be validated again. JSON parsing SHALL preserve numeric lexemes, reject invalid UTF-8 and trailing JSON values, and enforce the nesting bound. The tool SHALL NOT execute expressions, dynamic tool names, loops, fanout or automatic pagination.

#### Scenario: Dependent read
- **WHEN** a later step binds its existing `/id` argument to an earlier projected `/id`
- **THEN** it receives that JSON value without an intervening model turn or string interpolation

#### Scenario: Invalid plan
- **WHEN** a plan contains a future reference, duplicate step ID, overlapping binding targets or unknown field
- **THEN** no child call runs and the response identifies invalid input

#### Scenario: Missing field differs from null
- **WHEN** a selected field is absent
- **THEN** projection fails explicitly rather than substituting null
- **AND** an explicitly present null value remains selectable

#### Scenario: Normalized MCP object differs from REST
- **WHEN** a caller selects `/sha` from an MCP object containing only `/diff_refs/head_sha`
- **THEN** projection fails with a diagnostic identifying the caller's `/sha` selector
- **AND** the diagnostic does not disclose any unselected response keys or values
- **AND** a corrected selection of `/diff_refs/head_sha` succeeds


#### Scenario: Explicit alternatives and optional fields

- **WHEN** a caller supplies one to four distinct RFC6901 pointers for a field or row array
- **THEN** the first present field value (including null) or first matching array SHALL be selected in order from post-hook JSON
- **AND** an absent alias listed in `optional` SHALL be omitted and counted in `steps[].missingOptional`, and the envelope SHALL report `complete:false`
- **AND** a missing required field, missing row array or binding to an omitted alias SHALL fail

#### Scenario: Recover after inspecting a shape

- **WHEN** a required field is missing and a caller inspects the shape before correcting the projection
- **THEN** the probe SHALL count toward its own per-tool repetition streak and respect existing blocks on the underlying read
