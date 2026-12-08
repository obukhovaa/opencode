## Why

Providers may reuse short tool-call IDs across runs sharing the session database. A fresh task must create an independent child session even when another caller already used the same provider ID.

## What Changes

Allocate a durable child handle independently of the provider correlation ID and associate it with the originating call for TUI rendering.

## Capabilities

### Modified Capabilities

- `background-tasks` specifies identity across fresh launches and explicit resumes.

## Impact

Synchronous and asynchronous task creation, stored assistant call parts and TUI child history. Existing rows need no migration.
