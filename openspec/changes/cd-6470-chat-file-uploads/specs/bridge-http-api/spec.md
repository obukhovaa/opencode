## ADDED Requirements

### Requirement: Each `/router/*` route SHALL enforce its own body limit and answer 413 past it

`POST /router/inbound` SHALL accept a JSON body of up to 40 MiB. Every other `/router/*` route SHALL
keep a body limit of 1 MiB. A body larger than its route's limit SHALL be refused with 413 and a
JSON body carrying `bodyTooLarge: true` and `limitBytes`, and nothing SHALL be enqueued or changed.
The route SHALL NOT parse a truncated body.

#### Scenario: A brand book PDF within the external cap
- **WHEN** the orchestrator forwards an inbound whose body is 30 MiB, carrying text and one
  `application/pdf` attachment
- **THEN** the response is 202 and the attachment reaches the session with every byte intact

#### Scenario: A body over the inbound limit
- **WHEN** an inbound body is larger than 40 MiB
- **THEN** the response is 413 with `bodyTooLarge: true` and `limitBytes: 41943040`
- **AND** nothing is enqueued

#### Scenario: Other routes keep their limit
- **WHEN** a 2 MiB body is posted to `POST /router/send`
- **THEN** the response is 413 and no message is sent

#### Scenario: Mediated chat-platform uploads use the same route
- **WHEN** the orchestrator forwards a chat-platform message with a 5 MB file to
  `POST /router/inbound`
- **THEN** the inbound limit applies to it exactly as to an external chat message

### Requirement: The inbound route SHALL bound the bodies it reads at once

`POST /router/inbound` SHALL require a body-read slot unless it has a valid, known `Content-Length` of at most 1 MiB. At most 4 such bodies SHALL be read and decoded at once; a further one SHALL receive 429, `Retry-After: 1` and the existing saturation body before reading. Unknown-length and chunked bodies SHALL require a slot even if small. Only the valid, known small-length case SHALL be exempt from this bound.

#### Scenario: Too many large bodies at once
- **GIVEN** 4 inbounds with 30 MiB bodies are being read
- **WHEN** a fifth inbound with a 30 MiB body is posted
- **THEN** the response is 429 with `Retry-After: 1` and `dispatcherSaturated: true`, and its body is not read

#### Scenario: Small inbound during large reads
- **GIVEN** 4 inbounds with 30 MiB bodies are being read
- **WHEN** a text-only inbound with a valid `Content-Length: 2048` and a 2 KiB body is posted
- **THEN** it is not refused by this bound

#### Scenario: Unknown-length small inbound during large reads
- **GIVEN** all 4 body-read slots are occupied
- **WHEN** an unknown-length chunked inbound whose body would be 2 KiB is posted without `Content-Length`
- **THEN** it receives 429 with `Retry-After: 1` and `dispatcherSaturated: true` before its body is read
- **AND** its eventual small size does not exempt it from the bound

### Requirement: The inbound route SHALL bound the attachment bytes it holds

The route SHALL keep a process-wide count of the decoded attachment bytes of accepted inbounds still held in memory, wherever they wait, and SHALL refuse an inbound whose attachments would take the count past 128 MiB with 429, `Retry-After: 1` and the existing saturation body, without enqueueing it. An inbound without attachments SHALL NOT be refused by this bound.

#### Scenario: Bytes count until they are stored, delivered or dropped
- **WHEN** an inbound's attachments wait in the inbound queue, a session's dispatcher overflow, an interactive inbox or the steering path
- **THEN** their decoded bytes count against the budget until they are persisted to the session or the steering store, delivered to the agent, or dropped, and are released exactly once

#### Scenario: Budget exhausted
- **GIVEN** accepted inbounds holding 120 MiB of attachments are waiting to be routed
- **WHEN** an inbound with a 20 MiB attachment is posted
- **THEN** the response is 429 with `Retry-After: 1` and `dispatcherSaturated: true`

#### Scenario: Bytes still in an inbox count
- **GIVEN** inbounds holding 120 MiB of attachments were routed to interactive inboxes and are not yet drained
- **WHEN** an inbound with a 20 MiB attachment is posted
- **THEN** the response is 429

