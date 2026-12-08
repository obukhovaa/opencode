## Implementation and verification

- [x] Reserve independent child session IDs for streaming and accumulated tool calls.
- [x] Use the runtime handle on fresh launches and preserve existing explicit resumes.
- [x] Resolve live and saved TUI child messages and scope repeated provider IDs to their originating calls.
- [x] Cover repeated IDs across sessions, sync and async launches, legacy handles and UI result matching.
