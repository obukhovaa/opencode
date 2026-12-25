# Spec Delta

## ADDED Requirements

### Requirement: The cap applies to task results, event deliveries and skill files

The per-server cap `callToolMaxOutputBytes` SHALL apply, with the same spill file and head+tail preview, to the result of a tool call delivered through a remote task, to the content of one event delivery, and to a supporting file of a served skill returned by the `skill` tool. A served `SKILL.md` is bounded by the skill size limit instead and is never previewed.

#### Scenario: Task result over the cap

- **WHEN** a remote task completes with a 2 MiB text result on a server with the default cap
- **THEN** the report holds the header and head+tail preview, names the file with the full result, and is not marked as an error

#### Scenario: Event delivery over the cap

- **WHEN** one delivery's events serialise to more than the cap
- **THEN** the `mcp_event` result holds the preview and the file path, still inside the marked block

#### Scenario: Under the cap

- **WHEN** a task result or an event delivery is no larger than the cap
- **THEN** it is delivered whole and no file is written