#### Scenario: Budget released once the bytes are stored
- **WHEN** the waiting attachments have been stored in their sessions' messages, or their inbox items were evicted
- **THEN** the same inbound posted again is accepted with 202

### Requirement: Stopping a turn SHALL release discarded attachment reservations

When `stop_turn` discards dispatcher entries or items returned by `inbox.Box.Drop`, it SHALL release each discarded item's attachment reservation exactly once, without waiting for session cleanup or acknowledging the item. An item already taken by a delivery drain SHALL remain that drain's responsibility. The session, binding, delivery hook and watch SHALL remain usable; new input SHALL reserve bytes normally. Repeated release or later cleanup SHALL NOT subtract a reservation twice.

#### Scenario: Stop frees the budget on a still-bound session
- **GIVEN** queued attachments in a session's dispatcher and interactive inbox together hold 128 MiB, with no other reservations
- **WHEN** `stop_turn` discards that queued input
- **THEN** each discarded item's release runs exactly once and the byte count returns to zero, without a delivery acknowledgement
- **AND** the session and its binding, delivery hook and watch are retained
- **WHEN** new messages carrying the same total byte volume arrive on that session within the other admission limits
- **THEN** they are accepted and their bytes are counted normally
- **AND** a repeated release of an old item does not reduce the new reservations

#### Scenario: Stop races with an inbox drain
- **GIVEN** a delivery drain has already taken one attachment item and another item remains queued
- **WHEN** `stop_turn` drops the queued item
- **THEN** the stop releases only the dropped item's reservation
- **AND** the drain releases its own item's reservation when it stores or drops the bytes, with no double release on later cleanup

### Requirement: Batch items SHALL carry the sole wire message identity

Each `messages` item SHALL carry its id in `id` and MAY carry attachments with text or without text. The engine SHALL apply the existing request caps to the entire batch. There SHALL be no top-level `messageId`, batch-level id or batch-level receipt. The example client's file input SHALL be a one-item batch. Id-less non-batch input SHALL retain its existing behavior.

#### Scenario: One-item file batch
- **WHEN** the chat client posts `messages: [{id: "m-1", text: "Prices", attachments: [CSV]}]`
- **THEN** the item is admitted under the existing caps with retry and delivery identity "m-1"

#### Scenario: Multiple items own their files
- **WHEN** a batch carries item "a" with a PNG and item "b" with a CSV
- **THEN** each item retains its own attachments and id, in item order, under the existing request caps

### Requirement: Full inbound receipts SHALL preserve existing retry identities

The inbound receipt set SHALL hold at most 256 entries for five minutes. Admission SHALL check existing keys first and atomically reserve capacity for a new key before enqueueing it. It SHALL NOT evict an unexpired receipt to admit another key. With no free entry, a new key SHALL receive 429, `Retry-After: 1` and `dispatcherSaturated: true`, without delivery. Existing keys SHALL keep their replay, conflict and later-question rules. Expiry or a failed route's receipt removal frees capacity.

#### Scenario: A full receipt set keeps the first retry
- **GIVEN** 256 distinct inbounds with attachments have been accepted within five minutes and all their receipts are live
- **WHEN** a 257th key arrives, followed by a retry of the first inbound with identical content
- **THEN** the new key gets 429 with `Retry-After: 1` and `dispatcherSaturated: true`, and is not enqueued
- **AND** the first key gets 202 and its files are delivered exactly once overall
- **AND** this holds both with message ids in free chat and without ids on steering, where the retry creates no second row id

#### Scenario: Capacity becomes free
- **GIVEN** all 256 inbound receipts are live and a new key was refused
- **WHEN** one receipt expires or is removed after a routing failure, and that new key is retried
- **THEN** it can reserve the freed entry and be delivered once

#### Scenario: Concurrent keys compete for the last receipt
- **GIVEN** 255 inbound receipts are live
- **WHEN** two distinct new keys arrive concurrently
- **THEN** one reserves the last entry and the other gets 429 without being enqueued
- **AND** none of the 255 live receipts is evicted

