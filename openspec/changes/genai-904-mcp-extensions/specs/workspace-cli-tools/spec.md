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

#### Scenario: Later pre-2026 revision

- **WHEN** a client sends `initialize` asking for revision `2025-11-25`
- **THEN** the answer names `2025-11-25`, where before this change it named `2025-06-18`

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

### Requirement: `opencode tools serve` cancels a call that has not become a task

A `notifications/cancelled` that names a `tools/call` which `tools serve` is still running inside the 10 second window SHALL stop that call's process group; no result SHALL be sent for the call and no task SHALL be created. Once a task was returned for a call, only `tasks/cancel` SHALL stop it. A call that does not declare the tasks extension SHALL be stopped by that notification too, where before this change it ran to its end.

#### Scenario: Cancelled inside the window

- **WHEN** a declaring client sends `notifications/cancelled` for a call three seconds after it sent the call
- **THEN** the call's process group is stopped, the client receives no result and no task for that request id, and `tasks/get` knows no task for it

#### Scenario: Cancellation of a call the SDK serves

- **WHEN** a client that does not declare the tasks extension, of either era, sends `notifications/cancelled` for a call that is running
- **THEN** the call's process group is stopped and the call does not run to its end

### Requirement: `opencode tools serve` answers task requests with the extension's errors

`tasks/get`, `tasks/update` and `tasks/cancel` SHALL be answered with `-32602` for an unknown task id and with `-32021` when the request does not declare the tasks extension. A request that `tools serve` answers itself SHALL be rejected with `-32022`, listing the supported versions, when its protocol version is not one of them.

#### Scenario: Unknown task

- **WHEN** a declaring client sends `tasks/get` with an id no task has
- **THEN** the answer is error `-32602`

#### Scenario: Request without the declaration

- **WHEN** a client sends `tasks/get` for an existing task without declaring the tasks extension
- **THEN** the answer is error `-32021` and the task is unchanged

#### Scenario: Unsupported version

- **WHEN** a `skills/list` request carries a protocol version `tools serve` does not support
- **THEN** the answer is error `-32022` with the supported versions

### Requirement: `opencode tools serve` gives a task an unguessable id and a lifetime

A task id SHALL carry at least 128 random bits. A task's `ttlMs` SHALL be `null` while its call runs and, once the call ended, the time from the task's creation to ten minutes after that end.

#### Scenario: Task id

- **WHEN** two long calls are answered with tasks
- **THEN** each task id encodes at least 128 random bits and neither can be derived from the other

#### Scenario: Time to live

- **WHEN** a task's call ended four minutes after the task was created
- **THEN** `tasks/get` reports `ttlMs` of fourteen minutes, and reported `null` while the call ran
