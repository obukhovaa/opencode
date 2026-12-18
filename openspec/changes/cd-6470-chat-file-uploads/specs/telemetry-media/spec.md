## Purpose

Defines how files that arrive in a user message are stored in Langfuse media and referenced from the trace and generation input, so a session in Langfuse shows exactly what the client uploaded.

## ADDED Requirements

### Requirement: Media upload SHALL be opt-in per agent

The engine SHALL upload attachments to Langfuse media only when all of these hold: Langfuse tracing is enabled with credentials, `telemetry.media.enabled` is true, the run's telemetry agent ID matches one of the `telemetry.media.agents` patterns (the same pattern matcher as `telemetry.generations`), and generation input capture is allowed for that agent. In every other case the engine SHALL make no media request and SHALL show the existing placeholder.

#### Scenario: Policy off
- **WHEN** `telemetry.media` is absent and a user message carries a PDF
- **THEN** no request is made to the Langfuse media API and the generation input shows `[binary attachment: application/pdf, <N> bytes]`

#### Scenario: Agent not matched
- **WHEN** `telemetry.media` is `{"enabled": true, "agents": ["scenario-runner"]}` and an agent with ID `coder` receives a PNG
- **THEN** no media request is made for that run

#### Scenario: Input capture off
- **WHEN** the agent matches `telemetry.media.agents` but `telemetry.generations.logInput` does not match it
- **THEN** no media request is made, because no input that could hold the token is exported

### Requirement: The media policy SHALL be checked for the current agent on every lookup and render

The engine SHALL check the policy for the current run's agent on every lookup of an already known media id and on every render, not only before an upload. An agent the policy does not allow SHALL always get the placeholder, even for bytes another agent uploaded.

#### Scenario: Another agent replays an uploaded file
- **GIVEN** `telemetry.media` allows `scenario-runner` only, and `scenario-runner` has uploaded `brand-book.pdf` in this process
- **WHEN** an agent with ID `coder`, whose generation input is captured, sends a model call that holds the same PDF bytes
- **THEN** the generation input of `coder`'s call shows `[binary attachment: application/pdf, <N> bytes]` and no media token
- **AND** no media request is made for that run

### Requirement: Each attachment SHALL be registered at most once while cached and its bytes uploaded at most once

When the policy allows it, the engine SHALL register each attachment of a new user message with the Langfuse media API (MIME type, byte length, SHA-256) and upload the bytes to the returned URL, unless the API reports the content as stored. While a (MIME type, SHA-256) key is in the bounded media cache, the engine SHALL NOT register it again and SHALL reuse its media id. After the key is evicted it MAY register it again. The same bytes with another MIME type SHALL be registered separately.

#### Scenario: Replay on a later turn
- **WHEN** the next turn's model call replays the session history with that PDF in it
- **THEN** the generation input holds the same media token and the PDF bytes are not uploaded again

#### Scenario: Same file sent twice
- **WHEN** a client sends the same PNG in two messages of one session
- **THEN** both references carry the same media id and the bytes are uploaded once

#### Scenario: Same bytes with a different type
- **WHEN** a session sends a file as `text/csv` and later sends the same bytes as `text/plain`
- **THEN** the engine registers the second attachment with the media API under `text/plain`
- **AND** the second reference is `@@@langfuseMedia:type=text/plain|id=<second mediaId>|source=bytes@@@`, not the first media id

#### Scenario: Registered again after eviction
- **GIVEN** an allowed session registered `brand-book.pdf`, and enough other files have since been registered in this process to evict its key from the bounded media cache
- **WHEN** a later turn replays the same PDF
- **THEN** the engine registers the PDF with the media API again, the API reports the content as stored, and the bytes are not uploaded a second time
- **AND** the generation input holds a media token for the PDF

#### Scenario: Two runs re-register an evicted file at once
- **GIVEN** the key of a PDF was evicted from the media cache
- **WHEN** two allowed runs replay that PDF and reach the ensure step before either finishes
- **THEN** one registration is made and both generation inputs hold the same media token

### Requirement: Concurrent runs SHALL share one registration of the same content

When several runs of one process need the same (MIME type, SHA-256) at the same time, the engine SHALL issue one registration and let the others wait for its result within the same upload timeout. When that registration fails or times out, every waiter SHALL show the placeholder, nothing SHALL be cached as a success, and a later turn that replays the file SHALL try again.

#### Scenario: Two runs hold the same file at once
- **GIVEN** two allowed runs in different sessions hold the same PDF and both miss the media cache
- **WHEN** both reach the ensure step before either finishes
- **THEN** one registration is made and both generation inputs hold the same media token

#### Scenario: The leading registration fails
- **GIVEN** two allowed runs wait on one registration of the same PDF
- **WHEN** that registration fails
- **THEN** both generation inputs show the placeholder, and the next turn that replays the PDF registers it again

### Requirement: A media token SHALL replace the placeholder in the trace and generation input

When an attachment has a media id, the engine SHALL reference it as `<file name>: @@@langfuseMedia:type=<mime>|id=<mediaId>|source=bytes@@@` in place of the placeholder, in the trace input of the turn that brought it and in the generation input of every model call that replays it. An attachment without a file name SHALL be named `attachment`.

#### Scenario: Brand book in the first turn
- **WHEN** a user message carries text "Our brand book" and a PDF named `brand-book.pdf`
- **THEN** the trace input holds "Our brand book" followed by `brand-book.pdf: @@@langfuseMedia:type=application/pdf|id=<mediaId>|source=bytes@@@`
- **AND** the generation input of that turn's model call holds the same token where the placeholder was

#### Scenario: Unnamed attachment
- **WHEN** an attachment without a file name is uploaded
- **THEN** its reference starts with `attachment: @@@langfuseMedia:`

### Requirement: An upload failure SHALL fall back to the placeholder and never fail the turn

When registering or uploading an attachment fails, is refused, or exceeds the upload timeout, the engine SHALL show the placeholder `[binary attachment: <mime>, <N> bytes]` for it, log a warning with allowlisted diagnostics only, never the bytes, file name or upstream error text, and continue the turn. The model call SHALL NOT wait longer than `telemetry.media.uploadTimeoutSeconds` (default 15) for uploads in total. A failed attachment SHALL be tried again on the next turn that replays it.

#### Scenario: Langfuse media storage not enabled
- **WHEN** the Langfuse media API answers an error for a PDF
- **THEN** the trace and generation input show the placeholder for it and the agent's reply is unaffected
- **AND** the warning holds the status, the reason code, `application/pdf` and the size, and neither the file name nor the API's error text

#### Scenario: Slow upload
- **WHEN** an upload has not finished after the upload timeout
- **THEN** the model call starts, the placeholder is shown for that attachment, and the turn completes normally

### Requirement: Media upload SHALL NOT change what the model receives

Uploading to Langfuse media and showing media tokens SHALL change only the exported telemetry. The line naming each attachment that the interactive-step-inbox capability defines is part of the model request whether the policy is on or off. The request sent to the model and the session history SHALL be the same whether the policy is on or off.

#### Scenario: Model request unchanged
- **WHEN** the same user message with a JPEG is run once with `telemetry.media` on and once with it off
- **THEN** the two model requests are equal