### Requirement: A file-bearing batch item SHALL be delivered once per message id

For a file-bearing batch item, another item from the same peer with the same id and the same content within 5 minutes SHALL be answered with 202 and not delivered again. Subject to admission, the same text and files under a new id SHALL be delivered. The same id with other text or files SHALL NOT be taken for a retry.

#### Scenario: Forward retry after a lost 202
- **WHEN** the orchestrator posts the same one-item batch with item id "m-7", text "Prices" and a CSV twice within a minute
- **THEN** both responses are 202 and the CSV reaches the session once

#### Scenario: Deliberate resend
- **WHEN** a person sends text "Prices" and a CSV with item id "m-7" and, a minute later, the same text and CSV with item id "m-8"
- **THEN** the session receives the CSV twice

#### Scenario: Same id, different file
- **WHEN** a batch item with id "m-7", text "Prices" and a CSV is followed within a minute by one with the same id and text and a different CSV
- **THEN** the second is not suppressed as a retry

### Requirement: An inbound with attachments and no message id SHALL keep a content-derived retry identity

For attachments without `messages[].id` or `questionRequestId`, the engine SHALL derive retry identity from peer, binding, text and ordered (MIME type, SHA-256) of files, never `clientMsgId`. A second inbound with that identity within 5 minutes SHALL be answered with 202 and not delivered again, unless it has text, the first answered a question, and a question asked since then is pending. A resend after that window SHALL be delivered subject to admission.

#### Scenario: Forward retry after a lost 202
- **WHEN** the orchestrator posts the same inbound without an id, with text "Prices" and a CSV twice within a minute
- **THEN** both responses are 202 and the CSV reaches the session once

#### Scenario: Same answer and file for two questions
- **WHEN** a person answers question Q1 with text "Yes" and a PNG, and within 5 minutes answers the later question Q2 with the same text and PNG
- **THEN** both are answered and Q2 does not stay pending

#### Scenario: Files-only retry after a newer question
- **GIVEN** an inbound without an id, with one PNG and no text, was accepted while question Q1 was pending, closed Q1 as unanswered, and its 202 was lost
- **WHEN** the agent then asks question Q2 and the orchestrator retries the same inbound within 5 minutes
- **THEN** the retry is answered with 202 and suppressed as a transport retry
- **AND** Q2 stays pending, neither answered nor closed as unanswered, and the PNG reaches the session once

#### Scenario: Text retry whose first delivery answered no question
- **GIVEN** an inbound without an id, with text "Prices" and a CSV, was accepted while no question was pending, and its 202 was lost
- **WHEN** the agent then asks question Q and the orchestrator retries the same inbound within 5 minutes
- **THEN** the retry is suppressed and Q stays pending

#### Scenario: Resend after a reset
- **WHEN** a person sends text "Prices" and a CSV, resets the conversation, and sends the same text and CSV within 5 minutes
- **THEN** the fresh session receives the CSV

#### Scenario: Resent after the window
- **GIVEN** steering with text "Prices" and a CSV, without an id, was delivered to a session flow's step more than 5 minutes ago and the run still holds its row
- **WHEN** the person sends the same text and CSV again
- **THEN** the step receives the CSV again

#### Scenario: Retry after a restart without an id
- **GIVEN** an inbound without an id was committed as steering and the pod then restarted before the orchestrator saw the 202
- **WHEN** the orchestrator forwards it again
- **THEN** it is delivered again, because this identity lasts only as long as the process

### Requirement: Attachments SHALL be part of every duplicate and conflict check

Duplicate and conflict checks on stored steering, on request-bound reply receipts and on durable question answers SHALL include a digest of the attachments, so input with the same id and text but different attachments is a conflict and never a replay. A request-bound reply SHALL be deduplicated by its request id, never by its content.

#### Scenario: Same request-bound reply, different file
- **WHEN** a request-bound reply for request R with text "Here it is" and a PDF was settled, and a reply for R with the same text and a different PDF arrives
- **THEN** the second reply is refused with `reply_conflict`

