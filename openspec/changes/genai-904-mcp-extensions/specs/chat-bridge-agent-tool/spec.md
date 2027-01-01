# Spec Delta

## ADDED Requirements

### Requirement: The tool description says what the tool reaches and what it does not

The `router_send` description SHALL call the place a message goes a chat destination, not a peer, in its opening sentence and in the heading of the bound list. It SHALL say that whoever watches that chat reads the message, that nothing replies to the tool and an answer, if any, arrives as a later chat message, and, in one sentence that names no server and no tool, that another agent is reached with the messaging tools of an MCP server that offers them. Parameter names SHALL stay as they are.

#### Scenario: Opening sentence

- **WHEN** the tool is registered in a process with one enabled chat identity
- **THEN** the description opens by saying that the tool sends a message to a chat destination, and uses the word "peer" only in the parameter name `peerId`

#### Scenario: Who reads the message

- **WHEN** an agent reads the description
- **THEN** it says that the message is read by whoever watches that chat, a person or a program

#### Scenario: Nothing replies to the tool

- **WHEN** an agent reads the description
- **THEN** it says that the tool's result reports only whether the chat platform took the message, and that an answer, if one comes, arrives as a later chat message

#### Scenario: Reaching another agent

- **WHEN** the tool is registered in a process with no MCP server, and in one with an MCP server that offers messaging tools
- **THEN** both descriptions hold the same sentence saying that another agent is reached with the messaging tools of an MCP server that offers them, not with this tool, and the sentence names no server and no tool

#### Scenario: Bound list

- **WHEN** the description lists three bound chat entries
- **THEN** the list is headed as currently bound chat destinations, and each entry keeps its channel, identity, id and provenance as before this change

#### Scenario: Parameters

- **WHEN** the tool's parameters are listed
- **THEN** they are `channel`, `identity`, `peerId`, `text`, `mention` and `files`, as before this change
