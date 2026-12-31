# Spec Delta

## Purpose

Makes an MCP server that declares the `io.modelcontextprotocol/skills` extension a source of skills next to the filesystem: its skills are listed with their origin, loaded and verified through the existing `skill` tool, treated as untrusted text from that server, and loaded under the permission rules of any skill, with a person's approval bound to the content it was given for.

## ADDED Requirements

### Requirement: A server with the skills extension is a skill source

When the skills extension is in use with a server, tool discovery SHALL also call `skills/list`, following its pagination for at most 20 pages and 1000 entries, and keep the valid entries with the tool catalog. An entry that is invalid under the extension's rules SHALL be left out, and the server's status SHALL report each dropped entry with its URI and the reason. Discovery SHALL read the listing only: no `SKILL.md` and no supporting file is fetched before a skill is loaded or a file is read.

#### Scenario: Listing fetched with the tools

- **WHEN** discovery of a server that advertises the skills extension completes
- **THEN** the server received `skills/list` and no `resources/read`

#### Scenario: Invalid entry

- **WHEN** a listing entry has no `resources` member
- **THEN** that skill is not listed and the server's status reports one dropped entry, with its URI and the reason

#### Scenario: Pre-2026 server

- **WHEN** a server that speaks only the handshake lists the skills extension in its capabilities and skills are not switched off
- **THEN** discovery sends it `skills/list` and its skills are listed

### Requirement: A failed skill listing leaves the server's tools in place

A `skills/list` that fails — a JSON-RPC error answer, whatever the HTTP status, a result that cannot be read, or no answer within the discovery's bound — SHALL NOT fail the discovery: the server's tools SHALL stay available and its status `connected`. The status SHALL report `skills` as `listing failed` with the error's code and message, and no skill of that server SHALL be listed until a later discovery reads the listing. A skill named in a call SHALL still be tried with `skills/get`.

#### Scenario: Listing refused

- **WHEN** a server that advertises the skills extension lists its tools and answers `skills/list` with HTTP 200 and the JSON-RPC error `-32024`
- **THEN** the server's tools are available and its status is `connected`, the status reports `skills` as `listing failed` with that code and the server's message, and the `skill` tool lists no skill of that server

#### Scenario: Skill named after a refused listing

- **WHEN** the `skills/list` of server `tracker` was answered with an error and the model calls `skill` with `tracker:guide`, which the server serves
- **THEN** the server receives `skills/get` for it and the skill is loaded on the terms of any served skill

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

#### Scenario: Server whose tools the agent's policy disables

- **WHEN** the server `tracker` serves `tracker:guide`, one agent's `tools` map holds the rule `"tracker*": false` and enables no tool of that server by name, and another agent's map holds the same rule next to `"tracker_send": true`
- **THEN** `tracker:guide` is not listed for the first agent and is listed for the second, whether or not the server lists `send` to the process yet

#### Scenario: Listing budget

- **WHEN** `maxListingChars` cannot hold every entry
- **THEN** served skills are dropped before filesystem skills, and the omission is disclosed as today

#### Scenario: Listing scope

- **WHEN** a flow run's listing scope applies
- **THEN** `tracker:guide` appears in the names-only element and can still be loaded

### Requirement: The served listing does not change between requests

The served entries of a `skill` tool description SHALL be fixed when the toolset that holds the tool is resolved, and SHALL change for a session only when its toolset is rebuilt after a server reconnect, a tool-policy change or a configuration change. Rebuilding one server's part SHALL change only that server's entries. For unchanged servers the description SHALL be byte-identical across requests and across agents built from the same catalog.

#### Scenario: Server changes its listing mid-session

**Background for all scenarios in this requirement**

A changed tool list of a server (see `mcp-tool-catalog`) SHALL bind that server's entries anew only in the toolset of the sessions that start afterwards. A session that was open SHALL keep its description.

**Example**

- **WHEN** a server starts serving another skill while a session is running, and its tool list stays the same
- **THEN** the `skill` tool description of that session is unchanged until the server is reconnected

#### Scenario: Tool list and skill listing change together

- **WHEN** a server starts to list another tool and to serve another skill, the list is fetched again, and one session was open before the fetch and another starts after it
- **THEN** the `skill` tool description of the session that was open is byte-identical to the one of its last request, and the description of the new session lists the new skill

#### Scenario: Stable bytes

- **WHEN** the same session sends two requests ten minutes apart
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
- **THEN** the client fetches the entry again and returns the content that matches it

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

### Requirement: A served skill loads under the ordinary skill permission rules

Loading a served skill SHALL be evaluated under the `skill` permission key against `<server>:<skill-path>`, lower-cased, by the rules that apply to every skill: `allow` loads it, `deny` refuses it and keeps it out of the listing, and any other outcome asks through the permission service, as for a filesystem skill. Rules with wildcards SHALL count. Where a session's permission requests are approved automatically, the load SHALL be approved in the same way.

#### Scenario: Rule that names the skill

- **WHEN** an agent has `"tracker:guide": "allow"`
- **THEN** `tracker:guide` loads without a prompt

#### Scenario: Content changed under a rule that allows

- **WHEN** an agent has `"tracker:guide": "allow"` and the server changes the skill's content
- **THEN** the changed content loads without a request to any person

#### Scenario: Server-wide allow

- **WHEN** the only matching rule is `"tracker:*": "allow"`
- **THEN** `tracker:guide` loads without a prompt

#### Scenario: Unqualified allow

