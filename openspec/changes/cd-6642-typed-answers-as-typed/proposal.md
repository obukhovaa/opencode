## Why

On the `external` channel a client shows a question's choices as controls and lets the person type as well. The bridge changes what they type (CD-6642):

- A typed number is read as a position in a numbered list the person never saw, so "2" becomes the second choice.
- Text equal to a recent answer is dropped for 30 seconds as a repeated click, so a message the person typed never reaches the agent.

The agent should judge what a person writes. The client already names a click (`source: button`) and typed text (`source: message`), so the bridge can tell them apart without guessing.

## What Changes

- Typed text on the `external` channel answers a pending question exactly as typed.
- A typed number selects a choice there only when that peer was sent the numbered list.
- Only a repeated click is suppressed there. Typed text is neither suppressed nor remembered as an answered label.
- Clicks, input without a source and every other channel are unchanged.

## Capabilities

### Modified Capabilities

- `chat-bridge`: how reply text is parsed into an answer, and which input counts as a repeated click.

## Impact

- `internal/bridge/service`: `question_typed.go`, `question.go`, `session_flow_questions.go`.
- No wire or `Config` change, so `opencode-schema.json` is not regenerated.
