# Chat Bridge

The chat bridge connects `opencode serve` to external chat platforms — Telegram, Slack, and Mattermost — so an agent can be driven from any of them and replies fan back through the same channels. The bridge runs **in-process** inside `opencode serve` (no separate router process), and HTTP routes are mounted under `/router/*` on the existing API port.

The bridge replaces the legacy out-of-process `opencode-router` Node service. Migration guide: [interoperability/openwork/DEPLOY.md → Cutover from the TS bridge](../interoperability/openwork/DEPLOY.md#cutover-from-the-ts-bridge).

## Quick Start

Add a `router` section to `.opencode.json`:

```json
{
  "router": {
    "questionMode": "interactive",
    "permissionMode": "allow",
    "toolUpdatesEnabled": true,
    "channels": {
      "telegram": {
        "enabled": true,
        "bots": [
          {
            "id": "default",
            "token": "<BOT_TOKEN>",
            "enabled": true,
            "access": "private",
            "pairingCodeHash": "<SHA256_HEX>"
          }
        ]
      },
      "slack": {
        "enabled": true,
        "apps": [
          {
            "id": "default",
            "botToken": "xoxb-...",
            "appToken": "xapp-...",
            "enabled": true
          }
        ]
      },
      "mattermost": {
        "enabled": true,
        "instances": [
          {
            "id": "local",
            "serverUrl": "https://mm.example.com",
            "accessToken": "<TOKEN>",
            "enabled": true
          }
        ]
      }
    }
  }
}
```

Start the server. The bridge boots automatically when `router` is present and at least one channel has an enabled identity. The startup banner shows per-adapter status:

```
opencode serve --hostname 127.0.0.1 --port 3456

  ⌬ OpenCode HTTP Server
  ──────────────────────
  Listening:  http://127.0.0.1:3456
  Version:    v0.9.5
  Auth:       none
  CORS:       *
  Router:     ok
                mattermost:local         running    0 sessions
                slack:default            running    0 sessions
                telegram:default         running    1 session
```

Health snapshot: `curl http://127.0.0.1:3456/router/health` (per-adapter `status`/`lastError`/`lastInboundAt`/`lastFailureAt`/`boundSessions`).

## Top-level `router` fields

| Field | Values | Description |
|---|---|---|
| `questionMode` | `"interactive"` \| `"disabled"` | When `interactive`, the agent's `question` tool renders Slack actions blocks / Telegram inline keyboards with a numbered-text fallback. When unset or `"disabled"`, the question tool isn't initialized. |
| `questionNudgeIntervalSeconds` | `int` | Idle gap after which the bridge re-posts a "still waiting for your answer" nudge to a session's bound peers when a `question` is outstanding, and the spacing between subsequent nudges. Re-surfaces an answer lost in transit (e.g. a misrouted bridge reply) instead of letting the step hang to the job's hard deadline. `0` → built-in default (5 min); `<0` → disable nudging. |
| `questionNudgeMax` | `int` | Caps how many nudges are sent for a single pending question (so a walked-away reviewer can't be pinged forever). `0` → built-in default (3); `<0` → unlimited (bounded in practice by the job deadline). |
| `permissionMode` | `"allow"` \| `"deny"` \| `"ask"` \| empty | How the bridge resolves agent permission requests on bridge-bound sessions. `allow`/`deny` auto-resolve; `ask`/empty defer to opencode's default UI (will hang headless). Unrecognised values fail-safe to deny with a one-shot WARN log. |
| `toolUpdatesEnabled` | `bool` | Show tool-call progress in chat. The shape is set by `toolUpdateVerbosity`. Failures surface regardless of this flag (as `progress` frames on the `external` channel). |
| `toolUpdateVerbosity` | `"compact"` (default) \| `"full"` | `compact` posts **one progress message per run and edits it in place**: `⏳ Thinking...` when the run starts, then `⏳ 5 tool calls done · running bash · 1m12s` as calls complete (real counts, the tool in flight, elapsed time), and a final `✓ Done · 12 tool calls · 3m40s` (or `✗ Run failed · 7 tool calls · 1m02s · <reason>`) when the run ends. A failed run's reason is its error flattened to one line and capped like a tool failure, with any HTML error page a proxy appended and any URL query string and userinfo removed and any echoed credential (`sk-…` key, `Bearer` token, `api_key=`…) redacted; a credential assignment drops the remaining error suffix so quoted values cannot leak their tails. A cancelled run shows none. A run that fails without producing text also gets one reply, `⚠️ The run failed: <reason> — resend your message to retry.`, posted to every bound peer whether or not it has a card (an error that carries partial text delivers that text instead). A failed call adds `· 1 failed` and a second line `✗ <tool>#<id> · <reason>`. No per-tool-call messages; arguments and result bodies stay out of chat (they're in the session store and Langfuse). Edits are paced to one every 2s and coalesced. `full` posts one card per tool call — `🔧 <tool>#<id> · <args>` updated in place to `✓ <tool>#<id> · <duration> · <body>` — with the argument summary and a truncated result body; `verbose` and `debug` are accepted as aliases. Unrecognised values fall back to `compact` with a one-shot WARN. Flip it live with `/verbosity`; switching a run from `full` to `compact` mid-run silences calls started after the switch but still closes any tool card already posted. Peers on the `external` relay channel receive no rendered card; they get each card state as a structured `progress` frame instead, which carries failures too (see the external channel below). |
| `queueAcknowledgementsEnabled` | `bool` | When `true`, sends an in-place-editable `⏳ queued` acknowledgement to a sender whose message is enqueued behind an in-flight agent run. The ack is edited as the queue drains and resolved to `▶ Processing your message now…` the moment the run starts. Requires 2 seconds of queuing before sending, to avoid a pointless flash for sub-second waits. Default: `false`. All three production adapters (Telegram, Slack, Mattermost) support in-place edit; the external adapter silently skips acks. |
| `heartbeatReminder` | `bool` | Daemon mode only. When `true` (the default), the bridge posts the weekly [heartbeat](./cron-and-heartbeat.md#setup-reminder) setup reminder to direct-message chats whose heartbeat was never turned on or off. `false` stops the reminder for every chat of this process; `/heartbeat` and scheduled beats are unaffected. |
| `isolateExternalSessions` | `bool` | Unless `false`, chat peers cannot see or enter external conversations: `/sessions`, `/session <id-prefix>` and `/crons` leave out every session that holds a binding on the `external` channel, and every session sharing its root session (the other steps of the same flow run), except the caller's own current session. See [Chat commands](#chat-commands). Default: `true`. Set `false` to let the commands work over every session of the project again. |
| `channels.{telegram,slack,mattermost,external}` | object | Per-platform configuration; see below. |

## Per-channel configuration

### Telegram

```json
"telegram": {
  "enabled": true,
  "bots": [
    {
      "id": "default",
      "token": "<BOT_TOKEN>",
      "enabled": true,
      "access": "private",
      "pairingCodeHash": "<SHA256_HEX>",
      "groupsEnabled": false
    }
  ]
}
```

- `access: "private"` requires a peer to `/pair <code>` before any inbound is accepted. `pairingCodeHash` is the SHA-256 of the secret code (uppercased, non-alphanumeric stripped). Generate with:
  ```bash
  echo -n "MY-SECRET" | tr '[:lower:]' '[:upper:]' | tr -cd 'A-Z0-9' | shasum -a 256 | cut -d' ' -f1
  ```
- `access: "public"` accepts any DM.
- `groupsEnabled: true` accepts messages in group chats (requires the bot to be @mentioned).
- Peer ID format: numeric `chat_id` (never `@username`).

### Slack

```json
"slack": {
  "enabled": true,
  "apps": [
    {
      "id": "default",
      "botToken": "xoxb-...",
      "appToken": "xapp-...",
      "enabled": true,
      "groupsEnabled": true
    }
  ]
}
```

- Uses Socket Mode (no public webhook URL needed).
- Required Slack app scopes: `chat:write`, `app_mentions:read`, `im:history`, `files:read`, `files:write`, `users:read` (each message's author is looked up via `users.info`; without the scope the lookup fails, is logged, and is retried every 5 minutes per author). Add `users:read.email` to attribute each turn's telemetry to the author's email address; without it traces carry the Slack user id (see [Requester](telemetry.md#requester)). Event subscriptions: `app_mention`, `message.im`.
- Peer ID formats: `D<id>` (DM), `C<id>` (channel — auto-mutates to `C<id>|<thread_ts>` after first outbound), `C<id>|<thread_ts>` (existing thread), `U<id>` (user — auto-resolved to DM via `conversations.open` before persistence).

Set `disableCommands: true` on an entry in `slack.apps`, `telegram.bots`, or `mattermost.instances` to accept conversations while refusing built-in bridge commands and their aliases for that identity. Other identities use their own settings.

### Mattermost

```json
"mattermost": {
  "enabled": true,
  "instances": [
    {
      "id": "local",
      "serverUrl": "https://mm.example.com",
      "accessToken": "<BOT_ACCESS_TOKEN>",
      "enabled": true,
      "groupsEnabled": true
    }
  ]
}
```

- WebSocket + REST hand-rolled (no third-party Mattermost SDK; avoids ~272 transitive deps).
- Peer ID formats: `<channelId>` (DM/channel — auto-mutates to `<channelId>|<rootPostId>` on first outbound), `<channelId>|<rootPostId>` (existing thread), 26-char user-id (auto-resolved to DM via `channels/direct`).
- Reconnect: 1s → 30s exponential backoff, 20 attempts max. After exhaustion the adapter is marked `error` in `/router/health`.
- Interactive question UI: **single-select only**, and only when the pod has an effective action URL. Each choice renders as an `attachment.actions` button whose `integration.url` points at the orchestrator's `/router/mattermost/attachment-action`, with an `integration.context` of `{peerId, requestId, choice, token}`. Action IDs are ASCII alphanumeric (`routerq0`, `routerq1`, …): Mattermost 11.7's action route accepts only `[A-Za-z0-9]+`, so `_` or `-` causes a router-level 404 before integration dispatch. Configuration:

  | Env var | Purpose |
  |---------|---------|
  | `OPENCODE_BRIDGE_ACTION_URL_BASE` | Externally callable base URL for the button's `integration.url`. When non-empty after trimming, it takes precedence over the registrar URL. The adapter trims trailing slashes and appends the fixed action path. |
  | `OPENCODE_BRIDGE_REGISTRAR_URL` | Internal runner-registration base URL. It remains unchanged and is only a compatibility fallback for the button URL when the dedicated action base is unset or blank. |
  | `OPENCODE_BRIDGE_REGISTRAR_PASSWORD` | Shared orchestrator↔runner secret keying the action token (an HMAC-SHA256 over channel, identity, peerId, requestId and choice — Mattermost message actions carry no platform signature of their own). |

  If **no effective action URL** or **no action secret** is available the send fails and that peer falls back to numbered text. This is deliberate: a button with no URL submits nowhere, and a token keyed with an empty secret is forgeable by anyone who can read the message, so neither is posted.

- Multi-select prompts always use the numbered-text / comma-separated-reply fallback — Mattermost attachment actions have no multi-select-with-apply semantics.

### External

A relay channel with **no chat platform of its own**. Outbound messages and questions are POSTed to the orchestrator's `/router/external/outbound`, which fans them out to a non-chat consumer (e.g. a service subscribing over SSE). `router_send` and the interactive-question flow behave exactly as they do for a chat channel — agent code doesn't know the difference.

```json
"external": {
  "enabled": true,
  "consumers": [
    {
      "id": "c3",
      "enabled": true,
      "relayUrl": "https://orchestrator.example.com",
      "relayCredential": "<SHARED_SECRET>"
    }
  ],
  "commands": ["abort", "reset"]
}
```

- `relayUrl` / `relayCredential` are optional in config: when omitted they fall back to `OPENCODE_BRIDGE_REGISTRAR_URL` / `OPENCODE_BRIDGE_REGISTRAR_PASSWORD`. When **neither** config nor env supplies them the adapter still registers but reports `disabled` in `/router/health` and fails every send, so a later reconfigure doesn't need a restart to have an adapter to attach to.
- Peer ID format: `<aid>:<flow_id>:<run_id>`, composed by the consumer. The agent must echo back a peer id it was given — never construct one.
- Inbound is never received directly. It arrives via the orchestrator's forward to `/router/inbound`, the same as any channel in mediated-inbound mode, so no single-listener lock is taken for this channel.
- Relay frames are authenticated with HTTP Basic (the credential as password) and `202 Accepted` is the only success status. Attachments relay as **metadata only** (`fileName`, `mimeType`, `size`) — never content.
- Groups / `@mention` gating don't apply; `POST /router/config/groups` rejects this channel explicitly.
- **Chat commands.** Each external peer is one end user's conversation, so it runs only the commands in `commands` (default `["abort", "reset"]`, which also covers `/stop`, `/cancel` and `/new`). Any other known command gets the reply `` `/<cmd>` is not available on this channel. `` and runs nothing; text that is not a known command still goes to the agent. An alias counts as the command it stands for, and entries are matched case-insensitively with or without a leading `/`. Unset or empty means the default. Whatever the list says, session commands from an external peer only ever address its own session (see [Chat commands](#chat-commands)).
- **Run progress.** With `toolUpdatesEnabled: true` at `compact` verbosity the relay gets each state of the run's progress card as a frame with `kind: "progress"` and a `progress` object — `status` (`running`, then `ok`, `error` or `stopped` once; `stopped` ends a run whose turn the person stopped — see [`POST /router/control`](#post-routercontrol) — and names no error), `toolsDone`, `failed`, `running`, `currentTool`, `lastFailedTool`, `lastFailureReason`, `elapsedMs`, every key always present (`running` is `0` and `currentTool` empty on a terminal frame). One optional key, `currentToolDescription`, appears next to `currentTool` only while the in-flight call has a string `description` argument: flattened to one line and trimmed; a longer value is cut at 120 runes and `…` is appended, so it is at most 121 runes. The value is that argument verbatim, from whatever tool the call is to (built-in or MCP): no tool is required to make it a short label, and some tools' `description` holds written content, not a summary of the call. A consumer that shows it to end users should do so only for the tools it knows use it as a label, filtering by `currentTool`. No other argument of the call is relayed, and a frame without it is unchanged. Running updates are paced like the card (at most one every 2s, coalesced); the terminal state goes out as soon as the run ends. The consumer renders it in its own words. `lastFailureReason` is the fixed text `tool call failed` once a call has failed, never the tool's own error, which stays in the session store and telemetry. Failures travel only in the frame: this channel gets no tool cards (`🔧`, `✓`, `✗`) and no `✗` text line, at any verbosity. In a run without a card (`full` verbosity, or `toolUpdatesEnabled: false`) the frames start at the first failed call and end with the terminal state; if no call fails, none is sent. A failure that arrives after the terminal state is only logged. Like the card, a frame counts every failure in `failed` but names only the most recent one, so when several calls fail between two frames only the last one's tool and reason are named. If the relay rejects a frame (it must accept the `progress` kind before a daemon sends it), the rejection is logged at WARN and recorded as the adapter's last error; the next frame carries the failures again, and nothing is sent as text. When the run itself fails without a reply, or cannot start, this channel gets the fixed text `⚠️ The run failed. Resend your message to retry.`, without the error the chat channels show; a failed heartbeat turn gets `Heartbeat started at HH:MMZ and failed.` Delivery is best-effort: a failed frame is not retried, so a run can end without a terminal frame (the bridge stopped, or that send failed); treat the run's final reply as its authoritative end.
- **Delivery acknowledgements.** When messages sent as a `messages` batch on `POST /router/inbound` reach the agent (see [Mid-turn reviewer input](#mid-turn-reviewer-input-on-interactive-steps)), the relay gets a frame with `kind: "delivered"`, no `text`, and a `delivered` object whose `messageIds` lists the delivered ids in order. A non-202 response is a failed send, logged at WARN and recorded as the adapter's last error. The relay must accept the `delivered` kind before a sender uses `messages`. An id that is never acknowledged was not delivered and can be re-sent: a repeat of an id already delivered in the run is skipped and acknowledged again.
- **Turn stops.** When a stop requested with `POST /router/control` has settled, the relay gets one frame with `kind: "stopped"`, no `text`, and a `stopped` object — `requestId` (the stop's), `outcome` (`stopped`, or `nothing_running` when the stop found nothing to end) and `droppedMessageIds` (the `messages` batch ids the stop dropped unread, always an array) — for the peer that asked. It is sent after the stopped run's last frame (its terminal `progress` frame with status `stopped`), so a consumer that has applied every earlier frame can close the turn on it. A stop that answered `stopping` sends the frame, with outcome `stopped`, when the run ends. A non-202 response is a failed send, logged at WARN; the stop's HTTP answer carries the same outcome. The relay must accept the `stopped` kind before a sender uses the control route.
- **Peer attribution.** Every inbound turn runs with its peer (channel, identity, peer id from the authenticated request) on the run context; async subagents inherit it. For `external` peers the agent writes one synthetic `<system-reminder>` user message ahead of the turn's own message, naming the peer the session serves, so the model knows which tenant/conversation it works for without the integration putting the id into the message text. It is written once per history and again after a peer change or a compaction drops it. The stored user text and `question` answers stay exactly what was sent.
- **MCP `peerAuthorHeader`.** A server that declares it receives the inbound message's author id (`Inbound.AuthorID`) of the calling turn; see [mcp.md](mcp.md).
- **MCP `peerHeader`.** An sse/http MCP server that declares `"peerHeader": "X-Peer-Id"` receives the calling turn's peer id in that header (any channel, not only `external`), replacing a static header of the same name. Calls made outside a bridge turn (cron, a task's auto-resumed turn) send no value beyond the static config, and a peer id that net/http cannot send as a header value (a control character) is omitted rather than failing the call.

## Outbound prose rendering

Agent replies are authored as GFM (GitHub-flavored Markdown) — headings, bold/italic, links, lists, tables, fenced code. Each adapter's `Send` renders that same `Outbound.Text` into whatever markup dialect its platform actually understands, with automatic degradation to plain text if rendering is rejected. The shared, stdlib-only chunking and conversion helpers live in `internal/bridge/markdown`.

- **Slack**: rendered as Block Kit `markdown` blocks (real GFM parsing, unlike the legacy mrkdwn `text` field, which cannot represent headings, tables, or fenced code with syntax highlighting). Text is chunked to Slack's 12,000-character cumulative budget across all blocks in one payload (`internal/bridge/markdown.BuildBlockChunks`, 3,000-char per-block target). The top-level `text` field is still sent alongside the blocks as the notification/accessibility fallback. If Slack rejects the blocks with an unambiguous block-capability error (`invalid_blocks`, `invalid_block`, `blocks_too_long`, `msg_blocks_too_long`, `invalid_block_id`), the adapter retries as plain text and sets a sticky per-identity latch so subsequent sends skip the blocks attempt entirely. A more ambiguous error (`invalid_arguments`, which Slack also returns for unrelated reasons) still retries as plain text for that one send but does **not** latch — the next send tries blocks again.
- **Telegram**: rendered as Telegram HTML (`internal/bridge/markdown.ToTelegramHTML`), the restricted tag set Telegram's `ParseMode: HTML` supports (`<b>`, `<i>`, `<a href>`, `<code>`/`<pre>`, `<blockquote>`, etc.) — chosen over MarkdownV2 because it requires escaping only three characters instead of ~18 reserved ones. Telegram also forbids `code`/`pre` entities nested inside any other entity (the sole exception being `<pre><code class="language-x">`), so a code span landing inside a heading, emphasis, link label, blockquote or table cell is emitted as plain escaped text rather than a nested `<code>` tag. Source markdown is chunked at 3,500 characters (`MarkdownChunkLimit`) before conversion — headroom under Telegram's 4,096-character *post-parse* cap, which HTML tags and `&amp;`-style escaping do not count against. If a chunk's HTML is rejected with a parse/entity error — or with `message is too long`, which the `---` → 10-em-dash expansion can still provoke — that one chunk is retried unformatted (no `ParseMode`) — there is no sticky latch, since a parse failure is specific to that chunk's content, not a platform capability.
- **Mattermost**: unchanged — `Post.Message` is sent as native GFM and Mattermost's own server-side parser already renders it correctly.

The `RichRenderer` tool-card paths (`internal/bridge/slack/render.go`, `internal/bridge/telegram/render.go`) that hand-author Block Kit / legacy Markdown for tool calls, lists, tables, and status previews are separate code paths, untouched by the above — they compose their own markup directly rather than converting agent-authored GFM.

### Intermediate assistant text

A run usually has several assistant messages: each one that ends in `tool_use` is followed by the tool results and the next model call. For runs the bridge dispatches itself (an inbound chat message), each such message's text is relayed too, not only the final reply. It is posted as `⌛ <tool names>` (the message's tool calls in call order) on the first line, then the text (on `external` the text only, see below), and is sent before that message's 🔧 call card at `full` verbosity. Messages without text post nothing. The final reply has no header, and no message is posted twice. Before a `question` widget goes out, the router makes sure the text that introduces it has been posted, then posts the question's `message` (see [Interactive question UI](#interactive-question-ui)). This works at every `toolUpdateVerbosity` and with tool updates off. Subagent text and self-started turns are not relayed.

The header is kept apart from the text (`Outbound.ToolHeader`): the Slack, Telegram and Mattermost adapters put it above the text themselves. The `external` adapter leaves it out, so the `message` relay frame of an intermediate message carries only the agent's text.

Only the bridge's own run is relayed. If another run held the session while the inbound waited (`ErrSessionBusy`), such as a task auto-resume or an API run, that run's text is not posted into the thread. Interactive flow steps bound to chat are not covered yet: the flow engine runs those agents itself, so their intermediate text is not relayed. That is a follow-up.

Timing: each intermediate post is bounded to 10 s (60 s with `FILE:` attachments). The question widget and the final reply each wait at most 5 s for text still being posted, then go out anyway. A post that is still running at that point is not cancelled, so the text arrives once, possibly below the widget.

## HTTP API (`/router/*`)

All endpoints live on the existing opencode API port. Bare paths (`/send`, `/identities/*`, `/config/groups`) return 404 — everything is under `/router/*`.

### `POST /router/send`

Deliver a single message to a peer:

```bash
curl -X POST http://127.0.0.1:3456/router/send \
  -H 'Content-Type: application/json' \
  -d '{
    "channel": "slack",
    "identity": "default",
    "peerId": "D012345",
    "text": "hello",
    "files": []
  }'
```

`autoBind: true` is rejected with 400 + a pointer at `/router/bind` (router-initiated conversations must bind explicitly first). File paths must resolve under `<dataDir>/bridge/media/`.

### `POST /router/bind` + `POST /router/unbind`

Associate one or more peers with an opencode session. The same session can be bound to **multiple peers** across platforms (multi-reviewer fan-out):

```bash
curl -X POST http://127.0.0.1:3456/router/bind \
  -H 'Content-Type: application/json' \
  -d '{
    "sessionId": "<SESSION_ID>",
    "peers": [
      {"channel":"telegram","identity":"default","peerId":"<CHAT_ID>"},
      {"channel":"slack",   "identity":"default","peerId":"U123ABC","mention":"@alice"}
    ]
  }'
```

- Slack `U<id>` / Mattermost user-IDs are auto-resolved to DM channels (`conversations.open` / `channels/direct`) **before** the binding is persisted.
- Channel-only Slack peers (`C<id>`) get the binding **mutated** to channel+thread (`C<id>|<ts>`) after the first outbound creates a thread; subsequent agent output replies in-thread.
- Optional `mention` per peer — platform-native ping handle prepended to the first outbound only, then cleared.
- If the session doesn't exist, `Bind` auto-creates it (so router-initiated callers can bind a fresh sessionID without pre-creating).

`POST /router/unbind` with empty `peers` drops every binding for the session and tears down the dispatcher. With non-empty `peers`, removes only those rows — dispatcher stays alive if any binding remains.

### `POST /router/inbound`

The orchestrator forwards chat replies here in mediated-inbound mode. `202 Accepted` means the inbound was enqueued. `429` with `Retry-After` means the queue is full, so retry.

The complete JSON body limit is 40 MiB here and 1 MiB on other router routes. An oversized body returns `413` with `{error, bodyTooLarge: true, limitBytes}` before decoding. Four process-wide read slots protect large or unknown-length bodies; only a valid, known `Content-Length` at most 1 MiB is exempt. Saturation returns `429`, `Retry-After: 1` and `dispatcherSaturated: true` before reading. Decoded attachments reserve a separate 128 MiB process-memory budget while queued; persistence, delivery, eviction, cleanup and `stop_turn` release each reservation once. This is not a per-chat budget or an eviction policy for stored files.

Message identity has one wire location, each `messages[].id`; there is no top-level `messageId`. The chat client sends every file message as `messages: [{id, text, attachments}]`. Each item may carry text, attachments, or both, under the same request caps. Receipts are per item: the same peer/id/text/files is a transport retry, while a new id with identical content is a deliberate resend. File-bearing delivered-cache entries compare content too, so changed content is not silently suppressed and durable row conflicts are refused. Text-only items keep legacy ID-only behavior in every batch size. At most 256 live five-minute file receipts are retained, without evicting existing retries. Id-less in-pod input retains content-derived retry identity and its later-question exception. Request-bound replies retain request-scoped receipt and file-digest checks.

Files reach interactive and session-flow steps at their next input boundary. A one-item file batch, or in-pod input, uses typed text plus files to answer the shown or explicitly addressed question, including when free text is disabled; the files follow the question tool result as a user message. Files alone close the proper question unanswered and follow as queued input. Every stored file is preceded by `Attached file: <name> (<type>, <size>)`; providers preserve this text/file order. Receiver recovery retains a durable ingestion identity so a stored item is not stored again merely because a later item arrives after a crash.

If accepted flow input cannot be stored, external peers receive an `undelivered` frame with `{messageIds: [...], reason: "flow_input_rejected"}` and no text. IDs are the original failed batch item ids, otherwise an empty list. In-process chat adapters display “Could not deliver your message. Please try again.” by default or “Не удалось доставить сообщение. Попробуйте ещё раз.” with `OPENCODE_BRIDGE_LOCALE=ru`. Operational diagnostics exclude raw text, filenames, paths, content and upstream error text. Stored history and permitted telemetry copies remain complete. Upload rollout remains off until the separate message-id passthrough prerequisite lands; the receiver does not provide a cross-track outbox or retry policy.

Instead of `text` (and `attachments`), a body may carry a batch of messages with sender-assigned ids:

```json
{"peer": {"channel": "external", "identity": "c3", "peerId": "aid:flow:run"},
 "messages": [{"id": "m-1", "text": "Make my discounts steeper"},
              {"id": "m-2", "text": "except for Premium"}]}
```

Every item id must be non-empty and each item must have text, files, or both. Mixing `messages` with top-level text/attachments is rejected with 400. A batch enters one session without interleaving. A one-item file batch uses the pending-question behavior above; multi-item batches are always queued input and never answers. A pending question closes unanswered, then items follow in order with their own files. Free chat keeps one turn with ordered text/file parts; file items are acknowledged after input persistence. Text-only batch behavior remains unchanged.

`source` names how a caller produced an inbound: `button`, `modal`, `message`, `appmention` or `notice`. Send `notice` for automatic context the person did not type (for example, a line saying which screen they opened). A `notice` is text only: a body that carries `messages` or attachments with it is rejected with 400, since a batch closes a pending question unanswered. It never answers a question, whatever its `questionRequestId` or text holds, is never run as a chat command and gets no answer acknowledgement. A buffered `notice` is never taken as the answer to a question asked later. While a question is open for the session a `notice` is held, in arrival order, and delivered as ordinary input for the next turn once no question is open, however it was settled; a question asked before the delivery holds it again. The bridge reads the `source` field only and never infers it from the text or a message id. A caller must not send `notice` to a peer that forwards inbounds here until that peer accepts the value.

Under `opencode serve --pool-mode`, the endpoint accepts an inbound only when a live interactive flow step in this process owns the peer's session. Otherwise it returns `409 {"sessionNotOwned": true}` and drops the message. This covers a container that restarted mid-step while its binding survived. Retrying cannot succeed, so orchestrators should not retry a `409`. Pool pods never pass an inbound to the workspace default agent. Without `--pool-mode`, behavior is unchanged.

### `POST /router/control`

Typed requests that are not chat messages. They need no chat command allowlist and post no chat reply. The route uses the server's HTTP Basic authentication, as `/router/inbound` does. The one kind is `stop_turn`: end the current turn of the session a peer is bound to.

```json
{"kind": "stop_turn",
 "peer": {"channel": "external", "identity": "c3", "peerId": "aid:flow:run"},
 "requestId": "6b1e…"}
```

`peer` has the form `/router/inbound` carries it in, and `kind`, `peer.channel`, `peer.identity`, `peer.peerId` and `requestId` are required. It answers:

| Answer | Meaning |
|---|---|
| `200 {"outcome": "stopped", "droppedMessageIds": [...]}` | A run was cancelled and has ended, or input was dropped. |
| `200 {"outcome": "nothing_running", "droppedMessageIds": []}` | No run, nothing queued, nothing dropped. |
| `200 {"outcome": "stopping", "droppedMessageIds": [...]}` | The run was cancelled but had not ended within 10 s (a code constant, not a config key). The `stopped` frame follows when it ends. |
| `404 {"error": "no_binding"}` | The peer is not bound, or (`--pool-mode`) its session is not owned by a live interactive step in this process. |
| `400 {"error": "unknown_kind"}` | A kind this pod does not know. |
| `400 {"error": "bad_request"}` | Any other malformed body. |

`droppedMessageIds` is always an array. The `error` codes are a contract: a pod without this route answers a plain-text `404`, so a caller tells "no binding" from "old pod" by `error == "no_binding"`.

A stop is a turn-only stop, unlike `/stop`, which answers in chat, fails an interactive step and leaves its inbox for the next run. In this order, as `/stop` does: the input waiting for the session is dropped (the app queue, the dispatcher's queue and the session inbox, which keeps its delivery hook so later input is acknowledged as before; ids of dropped `messages` batches are returned, and acknowledgements already sent for batches the dispatcher had queued are not withdrawn), a pending question is closed unanswered, and the run is cancelled with the cause `agent.ErrTurnStopped` together with the session's async subagents and background tasks. The binding, the session and an interactive flow step stay usable: the step does not fail and consumes no attempt, waits for the next message on its inbox and runs again on the same session (see [flows](flows.md)). On a bridge-dispatched session the run's progress card closes with status `stopped`, not `error`, and nothing of the stopped turn is posted as chat text. Then one `stopped` frame goes to the peer (see [External](#external)). Tool calls are cancelled through the run's context; one that ignores it is abandoned by the per-call watchdog and does not hold the stop.

### `POST /router/questions/{requestID}/reply`

External widgets retaining a question ID across reconnect can answer that exact request:

```json
{"sessionId": "the-bound-session", "answers": [["Approve"]]}
```

The route uses the server's existing HTTP Basic authentication. An alternative body is `{"sessionId":"the-bound-session","text":"Approve"}`: the runner parses the existing single-prompt bridge answer codec, where text that equals an option's label selects that option before it is read as an index or a comma-separated list. A label such as `3` selects itself, not the third option. Supply exactly one of text and answers. Answer counts, multiplicity, canonical labels and custom permission are validated before any answer.

A first success returns `200 {"ok":true,"alreadyAnswered":false}`. An identical retry returns alreadyAnswered true from a receipt retained for five minutes (at most 256 receipts, digest-only, no answer text). It does not answer a replacement question. Changed payloads or sessions conflict. Expiry, eviction, process loss or a removed outer binding can leave delivery uncertain; inspect run state, never use a generic fallback. A caller must not preflight GET /question before retries: the settled request is intentionally gone.

Only canonical choice labels enter stale-click suppression; custom text does not swallow a later deliberate message. Id-bearing queued input keeps its normal priority even before fan-out: the question closes unanswered and the selected reply returns 409 queued_input_pending. The queued messages remain.

Refusals carry a code: answer_shape/invalid_answer return 400, question_not_pending/session_mismatch/superseded/reply_conflict/queued_input_pending return 409; an unavailable router returns 503. Older runners return 404. Upgrade runners first and never fall back to raw `/question/{id}/reply` or label-only inbound.

### Identity CRUD — `/router/identities/{channel}[/{id}]`

```bash
# List (tokens redacted; only `hasToken: bool` is exposed)
curl http://127.0.0.1:3456/router/identities/slack

# Upsert — mutates .opencode.json atomically + launches the adapter
curl -X POST http://127.0.0.1:3456/router/identities/slack \
  -H 'Content-Type: application/json' \
  -d '{"id":"default","botToken":"xoxb-...","appToken":"xapp-...","enabled":true}'

# Delete — deregisters the adapter + cascades all bindings for this identity
curl -X DELETE http://127.0.0.1:3456/router/identities/slack/default
```

### Per-identity `groupsEnabled` — `GET|POST /router/config/groups`

```bash
curl -X POST http://127.0.0.1:3456/router/config/groups \
  -H 'Content-Type: application/json' \
  -d '{"channel":"mattermost","identityId":"local","enabled":true}'
```

Per-identity scope — there is no global `groupsEnabled`.

### `GET /router/health`

Returns `{status, adapters[<channel:identity>]}` with per-adapter `status`/`lastError`/`lastInboundAt`/`lastFailureAt`/`boundSessions`. Overall status is worst of (`error` > `degraded` > `disabled` > `running`). Also embedded as `bridge` in the global `/health` endpoint.

## Chat commands

Once a peer is bound (manually or via the first inbound), the following commands work in any of the chat surfaces. On the `external` channel only `/stop` and `/reset` (and their aliases) run by default; see `router.channels.external.commands` under [External](#external).

| Command | Description |
|---|---|
| `/sessions [search] [--all]` | List 10 conversation roots per page (★ marks current binding); shows context, cost and age. Search titles/IDs across history; `--all` includes flow steps. Follow the displayed `/sessions … --more <cursor>` command for older rows. |
| `/session` | Show current session details: context occupancy/window, cumulative input/output usage, cost and message count. |
| `/session <id-prefix>` | Switch this peer's binding to another session by ID prefix. Refuses while a run is in flight on either side; multi-reviewer rows for other peers are unaffected. |
| `/agent` | List primary agents (active marked). |
| `/agent <id-prefix>` | Switch agent. The choice is stored on this peer's bound session (`sessions.agent_name`) and survives restarts; it also becomes the process default for sessions with no stored agent. Every bridge-dispatched run (chat turns and heartbeats) uses the session's stored agent and stamps the one it used. A stored name that is no longer a registered primary agent logs a warning and falls back to the process default. Prompt cache invalidates. Refused while a run is in flight on the bound session — `/stop` it first. |
| `/model` | List models grouped by provider (active marked). |
| `/model <id>` | Switch model on the active agent. |
| `/reset` | Cancel the session's in-flight run and queued messages (as `/stop`), then forget this peer's binding — next message starts a fresh session. |
| `/new` | Alias of `/reset`. |
| `/abort` | Cancel an in-flight run on the current session (releases the busy lock — use when an MCP tool hangs). Also stops the session's queued messages, so none of them starts a new run right after. |
| `/stop`, `/cancel` | Aliases of `/abort`. |
| `/pair <code>` | Pair with a private Telegram bot. |
| `/skip` | Dismiss a pending agent question. |
| `/verbosity` | Show the live tool-update level: `compact` (one progress card per run) or `full` (one card per tool call). |
| `/verbosity compact\|full` | Switch it for this process (not persisted; restart restores `router.toolUpdateVerbosity`). `verbose` and `debug` mean `full`. |
| `/heartbeat …` | Show or configure this chat's heartbeat (daemon mode only). See [Cron and heartbeat](./cron-and-heartbeat.md#heartbeat). |
| `/help` | List commands. |
| `/dir` | Unsupported — one opencode process is pinned to one workspace (returns an explanatory message). |

`/session` separates current context from cumulative usage. Context uses the last
provider-reported pass (cached input included), plus a local estimate of messages
added since it, using the same anchor and attachment rules as compaction. An
estimated delta is marked `~`/`estimated`; no token-count or inference request is
made. The window and percentage belong to the bound session's agent/model, even
when the process default differs. A session with no usable report says so; a
fallback snapshot is explicitly labelled `last reported`.

`Usage (session total)` sums every model call and server-side pass in that session:
cache reads/writes count as input, and only generated tokens count as output.
These are cumulative billed-token counts, so repeated cached prompts legitimately
make them much larger than current context. Child sessions have their own usage
counters; cost can already include child-agent rollups. Legacy rows without
cumulative counters say `not recorded` rather than treating a last-call snapshot
as a lifetime total. Future model calls correct the cached-input/output split in
last-call fields; their sum remains the same for existing rows.

**Isolating external conversations.** `/sessions`, `/session <id-prefix>` and `/crons` work over the sessions of the project, which include those serving `external` peers, often other tenants. Chat peers are kept out of those unless `router.isolateExternalSessions` is `false` (it is on by default, as `router_send` keeps chat turns out of external conversations unconditionally): a session of an external conversation's run is left out of the `/sessions` listing, of `/session` prefix matching (a prefix that only matches such a session gets the ordinary "No session matches" reply, and an ambiguous-prefix listing does not name it), and its jobs are left out of `/crons`. That is a session holding at least one binding on the `external` channel, or one sharing its root session with such a session: a flow run's step sessions all carry the run's root, so once one step serves an external peer, its unbound sibling steps are hidden too (a session without a recorded root is its own root, so an ordinary chat session is unaffected). The caller's own current session always stays visible. Session visibility is checked in SQL before the page limit, so hidden conversations cannot crowd out visible rows or leak through continuation. `/session` resolves prefixes with a bounded query, and `/crons` checks only the session IDs referenced by its jobs in batches. If a visibility query fails, the commands show only the current session, with a WARN log. The other commands take no session id (they act on the caller's own binding, or on process-wide settings such as `/agent` and `/model`) and are unaffected.

**External callers address only their own session.** An `external` peer is one conversation, and the only session it owns is the one bound to it. Whatever `isolateExternalSessions` says, `/sessions` from an `external` peer lists only that session, `/session <id-prefix>` matches only it (any other prefix gets the "No session matches" reply, and an ambiguous prefix resolves to "Already on session …" without naming the others), and `/crons` shows only its jobs. Nothing is read to decide this, so a store failure cannot widen it. This is the rule `router_send` applies to sends (see [In-process agent tool](#in-process-agent-tool-router_send)), and it holds even when an operator allows these commands on `external`.

Any non-command message is forwarded as a prompt.

## Heartbeat

In daemon mode a chat can give its agent a heartbeat: on a schedule the bridge wakes the bound session, the agent works through its agenda file (`HEARTBEAT.md`), and only what is new is posted, under a plain-text `Heartbeat started at HH:MMZ and ran` header (no emoji). Each chat opts in with `/heartbeat on`. Direct adapters own scheduling by default. A mediated Slack or Mattermost identity can [delegate scheduling to one daemon](./cron-and-heartbeat.md#scheduling-behind-an-orchestrator). Commands, scheduling rules, the setup reminder and `router.heartbeatReminder`: [Cron and heartbeat](./cron-and-heartbeat.md#heartbeat).

## In-process agent tool: `router_send`

When at least one channel has an enabled identity AND the agent is in `mode: "agent"` (not `subagent`), the agent's tool list automatically includes `router_send` — a tool for sending messages to bound peers mid-turn.

```json
{
  "channel":  "slack",
  "identity": "default",
  "peerId":   "D012345",
  "text":     "Done — see attached.",
  "files":    ["./output/report.pdf"]
}
```

The tool's description is **built dynamically at registration time** from the live `cfg.Router` snapshot — the agent sees enumerated channels, peer-ID formats, identities, and currently-bound peers without needing external documentation. Each bound-peer entry is annotated with the owning session id and a coarse last-active age (`— bound by session <id>, last active 3d ago`), or marked `orphaned (owning session gone)` when the session row was garbage-collected — in shared-DB deployments the snapshot spans other runs' bindings, and the annotation lets the agent recognise a foreign or stale binding before reusing it (GENAI-186). Implementation calls `bridge.Service.Send(...)` directly in-process (no HTTP loopback).

**External conversations are kept apart.** Each `external` peer is a separate conversation, and one daemon may serve conversations of different users and tenants, so the model does not get to pick which one it writes to:

- A turn the bridge dispatched carries its inbound peer. It may send to an `external` peer only if that is the turn's own peer, and a turn that came in on `external` may send nowhere else, chat channels included.
- A turn with no inbound peer (a flow step, an auto-resumed task, a cron run) belongs to the `external` peers bound to its session or its parent session. It may send to an `external` peer only if that peer is one of them, and to a chat channel only if there are none: an auto-resumed turn of an external conversation carries no peer, and may not leave the conversation either. A failed binding lookup refuses the send.
- Any other send to or from an external conversation is refused before dispatch with a tool error that names no peer. Chat-to-chat sends are unchanged.

For the same reason the description lists only bound peers on chat channels, never `external` ones.

The session commands (`/sessions`, `/session <id-prefix>`, `/crons`) hold to the same rule: by default they neither list nor switch a chat peer into a session bound to an `external` peer, or into another session of the same run, and an `external` peer only ever addresses its own session (see [Chat commands](#chat-commands)). Setting `router.isolateExternalSessions: false` opens external conversations to chat peers' session commands again.

Response shape: `{"delivered": bool, "error"?: string, "resolvedPeerId"?: string}`. Multi-peer fan-out isn't exposed — the agent makes parallel `router_send` calls if it needs to reach multiple peers (allowed via `AllowParallelism: true`).

## Interactive question UI

When `questionMode: "interactive"` is set and the agent calls the `question` tool, the bridge renders choices using platform-native UI:

- **Slack** — `chat.postMessage` with an actions block (one button per option).
- **Telegram** — `sendMessage` with `reply_markup.inline_keyboard` (one row per option).
- **Mattermost** — `attachment.actions` buttons for single-select, when an effective action URL (`OPENCODE_BRIDGE_ACTION_URL_BASE`, with `OPENCODE_BRIDGE_REGISTRAR_URL` as fallback) and `OPENCODE_BRIDGE_REGISTRAR_PASSWORD` are both set; numbered-text fallback otherwise, and always for multi-select. See the per-channel notes above.
- **External** — a `question` relay frame carrying `requestId`, the choices, and the `multiple` / `custom` flags; the consumer renders it however it likes and answers against `requestId`.

A `question` call may carry a `message`: the agent's answer or finding. The router posts it once per question request, as a plain message to every peer the question goes to (a `message` relay frame on `external`, an ordinary post elsewhere), after the intermediate text and before the question. When that post opens a thread on a channel-only binding (Slack, Mattermost), the question is posted in the same thread, so replies to it still reach the session. It does so before it checks that the question is still pending, so a run cancelled right after asking still shows the message, just no question. A deferred flow question posts its message when the question surfaces. Tool-call cards never repeat it: at `full` verbosity a question card shows `questions=N`.

A `question` call that ends because the user dismissed it or the run was cancelled while it waited posts no `✗` line and counts no failure on the progress card. Neither do the `answerBeforeQuestion` guard's held-back, dropped and ended-turn results, which are non-error.

Button click callbacks are normalized into the same `bridge.Inbound` shape as text replies, so the agent's question-reply parsing works identically across platforms. Fallback to numbered text is per-peer — if Slack's `chat.postMessage` errors, only that peer falls back; other peers in a multi-reviewer session still get buttons.

**Typed text on the `external` channel.** Its client stamps a click as `source: button` and typed text as `source: message`. Text stamped `message` reaches the agent exactly as typed, also when the question does not allow custom answers: no trimming, no label matching, no splitting on commas. A typed number selects a choice only when that peer was sent the numbered list (several numbers separated by commas on a multi-select prompt). Only a repeated click is dropped as stale, never typed text. Clicks, external input without a `source` and all other channels keep the shared reply parsing: a label first, then a number.

## Mid-turn reviewer input on interactive steps

On an `interactive: true` flow step, a reviewer message that is not an answer to a pending question waits in the session's inbox (per session, FIFO, at most 16 items, dropping the oldest with a notice to its sender). This holds for every channel — Slack, Mattermost, Telegram and `external` — with no config flag. The agent loop drains the inbox:

- **After tool results.** Once a turn's tool results are stored and before the next model call, every waiting item is stored as its own user message, in order, so the next request ends with the tool results followed by the reviewer's messages. Nothing that is streaming or running is interrupted; a message that arrives during a model call waits for the next boundary. This adds no model call.
- **At run end.** A run does not end while input waits: when the model ends its turn, or after an accepted `struct_output`, the loop drains and calls the model again. After such a reopen the earlier `struct_output` stays the step's output unless the model emits a new one. Each such cycle counts against the step's `maxTurns`, and the forced max-turns wrap-up turn never drains, so a reviewer cannot keep a step alive past its budget.

Questions and queued input:

- A plain message (typed text, a button click, a suggestion chip) answers a pending question as before. When a question is asked while only plain messages wait, the oldest answers it and the rest follow the question's result.
- Input with a message id (a `messages` batch) never answers a question. If it arrives while a question is pending, or a question is asked while it waits, the question is closed as unanswered (it is not shown to the peers when asked while input waits): the `question` result tells the agent the user has not answered and sent the messages that follow, the messages follow it as user messages, and the agent asks again if it still needs the answer. A UI that keeps its answer controls disabled until its queue has drained therefore never deadlocks against a waiting question. A batch of ids that were all delivered already leaves the question pending.

Delivery reports:

- Ids that reach the agent are acknowledged to the session's peers whose adapter supports it (`external`: a `delivered` frame). The bridge remembers delivered ids per bound peer for the run, in memory, so a re-sent id is skipped and acknowledged again. An id still queued or being persisted is not queued twice; a failed write releases it for retry without an acknowledgement. Different bound peers may use the same id for distinct messages. The memory is lost on a pod restart, after which a re-send can repeat.
- Input still waiting when the step ends is cleared, never acknowledged. A chat message without an id gets a short reply in its thread saying it did not reach the agent and should be resent; input with an id gets none, since its sender re-sends anything unacknowledged.

> **Behavior change for Slack and Mattermost reviewers.** Before, a message sent while the agent worked waited for the agent's next `question` and only the first one was used; the rest were dropped silently when the step ended. Now every such message reaches the agent at its next tool or turn boundary, and one left over at step end gets a "not delivered" reply.

## Subagent visibility (the `task` tool)

When the agent calls the `task` tool to spawn a subagent, the subagent runs in its own session whose `root_session_id` points at the parent. The bridge's dispatcher forwards part events from **both** the parent session and its descendants, so reviewer chat shows tool activity inside the subagent in real time:

```
🔧 task#dkhDCd · Create Jira tickets for c2 unification subagent_type=demo-manager
🔧 atlassian_jira_search#qQjm1W · {"jql":"project = GENAI ..."}
🔧 atlassian_jira_get_all_projects#Sh34dJ · {}
✓ atlassian_jira_search#qQjm1W · (...result preview...)
✓ atlassian_jira_get_all_projects#Sh34dJ · (...result preview...)
✓ task#dkhDCd · (...subagent's final output...)
```

Without this, a long-running subagent would look like 15 minutes of silence — the user might think the bridge is broken when it's actually waiting on an MCP tool.

Permission requests from subagent sessions are also handled by the bridge: `PermissionRouter` matches sessions by either direct `bridge_sessions` row OR `root_session_id` matching a bound row. With `permissionMode: "allow"`, MCP calls inside subagents auto-grant without an interactive prompt (which would hang in headless serve mode).

Subagent **costs** are rolled into the parent via `agent-tool.go`'s `parent.Cost += subagent.Cost` once the task completes (including on cancel/error paths). `/sessions` and `/session` display the aggregated number.

## Multi-reviewer fan-out

A single opencode session can be bound to multiple chat peers across platforms. The bridge:

- **Fans agent output to every bound peer** — text + attachments delivered in parallel via a bounded worker pool (cap 4).
- **Attributes inbound messages** — when multiple peers are bound, each inbound is prepended with `[<peerId> via <channel>]: ` so the agent knows who spoke. The bridge automatically strips this envelope from echoed outbound to avoid feedback loops.
- **Isolates per-peer failures** — if Slack delivery fails for one peer, Mattermost / Telegram delivery still proceeds; failures are reported per-peer in `/router/health`.

## Flow API integration

For external orchestrators (k8s Jobs, automation systems), the bridge integrates with the [Flow API](flows.md):

- Flow steps marked `interactive: true` auto-bind via `bridge.Service.Bind` before `agent.Run` and auto-unbind after `struct_output`.
- `interaction.target` accepts a single PeerRef or array of PeerRefs (resolved from `${args.NAME}`).
- SSE events on `/event`: `flow.step.{started,completed,failed}`, `flow.waiting_for_input` (carries the resolved target peers), `flow.completed`, `flow.failed`.
- `opencode serve --flow <id> --flow-args /tmp/args.json --flow-exit` for the k8s Job entrypoint pattern.

See [docs/flows.md](flows.md) for the YAML schema and orchestrator integration details.

## Single-writer enforcement

Two opencode processes against the same database can't simultaneously own the same chat identity (otherwise both would consume the same inbound stream). The bridge enforces this:

- **SQLite local-dev** — file lock on `<dataDir>/bridge.lock` via `flock` (POSIX) / `LockFileEx` (Windows).
- **MySQL** — `GET_LOCK('opencode_bridge:' + SHA1(project_id + channel + identity_id))` on a dedicated `*sql.Conn` (never returned to the pool until release).

A second process attempting to start an already-locked identity sees:

```
WARN bridge: slack adapter launch failed identity=default err="bridge: lock slack:default: identity is locked by another opencode process"
```

Its other identities continue running normally — the lock is per-identity, not per-process.

## Storage

Bridge tables on both providers (SQLite + MySQL), keyed by `(project_id, channel, identity_id, peer_id)`:

- `bridge_sessions` — many-to-one peer→session mapping with `session_id` FK to `sessions(id) ON DELETE SET NULL`, plus `mention_handle` (per-peer ping handle for first-message attribution) and `mention_consumed_at` (timestamp set after first delivery; reset on re-bind).
- `bridge_allowlist` — per-identity peer allowlist (Telegram private-mode pairing).
- `bridge_heartbeats` — per-binding heartbeat state, schedule settings, next/last beat and the last setup reminder (`20261001130000_add_bridge_heartbeats.sql`).

Migrations live in `internal/db/migrations/{sqlite,mysql}/20260609120000_add_bridge_tables.sql`. MySQL column widths are sized so the compound PK fits within InnoDB's 3072-byte key-length cap under utf8mb4.

## Audit logging

The `bridge: inbound` log records receipt status, file and batch counts, and the message ID when available. It omits the message text, file names and file contents. The file count includes every item in a batch.

## Cutover from the legacy `opencode-router`

If you were running the legacy Node `opencode-router` process, the migration is mechanical: stop the Node process, copy tokens from `~/.openwork/opencode-router/opencode-router.json` into the `router.channels` section of `.opencode.json`, restart `opencode serve`, re-issue Telegram pairing codes (no allowlist migration ships). Full step-by-step: [interoperability/openwork/DEPLOY.md → Cutover from the TS bridge](../interoperability/openwork/DEPLOY.md#cutover-from-the-ts-bridge).

The legacy CLI subcommands (`opencode-router telegram add`, `slack add`, etc.) are not ported — mutations go through the `/router/identities/*` HTTP CRUD endpoints or direct edits of `.opencode.json`.

## Behavior changes vs. the TS router

| Was (TS router) | Is now (in-process bridge) |
|---|---|
| `opencode-router send …` CLI | `POST /router/send` |
| Bare `/send`, `/identities/*`, `/config/groups` HTTP paths | Under `/router/*`; bare paths return 404 |
| `autoBind: true` on `/send` | Rejected; explicit `POST /router/bind` required |
| `/dir` chat command | Unsupported — one process is pinned to one workspace |
| Per-peer `directory` field | Removed |
| `~/.openwork/opencode-router/opencode-router.db` | `bridge_sessions` / `bridge_allowlist` tables in opencode's existing DB |
| `~/.openwork/opencode-router/opencode-router.json` | `router` section of `.opencode.json` |
| `OPENCODE_ROUTER_HEALTH_PORT` | Bridge runs on the opencode API port |
| `OPENCODE_ENABLE_QUESTION_TOOL=1` env var | `router.questionMode = "interactive"` in `.opencode.json` |

### Conversation-owned flows

When the selected primary enables the `flow` tool, ordinary direct and external
bridge conversations can plan generated workflows or run existing immutable YAML
flows. The root binding remains stable while step sessions run. Progress and
completion are delivered by a run-lifetime subscription; input received after the
submitting turn finishes becomes durable boundary steering. `/stop` pauses the
flow; `/flow` reports state and `/flow resume` or `/flow terminate` controls it.
External command allowlists still apply; API/agent tool controls remain available.

Questions from child sessions route through their verified run-to-conversation
association. External widgets carry the actual requesting step session and a
stable logical question ID, so late replies can survive worker replacement. A
reply to another conversation is refused. Id-bearing steering is acknowledged
only after delivery has been committed, not merely accepted into the inbox.

External relays attach stable `sessionFlow` event identity/fencing metadata and
use `session.flow.*` events; standalone `flow.*` events retain their existing
meaning. Capability version 1 and explicit conversation admission prevent an old
or pooled worker from mistaking a completed parent turn for a completed run.
Existing standalone job steps cannot start new flows.

While a flow question is waiting, a button, an exact option/number, or `/answer`
answers it. Other prose and id-bearing batches are steering: the question closes
unanswered and the input is delivered at the same step's next safe interaction
boundary. This avoids a blocked question waiting on delivery that otherwise
would happen only at the next step. The delivery receipt follows committed input.

Flow-owned native buttons carry a bounded opaque question/option token, while
visible labels remain unchanged. A delayed button from an older question cannot
answer a newer question with the same label. Slack custom-modal replies preserve
their request identity as `questionRequestId`; ordinary non-flow questions retain
their legacy callback values. Native confirmation text uses labels or option
numbers, never the opaque identity.

### Conversation flow progress cards

Slack, Mattermost and Telegram keep one progress message per flow and recipient,
editing it as steps advance. The card shows the plan, active/waiting/failed steps,
agent names, iterations and elapsed time when available. Ordinary tool-progress
cards and interactive questions remain separate.

When an execution completes, fails or terminates, unvisited branches display as
skipped and unfinished attempts display as interrupted. These are presentation
states: skipped branches do not count as executed, and a failed run can still
resume its original pending work. Slack's native task statuses settle along with
the plan title, so an ended run does not keep a pending/running spinner.

Slack's native plan precedes its concise outcome within the card. Completion, failure,
termination and suspension also post a separate result message at the end of the
conversation, after the flow's questions and step narration, in the same peer or
thread. Compact results retain the concise human summary; full results use the run's
recorded output, bounded with explicit truncation. Result posting is independently
receipted: a failed post remains retryable even after the plan update succeeded. Recovery does not repost a receipted result or
append the stale outcome of an older resumed attempt.

`/verbosity compact` shows status and a concise final result; routine step output
stays out of the card. `/verbosity full` adds folded step output to the same card:

- Slack uses native plan/task cards, with structured output in a JSON code block.
  Apps that reject these blocks receive an editable text summary instead.
- Mattermost uses native collapsible blocks and always includes a text summary,
  so servers with `MmBlocksEnabled` disabled still show progress.
- Telegram uses expandable quotations with escaped, indented JSON and supported
  inline prose formatting. Link previews are disabled. Code blocks are not nested
  inside spoilers or quotations because Telegram's entity rules forbid that shape.

The live verbosity setting applies on the next progress update. With
`toolUpdatesEnabled: false`, routine intermediate updates are suppressed; failures,
waiting states and terminal outcomes remain visible. Long plans and outputs are
bounded with explicit omission/truncation notices; full output remains in the
persisted step sessions. Running edits are coalesced over two seconds, while
failure, waiting and terminal states flush promptly.

Card message identities and presentation state persist in SQLite or MySQL. A normal
restart edits the existing card; stale replay cannot regress its progress. A
transient platform error retries the same message, and a definite deleted-message
response permits a replacement. As with other bridge delivery, a crash after a
remote send succeeds but before its local receipt commits can duplicate that
first send: the platforms and local store do not share a transaction.

External relays retain their existing `session.flow.*` event delivery contract and
rendering responsibility. These changes do not alter flow execution, tool schemas,
LLM prompts, or standalone orchestrator progress.

### Session list continuation across connectors

Slack, Telegram and Mattermost render the continuation command after their native
table; plain-text and external adapters receive it in the reply text. The current
binding is pinned once on the first unfiltered page and does not repeat on later
pages. Search is performed before paging, including for sessions older than the
first page. Changing search or `--all` starts a new listing; continuation tokens
are tied to the project, filters and current binding. External peers remain
restricted to their own session even with `--all` or isolation disabled.

### Bridge language

Set `OPENCODE_BRIDGE_LOCALE=ru` on the process serving chat to use Russian
for progress cards, the `/agent` list and its active marker, question reminders,
text reply acknowledgements and numbered-choice instructions.
Other values use English. Agent names, commands, tool IDs and error details
are preserved. An external orchestrator controls its own button acknowledgements.

### Mattermost daemon questions

An ordinary daemon question signs its existing request UUID in the action
context as `mmq1.<uuid>`. The controller must verify it against the unique
daemon for that identity and deliver the selection through the request-bound
question endpoint. Deploy a compatible controller before relying on these
buttons. An old widget with a random nonce cannot be correlated with a pending
daemon question. Reply in the original thread or open a fresh question.
Managed flow choices and job buttons retain their existing formats.
