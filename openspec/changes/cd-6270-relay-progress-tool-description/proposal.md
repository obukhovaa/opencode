## Why

The relay's `progress` frame names the tool in flight (`currentTool`) and nothing about what that call is doing. A consumer that renders its own chat UI can show "running c3_update_offer" but not "Pricing Monthly Digital". C3 (CD-6268) now requires a short `description` argument on its agent tools for exactly this, and Piano AI's chat in C3 wants to show it live while the call runs.

The bridge already decodes every tool call's input at the point it marks the call in flight. Taking that one argument from there is enough; no other part of the input needs to leave the session.

## What Changes

- `bridge.RunProgress` gains `CurrentToolDescription`: the `description` argument of the call `CurrentTool` names, flattened to one line, trimmed, and cut at 120 runes with `…` appended when longer (at most 121 runes). It is empty when that call has no string `description`, when nothing is in flight, and on a terminal state.
- Only that key is decoded from the call's input, and only a JSON string is used. No other argument is stored, logged or relayed.
- The key is read from a call to any tool, built-in or MCP. Not every tool uses `description` as a short label of the call (some take written content there), so the value is not guaranteed to be one; a consumer that shows it to end users filters by `currentTool`.
- The `external` adapter adds `currentToolDescription` to the `progress` object, present only when set. A frame for a call without a description is byte-identical to today's; this is the one exception to "every key always present".
- The rendered progress card (Slack, Telegram, Mattermost) is unchanged: it names the tool only.

## Capabilities

### Modified Capabilities

- `chat-bridge`: the structured run progress carries the in-flight call's description, and the relay progress frame carries it as the optional `currentToolDescription`.

## Impact

- `internal/bridge` (`RunProgress.CurrentToolDescription`), `internal/bridge/service/progress.go` (in-flight calls keep their description), `internal/bridge/service/dispatch.go` (`toolCallDescription`), `internal/bridge/external` (`currentToolDescription` on the `progress` frame).
- **Relay contract:** additive. A consumer that ignores unknown keys sees no change; one that wants the description reads `currentToolDescription` when present.
- No `Config` change, so `opencode-schema.json` is not regenerated.
