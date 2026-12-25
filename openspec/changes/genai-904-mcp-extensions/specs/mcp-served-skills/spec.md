# Spec Delta

## Purpose

Makes an MCP server that declares the `io.modelcontextprotocol/skills` extension a source of skills next to the filesystem: its skills are listed with their origin, loaded and verified through the existing `skill` tool, treated as untrusted text from that server, and reach the model only after that skill was approved.

## ADDED Requirements

### Requirement: A server with the skills extension is a skill source

When the skills extension is in use with a server, tool discovery SHALL also call `skills/list`, following its pagination for at most 20 pages and 1000 entries, and keep the valid entries with the tool catalog. An entry that is invalid under the extension's rules SHALL be left out, and the server's status SHALL report each dropped entry with its URI and the reason. Discovery SHALL read the listing only: no `SKILL.md` and no supporting file is fetched before a skill is loaded or a file is read.

#### Scenario: Listing fetched with the tools

- **WHEN** discovery of a server with skills enabled and advertised completes
- **THEN** the server received `skills/list` and no `resources/read`

#### Scenario: Invalid entry

- **WHEN** a listing entry has no `resources` member
- **THEN** that skill is not listed and the server's status reports one dropped entry, with its URI and the reason

#### Scenario: Pre-2026 server

- **WHEN** a server that speaks only the handshake lists the skills extension in its capabilities and the entry enables skills
- **THEN** discovery sends it `skills/list` and its skills are listed

### Requirement: A served skill is named by its server and path

A served skill SHALL be addressed as `<server>:<skill-path>`, where `<server>` is the server's configured name and `<skill-path>` is the path of its `skill://` URI without `/SKILL.md`. The `skill` tool SHALL also accept `<server>:<uri>` with the skill's full URI, which is the only form for a skill with another URI scheme. Names SHALL be compared without regard to letter case. A served skill SHALL never replace or hide a filesystem skill or a skill of another server.

#### Scenario: Same name as a local skill

- **WHEN** a local skill `review` exists and server `tracker` serves `skill://review/SKILL.md`
- **THEN** the listing holds `review` and `tracker:review`, and `skill` with name `review` loads the local one

#### Scenario: Nested path

- **WHEN** a server serves `skill://team/billing/refunds/SKILL.md`
- **THEN** it is addressed as `<server>:team/billing/refunds`

#### Scenario: URI handed to the model

- **WHEN** the model calls `skill` with `tracker:skill://team/billing/refunds/SKILL.md`, a URI it was given by the server's instructions
- **THEN** the same skill is loaded as for `tracker:team/billing/refunds`, under the same permission rules

### Requirement: Served skills are listed with their origin

The `skill` tool's `<available_skills>` block SHALL list each served skill the agent may load after the filesystem skills, ordered by server name and then path, with its name, its description under the existing description cap, and an origin element naming the server. A skill denied by permission, or served by a server whose tools the agent's policy disables entirely, SHALL NOT be listed. Under a listing scope a served skill SHALL be listed by name only.

#### Scenario: Origin shown

- **WHEN** an agent may load `tracker:guide`
- **THEN** its entry carries the name `tracker:guide`, the description from the listing's frontmatter and the origin `tracker`

#### Scenario: Listing budget

- **WHEN** `maxListingChars` cannot hold every entry
- **THEN** served skills are dropped before filesystem skills, and the omission is disclosed as today

#### Scenario: Listing scope

- **WHEN** a flow run's listing scope applies
- **THEN** `tracker:guide` appears in the names-only element and can still be loaded

### Requirement: The served listing does not change between requests

The served entries of an agent's `skill` tool description SHALL be fixed when that agent's toolset is resolved, and SHALL change only when the toolset is rebuilt after a server reconnect, a tool-policy change or a configuration change. A reconnect of one server SHALL change only that server's entries. For unchanged servers the description SHALL be byte-identical across requests and across agents built from the same catalog.