### Requirement: A request-bound inbound reply SHALL meet its settled receipt before the live-request check

On `POST /router/inbound`, a reply naming a settled request SHALL be checked against its settled receipt before any live-request check, within the receipt's request and session scope and the conversation's existing authorization. The same text and attachments SHALL be a replay that delivers nothing again. Other text or attachments SHALL be refused as `reply_conflict` and SHALL NOT be delivered. A files-only reply that closes its request unanswered SHALL record a receipt too.

#### Scenario: Identical retry after settlement
- **GIVEN** an inbound reply for non-durable request R with text "Here it is" and a PDF settled R
- **WHEN** the orchestrator posts the same reply again within 5 minutes
- **THEN** it is a replay: no second answer is recorded and the PDF reaches the session once

#### Scenario: Changed attachment after settlement
- **GIVEN** the same reply settled R
- **WHEN** an inbound reply for R with text "Here it is" and a different PDF arrives within 5 minutes
- **THEN** it is refused with `reply_conflict` and the second PDF is not delivered

#### Scenario: Identical retry after a files-only closure
- **GIVEN** an inbound reply for R with one PNG and no text closed R as unanswered
- **WHEN** the same reply is posted again within 5 minutes
- **THEN** it is a replay and the PNG reaches the session once

#### Scenario: Changed attachment after a files-only closure
- **GIVEN** the same files-only reply closed R as unanswered
- **WHEN** an inbound reply for R with a different PNG and no text arrives within 5 minutes
- **THEN** it is refused with `reply_conflict` and the second PNG is not delivered

#### Scenario: A settled request never reaches a newer question
- **GIVEN** a reply settled R and the agent has since asked question Q2
- **WHEN** a reply for R arrives, identical or changed
- **THEN** Q2 stays pending, neither answered nor closed

#### Scenario: Receipt from another session
- **WHEN** a reply names R from a conversation whose session differs from the one R's receipt records
- **THEN** it is refused as `session_mismatch` and nothing is delivered

### Requirement: A request-bound inbound reply MAY carry attachments

An inbound that names `questionRequestId` SHALL carry text, attachments or both, and SHALL NOT carry
`messages`. An inbound that names `questionRequestId` and carries neither text nor attachments, or
carries `messages`, SHALL be refused with 400.

#### Scenario: Answer with a file
- **WHEN** an inbound names `questionRequestId` R and carries text "Here is our brand book" and one
  PDF attachment
- **THEN** the response is 202 and R is handled as the interactive-step-inbox capability defines for
  a reply with files

#### Scenario: Request-bound batch refused
- **WHEN** an inbound names `questionRequestId` and carries `messages`
- **THEN** the response is 400 and nothing is enqueued

## MODIFIED Requirements

### Requirement: POST /router/inbound SHALL accept a batch of messages with ids

`POST /router/inbound` SHALL accept a `messages` array of `{id, text?, attachments?}` items instead of top-level text or attachments. Each id SHALL be non-empty and each item SHALL have text, attachments, or both. Mixed batch/non-batch bodies and empty items SHALL receive 400. A batch SHALL enter one session in one step, without interleaving. Existing request caps SHALL cover all items together.

#### Scenario: Valid batch accepted
- **WHEN** an inbound with `messages: [{id: "a", text: "Make my discounts steeper"}, {id: "b", text: "except for Premium"}]` is posted for an owned interactive session
- **THEN** the response is 202 and both messages enter the session's inbox in order

#### Scenario: Mixed body rejected
- **WHEN** an inbound carries both `text` and `messages`
- **THEN** the response is 400 and nothing is enqueued

#### Scenario: Empty id rejected
- **WHEN** a `messages` entry has an empty `id`
- **THEN** the response is 400 and nothing is enqueued

#### Scenario: Files-only batch item accepted
- **WHEN** an item has id "a", a PDF attachment and no text
- **THEN** it is valid and enters the owning session with its file

#### Scenario: Empty item rejected
- **WHEN** an item has an id but neither text nor attachments
- **THEN** the response is 400 and nothing is enqueued
