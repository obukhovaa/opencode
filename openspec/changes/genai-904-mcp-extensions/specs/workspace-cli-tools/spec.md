# Spec Delta

## ADDED Requirements

### Requirement: `opencode tools serve` answers pre-2026 and 2026-07-28 clients

The served MCP server SHALL answer, on the same standard input and output, a client that opens with `initialize` under the revision that exchange negotiates, and a client that sends 2026-07-28 requests, statelessly and including `server/discover`. Tools, schemas, argument policy, permissions and limits SHALL be the same for both.

#### Scenario: Pre-2026 client

- **WHEN** a client sends `initialize`, then `tools/list` and a `tools/call`
- **THEN** it gets the tool list and the call's result as before this change

#### Scenario: Modern client

- **WHEN** a client sends `server/discover` and then a `tools/call` carrying its protocol version in `_meta`, with no `initialize`
- **THEN** discovery lists revision `2026-07-28` and the call returns the same result as for the pre-2026 client

#### Scenario: Policy holds in both eras

- **WHEN** either client calls a tool with a denied argument
- **THEN** the result is the same error naming the argument and no process is started

### Requirement: `opencode tools serve` offers the skills its manifests name

A manifest SHALL be able to name skills in a `skills` list, resolved from the project and global skill directories. When a served manifest names at least one resolvable skill, `tools serve` SHALL declare the skills extension to 2026-07-28 clients, answer `skills/list` and `skills/get` with entries that carry sizes and SHA-256 digests, and serve each file as a `skill://<name>/…` resource. A name that does not resolve SHALL be reported by `tools list` and served nowhere.

#### Scenario: Manifest with a skill

- **WHEN** a served manifest names the skill `warehouse-cli` and a modern client calls `skills/list`
- **THEN** the result holds `skill://warehouse-cli/SKILL.md` with its frontmatter and a digest for every file of the skill

#### Scenario: File read

- **WHEN** the client reads `skill://warehouse-cli/SKILL.md` with `resources/read`
- **THEN** the bytes hash to the digest the listing gave

#### Scenario: No skills named

- **WHEN** no served manifest names a skill
- **THEN** discovery lists no skills extension and `skills/list` is answered with method-not-found

#### Scenario: Unresolved name

- **WHEN** a manifest names a skill that no skill directory holds
- **THEN** `opencode tools list --strict` fails naming the manifest and the skill, and `tools serve` logs it and serves the tool without that skill

### Requirement: `opencode tools serve` answers a long call with a task

When a 2026-07-28 `tools/call` declares the tasks extension and its process has not finished within 10 seconds, `tools serve` SHALL answer with a task, keep running the call under its own limits, and answer `tasks/get` with the status and, at the end, the result a synchronous call would return. `tasks/cancel` SHALL stop the call's process group. A finished task SHALL stay retrievable for 10 minutes. A call that does not declare the extension SHALL run synchronously as before.

#### Scenario: Short call

- **WHEN** a declaring client calls a tool that finishes in one second
- **THEN** the answer is an ordinary result

#### Scenario: Long call

- **WHEN** a declaring client calls a tool that runs for 40 seconds
- **THEN** the answer after 10 seconds is a task in status `working`, and `tasks/get` returns `completed` with the tool's output once it finished

#### Scenario: Cancel

- **WHEN** the client sends `tasks/cancel` for a running task
- **THEN** the process group is stopped and `tasks/get` reports `cancelled`

#### Scenario: Client without the extension

- **WHEN** a client that does not declare the tasks extension calls the same long tool
- **THEN** the call blocks until the tool finishes or its timeout, as before this change

#### Scenario: Timeout inside a task

- **WHEN** a task's process exceeds the call's timeout
- **THEN** `tasks/get` reports `completed` with the same error result a synchronous call returns on timeout