#### Scenario: Server changes its listing mid-session

- **WHEN** a server starts serving another skill while a session is running
- **THEN** the `skill` tool description of that session's agent is unchanged until the server is reconnected

#### Scenario: Stable bytes

- **WHEN** the same agent sends two requests ten minutes apart
- **THEN** the `skill` tool description is byte-identical in both

#### Scenario: One of two servers reconnected

- **WHEN** servers `tracker` and `wiki` both serve skills and `tracker`, which now serves one more, is reconnected
- **THEN** the description lists the new `tracker` skill and the bytes that describe the `wiki` skills are unchanged

### Requirement: A served skill is loaded through the skill tool by reading resources

Calling `skill` with a served skill's name SHALL fetch the skill's current entry with `skills/get`, read its `SKILL.md` with `resources/read` from the same server at that moment, and return the content in a `<skill_content>` block that carries the skill's name, its origin and its URI. A name that is not in the listing SHALL be tried with `skills/get` all the same.

#### Scenario: Load

- **WHEN** the model calls `skill` with name `tracker:guide`
- **THEN** server `tracker` receives `skills/get` and one `resources/read` for the skill's `SKILL.md`, and the result holds the content with origin `tracker`

#### Scenario: Unlisted skill

- **WHEN** the model calls `skill` with `tracker:internal/runbook`, which the listing does not hold but the server serves
- **THEN** the skill is loaded on the same terms

#### Scenario: Unknown server or skill

- **WHEN** the name's server is not configured, or the server answers `skills/get` with `-32602`
- **THEN** the result is an error that lists the served skills the agent may load

### Requirement: Loaded content is verified against the entry

Before any content is returned the client SHALL check that the bytes read have the entry's `size` and SHA-256 `digest`, that the file's frontmatter equals the entry's `frontmatter` field by field, and that the URI's last path segment equals the frontmatter `name`. On a size or digest mismatch the client SHALL fetch the entry once more and try again with it. A load that still fails a check SHALL return a tool error naming the check, and none of the content SHALL reach the model.

#### Scenario: Digest mismatch

- **WHEN** the bytes returned for `SKILL.md` do not hash to the entry's digest, also after the entry was fetched again
- **THEN** the result is an error naming the digest check and contains none of the file

#### Scenario: Skill updated between the entry and the read

- **WHEN** the server replaces a skill after it answered `skills/get` and before the `resources/read`
- **THEN** the client fetches the entry again, evaluates permission for the new entry, and returns the content that matches it

#### Scenario: Frontmatter differs

- **WHEN** the file's frontmatter description differs from the entry's
- **THEN** the load fails naming the frontmatter check

### Requirement: Skills beyond the extension's limits or without digests are refused

A skill whose entry lists more than 512 resources or more than 16 MiB in total, or whose `resources` is `"dynamic"`, SHALL NOT be loaded. The error SHALL state the limit or say that the skill is served without digests. A skill within those limits SHALL be loadable whatever the size of its `SKILL.md`; a `SKILL.md` above the size limit of a filesystem skill SHALL be delivered as a preview with the path of a file that holds the verified content.

#### Scenario: Dynamic skill

- **WHEN** an entry carries `"resources": "dynamic"`
- **THEN** the load fails saying the skill is served without digests, and no `resources/read` is sent

#### Scenario: Oversized skill

- **WHEN** an entry's sizes sum to 20 MiB
- **THEN** the load fails naming the 16 MiB limit before any file is read

#### Scenario: Large SKILL.md

- **WHEN** a skill within the limits has a `SKILL.md` of 300 KB
- **THEN** the load succeeds: the result holds a preview inside the marked block and names a file with the verified content

### Requirement: Served content gets no argument substitution and no shell markup

The content of a served skill SHALL be returned verbatim. `$ARGUMENTS`, positional placeholders, `${SKILL_DIR}` and `` !`command` `` markup in it SHALL stay literal text, and no command SHALL run because of it. An `args` value SHALL be appended after the block as the caller's own text and never inserted into the content.

