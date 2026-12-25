# Spec Delta

## ADDED Requirements

### Requirement: Text from MCP servers stays out of the system prompt

No text supplied by an MCP server — instructions, event payloads, task results, skill content — SHALL be placed in an assembled system prompt. Among builtin tool definitions only the `skill` tool's listing SHALL carry server-supplied text (names and descriptions of served skills), fixed with the agent's toolset. No builtin tool description SHALL be lengthened for the tasks or events extensions: their guidance travels in the acknowledgement and in each delivery.

#### Scenario: System prompt with and without MCP servers

- **WHEN** the system prompt of an agent is assembled with no MCP server and again with a server that returns instructions, events and skills
- **THEN** the two prompts are byte-identical

#### Scenario: Background-task guidance unchanged

- **WHEN** a server has the tasks extension in use
- **THEN** the background-tasks appendix and the `tasklist` and `taskstop` descriptions are byte-identical to those of an installation without it

#### Scenario: Skill tool without served skills

- **WHEN** no server serves skills
- **THEN** the `skill` tool's description lists the filesystem skills exactly as before this change, and its parameters differ only by the added `file` parameter
