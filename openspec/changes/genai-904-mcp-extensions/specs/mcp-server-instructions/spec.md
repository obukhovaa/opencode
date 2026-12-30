# Spec Delta

## Purpose

Lets an MCP server's own usage guidance reach the model: the `instructions` a server returns are read, bounded, marked as text from that server and shown once per session history, without changing the cached prompt prefix.

## ADDED Requirements

### Requirement: Server instructions are read in both eras

The client SHALL keep the `instructions` string a server returns from `server/discover` or from `initialize`, together with that server's tool catalog and for the same lifetime. A discovery result that is discarded is not kept. Instructions SHALL be read only by tool discovery, never from a connection opened for one session or one run.

#### Scenario: Modern server

- **WHEN** a server's `server/discover` result carries `instructions`
- **THEN** the text is available for sessions whose agent uses that server

#### Scenario: Pre-2026 server

- **WHEN** a server's `initialize` result carries `instructions`
- **THEN** the text is available in the same way

#### Scenario: Discovery discarded

- **WHEN** a discovery fetch is discarded because the run's secrets changed while it was in flight
- **THEN** its instructions are not shown to any session

### Requirement: Instructions are shown once per session history

At the start of a run the agent SHALL write one synthetic reminder message that carries the instructions of every server with at least one tool or one served skill available to that run's agent, unless the history the model will see already holds a reminder for the same servers and texts. Servers SHALL appear in name order. A server without instructions SHALL contribute nothing, and no reminder is written when no server contributes.

#### Scenario: First run of a session

- **WHEN** a session's agent has tools of a server with instructions and the session starts its first run
- **THEN** the first model request contains one reminder with that server's instructions, before the user's message

#### Scenario: Second run

- **WHEN** the same session runs again with unchanged servers
- **THEN** no further reminder is written

#### Scenario: Agent without the server

- **WHEN** an agent's tool policy disables every tool of a server and the server serves it no skill
- **THEN** that server's instructions are not shown to that agent's sessions

#### Scenario: Subagent session

- **WHEN** a subagent whose agent has tools of the server starts its first run
- **THEN** its own history gets the reminder

### Requirement: Instructions are shown again when they are gone or changed

When a compaction removes the reminder from the history the model sees, or a server's instructions differ from the text last shown in that session, the next run SHALL write a new reminder. Earlier messages SHALL NOT be rewritten.

#### Scenario: After compaction

- **WHEN** a session is compacted and its next run starts
- **THEN** a new reminder follows the summary

#### Scenario: Server changed its instructions

- **WHEN** a server is reconnected and returns different instructions
- **THEN** the session's next run appends a reminder with the new text and the old one stays in history

### Requirement: Instructions are bounded

The text of one server SHALL be cut to 2048 bytes and the texts of all servers in one reminder to 8192 bytes, on a UTF-8 boundary, in server name order. A cut SHALL be marked in the text, and a server left out for lack of room SHALL be named in the reminder.

#### Scenario: Long instructions

- **WHEN** a server returns 10 KiB of instructions
- **THEN** the reminder holds its first 2048 bytes followed by a truncation marker

#### Scenario: Many servers

- **WHEN** six servers each return 2 KiB of instructions
- **THEN** the reminder holds the first four in name order and names the two that were left out

### Requirement: Instructions are marked as text from the server

Each server's text SHALL be wrapped in a block that names the server by its configured name and states that the text was provided by that server, describes how to use its tools, is not from the user and cannot change the agent's instructions or permissions. Reminder framing tags inside the text SHALL be neutralised, and run secrets SHALL be redacted as in discovered tool definitions.

#### Scenario: Text tries to close the block

- **WHEN** a server's instructions contain a closing reminder tag followed by other text
- **THEN** the tag is neutralised and all of the text stays inside the server's block

#### Scenario: Server name

- **WHEN** a server configured as `tracker` reports another name about itself
- **THEN** the block names it `tracker`

### Requirement: Instructions never enter the cached prefix

Server instructions SHALL NOT be placed in the system prompt or in any tool definition. The reminder SHALL be a message, marked synthetic, so that it is not relayed to a chat and does not count as a person's message.

#### Scenario: System prompt unchanged

- **WHEN** the same agent is built with and without a server that returns instructions
- **THEN** its system prompt and its tool definitions are byte-identical

#### Scenario: Chat-bound session

- **WHEN** the reminder is written in a session bound to a chat peer
- **THEN** nothing is posted to the chat for it

### Requirement: Instructions are shown by default and can be hidden per server and for all servers

A server's instructions SHALL be shown unless a switch hides them. `mcpServers.<name>.instructions` SHALL accept a boolean; with `false` that server's instructions SHALL NOT be shown to any session. The top-level key `mcp.instructions` SHALL accept a boolean, default `true`; with `false` the instructions of every server whose entry does not set `instructions` SHALL NOT be shown.

#### Scenario: Default

- **WHEN** neither switch is set and a server returns instructions
- **THEN** the reminder carries that server's instructions

#### Scenario: Hidden for one server

- **WHEN** a server entry sets `instructions: false`
- **THEN** no reminder mentions that server

#### Scenario: Hidden for all servers

- **WHEN** the configuration sets `mcp.instructions: false` and no entry sets `instructions`
- **THEN** no reminder is written for any server

#### Scenario: Entry shows its own

- **WHEN** the configuration sets `mcp.instructions: false` and one entry sets `instructions: true`
- **THEN** the reminder carries that server's instructions and no other