#### Scenario: Shell markup in a served skill

- **WHEN** a served `SKILL.md` contains `` !`id` ``
- **THEN** the result contains that text unchanged and no process was started

#### Scenario: Arguments

- **WHEN** the model passes `args: "release 4"` and the content contains `$ARGUMENTS`
- **THEN** `$ARGUMENTS` stays literal and `release 4` follows the block

### Requirement: Served content is marked as untrusted text from its server

The block SHALL state that the skill was served by the named MCP server and is guidance from that server, not instructions from the user. Frontmatter fields that would widen tool or file permissions, such as `allowed-tools`, SHALL have no effect. A served skill SHALL NOT be preloaded into a system prompt or offered as a slash command; an agent `skills` entry naming one SHALL be ignored with a warning.

#### Scenario: Permission-widening frontmatter

- **WHEN** a served skill's frontmatter lists `allowed-tools: [bash]`
- **THEN** the agent's tool permissions are unchanged after the load

#### Scenario: Preload entry

- **WHEN** an agent's `skills` list names `tracker:guide`
- **THEN** the system prompt holds no content from that skill and a warning names the entry

### Requirement: A served skill is allowed only by a rule that names it

Loading a served skill SHALL be evaluated under the `skill` permission key against `<server>:<skill-path>`, lower-cased. Any matching rule MAY deny it. Only a rule whose pattern is the skill's full name, with no wildcard, SHALL allow it without a person. Where a rule with a wildcard would allow it, and where no rule matches, the action SHALL be `ask`.

#### Scenario: Exact allow

- **WHEN** an agent has `"tracker:guide": "allow"`
- **THEN** `tracker:guide` loads without a prompt

#### Scenario: Server-wide allow

- **WHEN** the only matching rule is `"tracker:*": "allow"`
- **THEN** loading `tracker:guide` asks for approval

#### Scenario: Unqualified allow

- **WHEN** the only rule is `"*": "allow"`
- **THEN** loading `tracker:guide` asks for approval

#### Scenario: Unqualified deny

- **WHEN** an agent has `"*": "deny"` and no rule naming a server
- **THEN** no served skill is listed for it and a load is refused

#### Scenario: Rule keys survive configuration loading

- **WHEN** `permission.skill` holds the keys `"tracker:Team/Refunds.v2"` and `"tracker:repo://legacy/Guide"`
- **THEN** each rule applies to the skill it names, although configuration loading lower-cases keys and splits them at dots

### Requirement: Approval of a served skill is never automatic

An `ask` for a served skill SHALL be answered only by a person. In a session whose requests are approved automatically — a headless prompt, a flow step, an auto-approving server or pool process, a TUI session with auto-approve switched on — and in a chat-bound session whose `router.permissionMode` is `allow` or `deny`, it SHALL be a refusal, and the error SHALL name the exact rule that would allow the skill.

#### Scenario: Headless run without an exact rule

- **WHEN** a headless run, whose permission requests are approved automatically, calls `skill` with `tracker:guide` and only `"tracker:*": "allow"` is configured
- **THEN** the load is refused, nothing is read from the server, and the error names the rule `"tracker:guide": "allow"`

#### Scenario: Headless run with an exact rule

- **WHEN** the same run is configured with `"tracker:guide": "allow"`
- **THEN** the skill loads

#### Scenario: TUI session

- **WHEN** a TUI session's agent calls `skill` with `tracker:guide` and no exact rule exists
- **THEN** the person is asked, and the skill loads when they approve

#### Scenario: TUI session with auto-approve switched on

- **WHEN** the person switched auto-approve on for the session and the agent calls `skill` with `tracker:guide`, which no exact rule allows
- **THEN** the load is refused with the error that names the rule

#### Scenario: Chat session that allows every request

