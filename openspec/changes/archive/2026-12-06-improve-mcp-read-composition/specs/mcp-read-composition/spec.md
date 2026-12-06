## MODIFIED Requirements

### Requirement: Explicit pilot eligibility

The system SHALL require the literal agent grant for `mcp_compose`. With omitted mode or `mode: allowlist`, only exact reviewed `readTools` are eligible and an empty list disables the tool. With `mode: auto`, an explicitly true read-only annotation on a configured MCP tool or an exact reviewed list entry makes the tool a candidate. An explicitly false annotation SHALL veto either route. Every child SHALL be in the current resolved MCP toolset, remain eligible under ordinary grants and permissions, have an unambiguous effective name and respect flow-step denies. Deferred tools SHALL be resolved without altering activation or provider schema order. Allowlist mode SHALL advertise a sorted and deduplicated candidate enum. Automatic mode SHALL use a stable schema and resolve its catalog at execution time.

#### Scenario: Default configuration
- **WHEN** composition is not explicitly enabled
- **THEN** provider tools, their order, system prompt and cache markers are unchanged

#### Scenario: Builtin name collision
- **WHEN** the enabled builtin conflicts with an existing tool named `mcp_compose`
- **THEN** both conflicting declarations are omitted rather than choosing an ambiguous implementation
- **AND** with the builtin disabled, the existing MCP tool retains ordinary dispatch behavior

#### Scenario: Named endpoint is unavailable
- **WHEN** a plan names an endpoint ineligible under the active mode or absent from agent tools, or denied by the flow step
- **THEN** the plan is rejected before its first child call

#### Scenario: Deferred read without a prior search
- **GIVEN** a deferred MCP read is configured, granted, available and read-only
- **WHEN** composition names it before any schema discovery in the session
- **THEN** the read SHALL execute through ordinary child controls
- **AND** neither its activation state nor the model-visible serialized tool set SHALL change

#### Scenario: No exact tools in automatic mode
- **WHEN** an agent grants the wrapper in automatic mode without an endpoint list
- **THEN** a granted tool with an explicit read-only annotation is eligible
- **AND** an unreviewed tool with a missing or false annotation is ineligible

#### Scenario: Reviewed override
- **WHEN** an operator lists a granted tool without a read-only annotation
- **THEN** the tool is eligible in both modes
- **AND** an explicit false annotation still vetoes it

### Requirement: Bounded declarative input

A read plan SHALL accept `steps`, `return` and optional boolean `parallel`. Each step SHALL contain a unique `id`, exact `tool`, literal object `arguments`, required `select` and optional `bindings`. A binding SHALL contain `target`, an earlier `step` and `pointer`; it SHALL replace an existing argument location with that earlier projected value. Targets SHALL be distinct, nonoverlapping RFC6901 pointers below the argument root. Value selection SHALL contain `fields`, or `rows`, `fields` and `limit`: 1–32 named RFC6901 field pointers and, for rows, an array pointer and limit of 1–100. Row pointers SHALL be relative to each row. Missing values SHALL fail; null SHALL remain valid. Numeric JSON IDs SHALL retain their exact value and numeric type through child requests and model-visible tool-call history.

IDs SHALL match `[A-Za-z][A-Za-z0-9_-]{0,63}`; tool names SHALL be nonempty and at most 256 UTF-8 bytes, projection field names 1–64 UTF-8 bytes, and pointers at most 1024 UTF-8 bytes. `return` SHALL contain 1–8 distinct existing IDs. Pointer overlap SHALL be checked after escape decoding; array indices SHALL be canonical nonnegative decimal indices without leading zeros, and `-` SHALL NOT be an array target. Literal target existence SHALL be checked before execution; earlier-result pointer existence SHALL be checked when that result is available.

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

### Requirement: Results expose provenance and incompleteness

