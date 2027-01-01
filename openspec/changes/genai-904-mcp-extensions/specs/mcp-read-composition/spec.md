# Spec Delta

## ADDED Requirements

### Requirement: A composition child call never becomes a task

A child call made by `mcp_compose` SHALL NOT declare the tasks extension, so a server cannot answer it with a task. A child that is answered with `resultType: "task"` or `"input_required"` all the same SHALL fail its step explicitly, with no follow-up request, and later steps SHALL be skipped as for any failed child.

#### Scenario: Server with tasks enabled

- **WHEN** a composition plan reads a tool of a server whose tasks extension is in use
- **THEN** the child request's client capabilities list no extension and the child returns an ordinary result

#### Scenario: Task-shaped answer

- **WHEN** a server answers a child call with `resultType: "task"`
- **THEN** the step fails with an explicit error, no `tasks/get` is sent and no background task is registered