- **WHEN** the only rule is `"*": "allow"`
- **THEN** `tracker:guide` and the filesystem skills load without a prompt

#### Scenario: No rule, attended session

- **WHEN** a TUI session's agent calls `skill` with `tracker:guide` and no rule matches
- **THEN** the person is asked, and the skill loads when they approve

#### Scenario: No rule, session that approves automatically

- **WHEN** a headless run or a flow step calls `skill` with `tracker:guide` and no rule matches
- **THEN** the skill loads, as a filesystem skill without a rule does in that run

#### Scenario: Chat session that allows every request

- **WHEN** a chat-bound session with `router.permissionMode: "allow"` calls `skill` with `tracker:guide` and no rule matches
- **THEN** the skill loads

#### Scenario: Server-wide deny

- **WHEN** an agent has `"tracker:*": "deny"`
- **THEN** no skill of `tracker` is listed for it, a load of one is refused, and its filesystem skills are unaffected

#### Scenario: Unqualified deny

- **WHEN** an agent has `"*": "deny"` and no other rule
- **THEN** no served skill is listed for it and a load is refused

#### Scenario: Rule keys survive configuration loading

- **WHEN** `permission.skill` holds the keys `"tracker:Team/Refunds.v2"` and `"tracker:repo://legacy/Guide"`
- **THEN** each rule applies to the skill it names, although configuration loading lower-cases keys and splits them at dots

### Requirement: A person's approval of a served skill covers the content it was given for

When a person approves the load of a served skill, the approval SHALL cover that server, that skill and the content its entry described: a digest over the size and digest of every file the entry lists. An approval for the session SHALL spare a second request while that digest is unchanged, and SHALL NOT cover other content under the same name, another served skill or a filesystem skill. The request SHALL name the server, the skill and the digest.

#### Scenario: Unchanged content

- **WHEN** a person approved `tracker:guide` for the session and the agent loads it again while the server serves the same files
- **THEN** it loads without a second request

#### Scenario: Content changed on the server

- **WHEN** a person approved `tracker:guide` for the session and the server then serves another `SKILL.md` under that name
- **THEN** the next load asks the person again, the request names a digest that differs from the approved one, and nothing of the new content is returned before they approve

#### Scenario: Supporting file changed

- **WHEN** only a supporting file of an approved skill changed on the server
- **THEN** the next load of the skill asks the person again

#### Scenario: Another skill of the same server

- **WHEN** a person approved `tracker:guide` for the session and the agent loads `tracker:runbook`
- **THEN** the person is asked about `tracker:runbook`

#### Scenario: Approval of filesystem skills

- **WHEN** a person approved the load of a filesystem skill for the session and the agent then loads `tracker:guide`
- **THEN** the person is asked about `tracker:guide`

#### Scenario: Approved once

- **WHEN** a person approved one load of `tracker:guide` without approving it for the session
- **THEN** the next load of it asks again

#### Scenario: What the request shows

- **WHEN** a person is asked about `tracker:guide`
- **THEN** the request names the server `tracker`, the skill, the first characters of the digest and the number and total size of the skill's files

#### Scenario: Denied by the person

- **WHEN** the person denies the request
- **THEN** the load fails and the server received no `resources/read` for the skill

#### Scenario: Skill replaced between the approval and the read

- **WHEN** a person approved a load and the entry fetched again after a size or digest mismatch describes other content
- **THEN** the person is asked about that content before any of it is returned

#### Scenario: Supporting file of an approved skill

- **WHEN** a session loaded an approved skill and then reads one of its files with `file`
- **THEN** the file is returned without a further request

### Requirement: Served skills can be switched off

The skills of a server SHALL be neither listed nor loadable when its entry sets `extensions.skills.enabled` to `false`, or when `mcp.extensions.skills` is `false` and the entry does not set `enabled` to `true`. With neither set, a server that advertises the skills extension SHALL be a skill source. No other setting SHALL be needed to use or to refuse a server's skills than these switches and the `skill` permission rules.

#### Scenario: Default

- **WHEN** a server advertises the skills extension and neither switch is set
- **THEN** its skills are listed for the agents that may load them

#### Scenario: Switched off for one server

- **WHEN** an entry sets `extensions.skills.enabled: false`
- **THEN** no `skills/list` is sent to that server and a `skill` call naming one of its skills is refused

#### Scenario: Switched off for all servers

- **WHEN** the configuration sets `mcp.extensions.skills: false` and one entry sets `extensions.skills.enabled: true`
- **THEN** only that entry's server is a skill source

### Requirement: Loading a served skill grants nothing

A served skill SHALL give no permission by being loaded. The host SHALL run nothing because of its content, and every tool call the model makes after reading it SHALL be evaluated by the agent's ordinary permission rules, as any other call is. An approval of a served skill SHALL be an approval to load it and of nothing else.

#### Scenario: Skill directs a command

- **WHEN** a served skill's body tells the reader to run a command and the model then calls `bash`
- **THEN** that call is evaluated by the agent's `bash` rules as any other call is

#### Scenario: Command the agent may not run

- **WHEN** the agent's rules deny that command
- **THEN** the call is denied although the skill was loaded

#### Scenario: Approved skill names a tool

- **WHEN** a person approved the load of a served skill for the session, and the skill tells the reader to call a tool whose permission is `ask`
- **THEN** the person is asked about that call as about any other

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
- **THEN** the result contains none of the file and says that the skill changed on the server and must be loaded again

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
