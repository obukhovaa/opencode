## 1. Structured progress

- [x] 1.1 `bridge.RunProgress.CurrentToolDescription`
- [x] 1.2 `runProgress` keeps each in-flight call's name and description; the state takes both from the call `CurrentTool` names, and neither on a terminal state
- [x] 1.3 `toolCallDescription` decodes only the `description` key, uses it only when it is a string, flattens, trims and caps it at 120 runes

## 2. External relay

- [x] 2.1 `currentToolDescription` on `relayProgress`, omitted when empty
- [x] 2.2 `Adapter.SendProgress` maps it

## 3. Tests

- [x] 3.1 `toolCallDescription`: present, absent, non-string, invalid JSON, blank, multiline, over the cap, other arguments do not leak
- [x] 3.2 `runProgress`: follows the latest call, falls back when it finishes, empty without a description, cleared on ok and error; card text unchanged
- [x] 3.3 Dispatcher: a ToolCall with a description and another argument reaches the relay with the description only
- [x] 3.4 Adapter: the key is present when set and absent when empty; the existing frame-shape test is unchanged
