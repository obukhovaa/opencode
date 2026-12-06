## MODIFIED Requirements

### Requirement: Optional InteractiveQuestionSender per-adapter capability

Each adapter MAY satisfy an optional `bridge.InteractiveQuestionSender` interface to render question-tool prompts using platform-native interactive UI. The interface is opt-in — adapters that do not satisfy it fall back to the bridge's numbered-options text rendering automatically. Adapters that DO satisfy it but fail at send time (missing scope, deprecated feature, network error) MUST return an error so the bridge's question router can retry with the text fallback for that peer.

The interface signature is:

```go
type InteractiveQuestionSender interface {
    SendInteractiveQuestion(ctx context.Context, peer PeerRef, prompt string, choices []QuestionChoice) (resolvedPeer string, err error)
}

type QuestionChoice struct {
    Label string
    Value string
    Custom bool
}
```

Click callbacks (Slack `block_actions`, Telegram `callback_query`) MUST be normalized into the same `bridge.Inbound` shape as text replies, with `Inbound.Text == QuestionChoice.Value` for the clicked button. This keeps the inbound reply parser path identical between interactive and text-fallback flows.

Per-adapter support status in v1:

- **Slack**: satisfies the interface via `chat.postMessage` + actions block (one button per choice).
- **Telegram**: satisfies the interface via `sendMessage` + `reply_markup.inline_keyboard` (one row per choice).
- **Mattermost** implements single-select buttons. The adapter SHALL use the trimmed `OPENCODE_BRIDGE_ACTION_URL_BASE`, falling back to the trimmed registrar URL when the override is blank. The registrar password signs the action token. Missing callback configuration or secret triggers the numbered-text fallback.

#### Scenario: Slack adapter implements InteractiveQuestionSender

- **WHEN** the bridge type-asserts a Slack adapter to `bridge.InteractiveQuestionSender`
- **THEN** the assertion succeeds; calling `SendInteractiveQuestion` produces a `chat.postMessage` with a single actions block whose buttons match the supplied choices in order

#### Scenario: Telegram adapter implements InteractiveQuestionSender

- **WHEN** the bridge type-asserts a Telegram adapter to `bridge.InteractiveQuestionSender`
- **THEN** the assertion succeeds; calling `SendInteractiveQuestion` produces a `sendMessage` with `reply_markup.inline_keyboard` populated with one row per choice; clicking a button delivers a `callback_query` that the adapter normalizes into a `bridge.Inbound` whose `Text` is the clicked choice's `Value`

#### Scenario: Public action base differs from the internal registrar

- **WHEN** both environment variables are set and a signed Mattermost button is rendered
- **THEN** the button uses the public action base and registration uses the registrar URL

#### Scenario: Single-setting deployment

- **WHEN** the public override is absent or blank
- **THEN** the adapter uses the registrar URL for its callback base and falls back to text if the effective URL or secret is missing