The result SHALL include `complete`, requested completed `results`, and ordered `steps` with each step's `id`, `tool` and `status` (`ok`, `failed`, `skipped`, or `discarded`). Row selections SHALL include `totalRows`, `returnedRows` and `limited`. Selection beyond the row limit SHALL return the first N rows in server order, set `limited:true` and `complete:false`, without constituting a tool failure. Projection failures SHALL additionally include `error.selection` diagnostics containing only caller-supplied selection source, field names and pointers, static reasons (`path_not_found` or `expected_array`), and zero-based row indices where applicable. Diagnostics SHALL NOT disclose response keys or values. Field failures SHALL be sorted by field name; object selection SHALL report all failed fields and row selection SHALL report all failed fields in the first failing selected row. Tool guidance SHALL direct callers to observed MCP response paths and bounded shape inspection for unknown shapes rather than repeated selector guesses. Other failures SHALL stop the plan, mark unstarted steps skipped and unconsumed parallel siblings discarded, include an error `code`, `step` and static message of at most 256 UTF-8 bytes that does not echo server payloads or bound values, and set the outer error flag. Human rejection and cancellation SHALL retain their ordinary control outcomes alongside the partial response and accumulated hook context; error propagation SHALL NOT discard that response/context or convert human rejection into a continuing model turn. Hook context SHALL remain visible under existing output bounds, separately from the projected-value budget.

#### Scenario: Partial rows
- **WHEN** a selection requests 10 rows from an array of 12
- **THEN** it returns the first 10, reports both counts and marks the result incomplete

#### Scenario: Projected values exceed the cumulative bound

- **WHEN** projected values across completed and current steps exceed 16 KiB
- **THEN** the plan SHALL fail with `output_limit`
- **AND** `error.limit` SHALL identify `projected_values`, the byte bound and attempted total bytes
- **AND** guidance SHALL recommend fewer fields, bounded row-relative projections or splitting the plan without exposing unprojected values

#### Scenario: Raw response exceeds a bound

- **WHEN** an individual or cumulative raw response exceeds its byte bound
- **THEN** `error.limit` SHALL distinguish `child_response` from `total_response` and report the bound and attempted bytes without response content

#### Scenario: Second step fails
- **WHEN** the second of three steps fails
- **THEN** the response identifies that failure, marks the third skipped, and includes only requested projections successfully completed before the failure

## ADDED Requirements

### Requirement: Bounded shape discovery

A standalone `describe` request SHALL find available composable tools by names or an optional text query within the current resolved and granted MCP catalog and applicable step restrictions. It SHALL return a bounded, deterministic view of input and declared output properties. Missing output metadata SHALL be identified as absent. Discovery SHALL issue no MCP tool calls and SHALL leave deferred activation unchanged.

A plan MAY select `shape` with an RFC6901 pointer as its sole selection form. It SHALL return a bounded structural description of the selected post-hook JSON, including field names and types and a sampled array item shape where present. It SHALL exclude scalar values and mark truncated shape views. A shape selection SHALL use the normal projection budget and SHALL NOT be a binding source. Missing pointers and unsupported child outputs SHALL retain their ordinary failure behavior.

#### Scenario: Discover a tool without a declared output schema
- **WHEN** a caller describes an eligible read without output metadata and then explicitly requests an observed shape
- **THEN** discovery reports the input shape and absence of declared output
- **AND** the subsequent authorized read returns the post-hook structure without scalar values

### Requirement: Bounded parallel reads

A plan with `parallel: true` SHALL allow up to three consecutive independent unbound reads to run concurrently. Steps with bindings and repeated identical requests SHALL preserve ordered dispatch. Without the flag or when the agent disables parallel tool use, the plan SHALL remain sequential. Each admitted child SHALL use ordinary controls and be accounted once. Execution SHALL admit no later group after a failure or control stop. Enclosing timers SHALL pause only for intervals where every outstanding child is waiting on permission. Human denial SHALL still stop the turn.

#### Scenario: Parallel group with a failure
- **WHEN** the second entry in a parallel group fails
- **THEN** the result retains the first requested projection and identifies the failure in plan order
- **AND** any later admitted siblings are marked discarded and later groups do not start

### Requirement: Spill-free hidden overflow and correlated diagnostics

An oversized composition child SHALL fail with bounded byte diagnostics and SHALL NOT persist its unprojected response to scratch storage. When telemetry is enabled its child observations SHALL be children of the wrapper observation and SHALL carry only safe execution metadata.

#### Scenario: Child result exceeds the MCP output cap
- **WHEN** a hidden read exceeds its MCP response limit before projection
- **THEN** the plan reports the actual bytes and applicable bound without writing a scratch file or recording its path
