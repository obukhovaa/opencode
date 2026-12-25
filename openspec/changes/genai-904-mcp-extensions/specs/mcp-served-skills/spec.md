# Spec Delta

## Purpose

Makes an MCP server that declares the `io.modelcontextprotocol/skills` extension a source of skills next to the filesystem: its skills are listed with their origin, loaded and verified through the existing `skill` tool, treated as untrusted text from that server, and governed by the skill permission rules.

## ADDED Requirements

### Requirement: A server with the skills extension is a skill source

When the skills extension is in use with a server, tool discovery SHALL also call `skills/list`, following its pagination, and keep the valid entries with the tool catalog. An entry that is invalid under the extension's rules SHALL be left out and reported. Discovery SHALL read the listing only: no `SKILL.md` and no supporting file is fetched before a skill is loaded or a file is read.

#### Scenario: Listing fetched with the tools

- **WHEN** discovery of a server with skills enabled and advertised completes
- **THEN** the server received `skills/list` and no `resources/read`

#### Scenario: Invalid entry

- **WHEN** a listing entry has no `resources` member
- **THEN** that skill is not listed and the server's status reports one dropped entry

### Requirement: A served skill is named by its server and path

A served skill SHALL be addressed as `<server>:<skill-path>`, where `<server>` is the server's configured name and `<skill-path>` is the path of its `skill://` URI without `/SKILL.md`. A skill with another URI scheme SHALL be addressed as `<server>:<uri>`. A served skill SHALL never replace or hide a filesystem skill or a skill of another server.

#### Scenario: Same name as a local skill

- **WHEN** a local skill `review` exists and server `tracker` serves `skill://review/SKILL.md`
- **THEN** the listing holds `review` and `tracker:review`, and `skill` with name `review` loads the local one

#### Scenario: Nested path

- **WHEN** a server serves `skill://team/billing/refunds/SKILL.md`
- **THEN** it is addressed as `<server>:team/billing/refunds`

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

The served entries of an agent's `skill` tool description SHALL be fixed when that agent's toolset is resolved, and SHALL change only when the toolset is rebuilt after a server reconnect, a tool-policy change or a configuration change. For unchanged servers the description SHALL be byte-identical across requests and across agents built from the same catalog.

#### Scenario: Server changes its listing mid-session

- **WHEN** a server starts serving another skill while a session is running
- **THEN** the `skill` tool description of that session's agent is unchanged until the server is reconnected

#### Scenario: Stable bytes

- **WHEN** the same agent sends two requests ten minutes apart
- **THEN** the `skill` tool description is byte-identical in both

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

Before any content is returned the client SHALL check that the bytes read have the entry's `size` and SHA-256 `digest`, that the file's frontmatter equals the entry's `frontmatter` field by field, and that the URI's last path segment equals the frontmatter `name`. On any mismatch the load SHALL fail with a tool error naming the failed check, and none of the content SHALL reach the model.

#### Scenario: Digest mismatch

- **WHEN** the bytes returned for `SKILL.md` do not hash to the entry's digest
- **THEN** the result is an error naming the digest check and contains none of the file

#### Scenario: Frontmatter differs

- **WHEN** the file's frontmatter description differs from the entry's
- **THEN** the load fails naming the frontmatter check

### Requirement: Skills beyond the extension's limits or without digests are refused

A skill whose entry lists more than 512 resources or more than 16 MiB in total, whose `SKILL.md` exceeds the size limit of a filesystem skill, or whose `resources` is `"dynamic"` SHALL NOT be loaded. The error SHALL state the limit or say that the skill is served without digests.

#### Scenario: Dynamic skill

- **WHEN** an entry carries `"resources": "dynamic"`
- **THEN** the load fails saying the skill is served without digests, and no `resources/read` is sent

#### Scenario: Oversized skill

- **WHEN** an entry's sizes sum to 20 MiB
- **THEN** the load fails naming the 16 MiB limit before any file is read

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

### Requirement: Skill permission rules can name a server

Loading a served skill SHALL be evaluated under the `skill` permission key against `<server>:<skill-path>`. A rule whose pattern contains the `:` separator SHALL apply as written. A rule whose pattern does not SHALL be able to deny a served skill, but where it would allow one the action SHALL be `ask`. With no matching rule the action SHALL be `ask`.

#### Scenario: Server-qualified allow

- **WHEN** an agent has `"tracker:*": "allow"`
- **THEN** `tracker:guide` loads without a prompt

#### Scenario: Unqualified allow

- **WHEN** the only rule is `"*": "allow"`
- **THEN** loading `tracker:guide` asks for approval

#### Scenario: Unqualified deny

- **WHEN** an agent has `"*": "deny"` and no rule naming a server
- **THEN** no served skill is listed for it and a load is refused

### Requirement: An approval covers only the content it was given for

An approval a person gives for a served skill SHALL be bound to the set of resource URIs and digests of the entry at that moment. When a later entry of the same skill carries a different set, the earlier approval SHALL NOT apply and loading SHALL ask again.

#### Scenario: Skill updated after approval

- **WHEN** a person approved `tracker:guide` for the session and the server then changes one file's digest
- **THEN** the next load asks again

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