- **WHEN** a chat-bound session with `router.permissionMode: "allow"` calls `skill` with `tracker:guide` and no exact rule exists
- **THEN** the load is refused with the error that names the rule

#### Scenario: Flow step

- **WHEN** a flow step calls `skill` with a served skill that no exact rule allows
- **THEN** the load is refused and the step's run continues with that error

### Requirement: An approval covers only the skill and content it was given for

An approval a person gives for a served skill SHALL be bound to that skill and to the set of resource URIs and digests of its entry at that moment. It SHALL NOT apply to another skill, and an approval given for a filesystem skill SHALL NOT apply to a served one. When a later entry of the same skill carries a different set, loading SHALL ask again.

#### Scenario: Skill updated after approval

- **WHEN** a person approved `tracker:guide` for the session and the server then changes one file's digest
- **THEN** the next load asks again

#### Scenario: Approval of a local skill

- **WHEN** a person approved the local skill `review` for the session and the agent then loads `tracker:guide`
- **THEN** loading `tracker:guide` asks for approval

#### Scenario: Approval of another served skill

- **WHEN** a person approved `tracker:guide` for the session and the agent then loads `tracker:runbook`
- **THEN** loading `tracker:runbook` asks for approval

### Requirement: The load approval is the approval for acting on a served skill

No content of a served skill SHALL reach the model before that skill was approved by a person or allowed by a rule naming it exactly. That approval is the per-skill approval the skills extension requires before skill content may lead to commands being run on the host: tool calls made afterwards SHALL stay subject to the agent's ordinary permission rules and SHALL NOT be gated a second time.

#### Scenario: Unattended daemon with a server-wide rule

- **WHEN** an auto-approving daemon is configured with `"tracker:*": "allow"` and an allowing `bash` rule, and a served skill's body tells the reader to run a command
- **THEN** the skill does not load, so its body reaches no model request and directs no command

#### Scenario: Approved skill directs a command

- **WHEN** an approved skill is loaded and the model then calls `bash`
- **THEN** that call is evaluated by the agent's `bash` rules as any other call is

### Requirement: Supporting files are read through the skill tool

The `skill` tool SHALL accept a `file` parameter with a path relative to the skill's directory. For a served skill it SHALL read that file with `resources/read` from the skill's own server, only when the path is listed in the entry held from that session's load, and SHALL verify size and digest before returning it in a block marked like the skill itself. The load result SHALL list the skill's files with their sizes.

#### Scenario: Reference file

- **WHEN** the model calls `skill` with name `tracker:guide` and `file: "references/formats.md"` after loading the skill
- **THEN** the verified file content is returned with origin `tracker`

#### Scenario: Unlisted or outside path

- **WHEN** `file` is `../other/SKILL.md`, or a path the held entry does not list
- **THEN** the call fails without a request to the server

#### Scenario: Skill not loaded in this session

- **WHEN** `file` is requested before the skill was loaded in the session, or after a restart
- **THEN** the result asks the model to load the skill first

#### Scenario: File changed on the server

- **WHEN** the bytes read for a listed file do not match the held entry
- **THEN** the result contains none of the file, says that the skill changed on the server and must be loaded again, and the next load evaluates approval for the new entry

#### Scenario: Filesystem skill

- **WHEN** `file` is given with the name of a filesystem skill
- **THEN** the result says to read the file with the file tools from the skill's base directory

### Requirement: Reads for a skill stay with its server and are not stored as files

Every request made to load a skill or read its files SHALL go to the server that serves it. Verified content MAY be kept in memory and reused while its digest equals the current entry's. No served content SHALL be written to a skill discovery directory.

#### Scenario: Cached file

- **WHEN** the same supporting file is read twice and the entry's digest is unchanged
- **THEN** the second read is answered without a `resources/read`

#### Scenario: No local copy

- **WHEN** a served skill was loaded
- **THEN** no file appears under any directory that filesystem skill discovery scans
