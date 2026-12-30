// Package bridge implements the in-process chat-platform bridge for opencode.
//
// The bridge connects opencode to external chat platforms (Telegram, Slack,
// Mattermost), routing inbound messages to per-session agent runs and fanning
// agent output back to bound peers. It replaces the prior out-of-process
// openwork-router Node bridge that talked to opencode via HTTP/SSE loopback.
//
// High-level pieces:
//
//   - One Adapter implementation per chat platform under internal/bridge/<platform>/.
//   - A binding store (bridge_sessions, bridge_allowlist) implemented in
//     internal/bridge/store.go on top of sqlc-generated SQLite / MySQL queries.
//   - A per-sessionId dispatch goroutine that owns agent.Run invocation and
//     parts-event demultiplexing for one bound session at a time.
//   - HTTP routes mounted under /router/* on the existing opencode API mux.
//   - A router_send agent tool (registered conditionally) for in-process
//     outbound message delivery from inside an agent turn.
//
// The bridge starts iff config.Get().Router != nil and at least one channel
// has at least one enabled identity. Otherwise it stays silently disabled and
// the rest of opencode is unaffected.
package bridge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/opencode-ai/opencode/internal/daemonmode"
)

// PrependMentionIfMissing returns `mention + " " + text` UNLESS text
// already starts with the mention (ignoring leading whitespace).
// Adapters call this on the first outbound for a binding so the
// reviewer gets exactly one ping — the auto-injected interactive
// step prompt (`interactiveStructuredOutputPrompt` in
// internal/llm/prompt) tells the agent to start its first message
// with the mention, AND the bridge's binding state machine sets
// `Outbound.Mention` on the first send. Both fire, so the
// unconditional `mention + " " + text` prepend that adapters used
// pre-v0.11.x produced doubled mentions like `@alice @alice Hi!`.
//
// Empty mention → returns text unchanged.
// Empty text + mention → returns mention only (no trailing space).
func PrependMentionIfMissing(mention, text string) string {
	if mention == "" {
		return text
	}
	trimmed := strings.TrimLeft(text, " \t")
	if strings.HasPrefix(trimmed, mention) {
		return text
	}
	if text == "" {
		return mention
	}
	return mention + " " + text
}

// PrependToolHeader puts an intermediate message's tool-name header
// (Outbound.ToolHeader) on its own line above text. Chat adapters call it
// before PrependMentionIfMissing, so the mention lands ahead of the header.
//
// Empty header → returns text unchanged.
func PrependToolHeader(header, text string) string {
	if header == "" {
		return text
	}
	return header + "\n" + text
}

// Attachment is the bridge-local file-attachment value type. It mirrors
// internal/Attachment field-for-field — the orchestrator service
// translates between the two at the agent.Run boundary. This indirection
// exists because internal/config imports internal/bridge for the bridge.Config
// type used under .opencode.json's "router" key; any transitive import of
// internal/config from internal/bridge (e.g. via internal/message → db →
// config) would create a package import cycle.
type Attachment struct {
	FilePath string `json:"filePath,omitempty"`
	FileName string `json:"fileName,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Content  []byte `json:"content,omitempty"`
}

// PeerRef identifies a chat-platform peer that a session may be bound to.
//
// Channel is "telegram", "slack", or "mattermost". Identity is the
// configured identity ID within that channel (e.g. "default"). PeerID is the
// platform-specific destination identifier — see internal/bridge/adapter.go
// for per-platform formats. Mention, when set, is the platform-native ping
// handle prefixed to the first outbound message for this binding only.
type PeerRef struct {
	Channel  string `json:"channel"`
	Identity string `json:"identity"`
	PeerID   string `json:"peerId"`
	Mention  string `json:"mention,omitempty"`
}

// BoundPeer is a PeerRef annotated with the binding's provenance: which
// session bound it and when it was last touched. The router_send tool
// description surfaces both so an agent can judge whether a bound peer is
// relevant to its own run before reusing it — in shared-DB deployments the
// snapshot spans every run's bindings, including stale ones left behind by
// killed runner pods (GENAI-186).
type BoundPeer struct {
	PeerRef
	// SessionID is the opencode session that owns the binding; empty for
	// an orphaned binding (its session row was garbage-collected).
	SessionID string `json:"sessionId,omitempty"`
	// UpdatedAt is the binding row's last-touch time in Unix seconds
	// (bind, re-bind, or peer-id thread mutation).
	UpdatedAt int64 `json:"updatedAt,omitempty"`
}

// SendInbound transfers the daemon admission reservation across both native
// adapter queues. A message received while draining goes through dispatch as
// an unreserved message so the peer gets the temporary-restart reply.
func SendInbound(ctx context.Context, ch chan<- Inbound, in Inbound) {
	in.DaemonAdmissionReserved = daemonmode.Enabled() && daemonmode.Process.Start()
	select {
	case ch <- in:
	case <-ctx.Done():
		if in.DaemonAdmissionReserved {
			daemonmode.Process.Done()
		}
	}
}

// Inbound is the normalized representation of a chat-platform message
// received from any adapter. Adapters do per-platform parsing (mention
// extraction, file download, from_bot filtering) then push Inbound values
// onto the orchestrator's inbound channel.
type Inbound struct {
	AttachmentAccepted  func()       `json:"-"`
	AttachmentReceiptID string       `json:"-"`
	AttachmentFailed    func()       `json:"-"`
	AttachmentAnswered  func(string) `json:"-"`
	// AttachmentReservation follows the in-memory bytes between owners. The
	// concrete reservation is private to the service and releases at most once.
	AttachmentReservation interface{ Release() } `json:"-"`
	MessageID             string                 `json:"-"` // Original messages[].id after internal normalization.
	AttachmentDelivered   func()                 `json:"-"`
	BatchSize             int                    `json:"-"`

	// DaemonAdmissionReserved transfers the adapter or HTTP handler's reservation to
	// the consumer before acknowledging an inbound with 202.
	DaemonAdmissionReserved bool `json:"-"`

	// QuestionRequestID identifies a native custom-modal reply; opaque buttons carry their identity in Text.
	QuestionRequestID string       `json:"questionRequestId,omitempty"`
	Peer              PeerRef      `json:"peer"`
	Text              string       `json:"text,omitempty"`
	Attachments       []Attachment `json:"attachments,omitempty"`
	// Messages is a batch of messages, each with a sender-assigned id, sent
	// in place of Text and Attachments (POST /router/inbound rejects a body
	// that carries both). On an interactive session the batch enters the
	// session's inbox as one unit; a one-item file batch may answer a question. Every id is
	// acknowledged once it reaches the agent (DeliveryAcker).
	Messages []InboundMessage `json:"messages,omitempty"`
	// AuthorID is the platform-reported author of the message (used in
	// channel/thread contexts where a single binding row can receive
	// messages from multiple users; the attribution prefix uses AuthorID
	// rather than the binding's peer_id).
	AuthorID string `json:"authorId,omitempty"`
	// ReceivedAt is the unix-millis timestamp at which the adapter
	// received the message (used for /router/health lastInboundAt).
	ReceivedAt int64 `json:"receivedAt,omitempty"`
	// Command, when set, is the parsed chat-command name without the
	// leading slash (e.g. "model", "session"). Empty for non-command
	// inbound. The orchestrator dispatches commands in-process via
	// direct service calls.
	Command string `json:"command,omitempty"`
	// CommandArgs is the remainder of the message after the command name,
	// if Command is set.
	CommandArgs string `json:"commandArgs,omitempty"`
	// Source classifies how the adapter produced this inbound (see the
	// InboundSource* constants). The question router reads it to decide
	// whether the transport already gave the reviewer visual feedback —
	// a button click self-renders a "✓ Answered" widget, so no extra
	// acknowledgment is sent — versus a typed/custom answer, which gets
	// none otherwise and so is acknowledged explicitly. Empty when the
	// producing adapter (or an older orchestrator, over /router/inbound)
	// didn't set it; treated as "unknown", which SUPPRESSES the extra ack
	// so an unstamped button click is never double-acknowledged.
	Source string `json:"source,omitempty"`
	// MessageIDs lists the ids of the Messages batch this inbound was
	// joined from, set in process when a batch is queued as one prompt for
	// the session's dispatcher so a stop can name what it dropped. Never
	// decoded from /router/inbound.
	MessageIDs []string `json:"-"`
	// Heartbeat marks a scheduled heartbeat turn the bridge queued itself
	// (openspec capability bridge-heartbeat). It is set only in-process by
	// the heartbeat scheduler and is never decoded from /router/inbound.
	Heartbeat *HeartbeatTurn `json:"-"`
}

// InboundMessage is one entry of Inbound.Messages.
type InboundMessage struct {
	// ID is the sender's id for the message, echoed back in the delivery
	// acknowledgement. Required.
	ID string `json:"id"`
	// Text or attachments (or both) supply the item content.
	Text        string       `json:"text,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Input       *Inbound     `json:"-"` // Per-item admission and reservation ownership.
	Replay      bool         `json:"-"`
}

// HeartbeatTurn carries what the dispatcher needs to run a heartbeat turn
// quietly and record its outcome.
type HeartbeatTurn struct {
	// At is the beat's wall-clock time, shown in the report header.
	At time.Time
	// Model, when set, runs the beat on that model instead of the agent's
	// own.
	Model string
	// Manual marks a beat a person asked for (/heartbeat now, or the
	// heartbeat tool's now). It waits behind a busy session like a
	// message does; a scheduled beat goes back to the scheduler instead.
	Manual bool
	// Next is the next_beat_at the scheduler stored when it queued this
	// beat. A scheduled beat that loses its session puts the row back on
	// the schedule only while next_beat_at still holds this value, so a
	// concurrent /heartbeat change is never undone.
	Next time.Time
}

// InboundSource classifies how a reviewer's inbound was produced. It rides
// on Inbound.Source (JSON `source`) across the /router/inbound wire so the
// orchestrator-mediated path and the daemon (adapter-owned) path agree on
// whether an explicit answer acknowledgment is warranted.
const (
	// InboundSourceButton is a question-UI block-actions button click. The
	// adapter/orchestrator already rewrote the message to "✓ Answered", so
	// the question router does NOT send a separate acknowledgment.
	InboundSourceButton = "button"
	// InboundSourceModal is a custom-answer modal submit (view_submission).
	// No widget confirmation is rendered for it, so it IS acknowledged.
	InboundSourceModal = "modal"
	// InboundSourceMessage is a free-text DM / channel-thread message. No
	// widget feedback exists for it, so a typed answer IS acknowledged.
	InboundSourceMessage = "message"
	// InboundSourceAppMention is an @-mention of the bot in a channel. Like
	// a plain message, a typed answer via mention IS acknowledged.
	InboundSourceAppMention = "appmention"
	// InboundSourceNotice is automatic context the sending client produced,
	// not words a person typed (a screen-change notice, for example). It is
	// never a question's answer: the router skips every question-reply path
	// for it, whatever its text or QuestionRequestID holds, keeps it out of
	// the buffer a new question is answered from, and holds it while a
	// question is pending until that question is settled. The source is
	// named by the caller and never inferred from the text.
	InboundSourceNotice = "notice"
)

// AnswerWasAcknowledgedByTransport reports whether the transport that
// produced this inbound already gave the reviewer visible confirmation of
// their answer (today: only the interactive button, which self-renders a
// "✓ Answered" widget). When true the question router skips its own
// acknowledgment to avoid double feedback. Unknown/empty Source returns
// true (conservative: suppress the extra ack rather than risk double-acking
// an unstamped button click from an older orchestrator).
func (in Inbound) AnswerWasAcknowledgedByTransport() bool {
	switch in.Source {
	case InboundSourceModal, InboundSourceMessage, InboundSourceAppMention:
		return false
	default:
		// InboundSourceButton, InboundSourceNotice (never an answer, so
		// nothing to acknowledge) and any unknown/empty value.
		return true
	}
}

// Outbound is the normalized representation of an outbound message the
// orchestrator hands to an adapter for delivery. One Outbound value is
// produced per (peer, message) pair during fan-out — the orchestrator
// resolves multi-peer sessions to N Outbound values before dispatching
// adapters in parallel.
type Outbound struct {
	Peer PeerRef
	// Text is the message itself, without the tool names of ToolHeader.
	Text        string
	Attachments []Attachment
	// RelayText, when non-empty, replaces Text in SendBySessionID for a peer
	// that takes run progress as state (ProgressRelayer, not MessageEditor).
	// Such a peer's consumer shows Text to an end user, so a Text that quotes
	// an internal error needs a version without it. Adapters do not read it.
	RelayText string
	// ToolHeader, when non-empty, is the "⌛ <tool names>" line of an
	// intermediate assistant message (one that ended in tool calls). Chat
	// adapters show it above Text with PrependToolHeader. The "external"
	// adapter leaves it out: the names are internal and its consumer shows
	// Text to an end user as is. An adapter that does not read this field
	// shows no tool names.
	ToolHeader string
	// Mention, when non-empty, is the platform-native ping prefix that
	// the orchestrator wants prepended to Text for this delivery only.
	// The orchestrator passes this through from the binding row's
	// mention_handle column on the first outbound for the binding and
	// nils it for subsequent outbounds (see chat-bridge-router-initiated
	// spec). The adapter does NOT decide whether to prepend.
	Mention string
	// Render, when non-nil, requests platform-native structured rendering
	// (Slack Block Kit, Telegram MarkdownV2, Mattermost attachments) via
	// the optional RichRenderer interface. When the destination adapter
	// does NOT satisfy RichRenderer, the bridge falls through to the
	// existing Text path verbatim — callers are REQUIRED to populate
	// Text as the plain-text fallback for minimal adapters. See
	// bridge-outbound-render-hint capability.
	Render *RenderHint
	// IsAck marks this outbound as an acknowledgement of a reviewer's
	// answer to a question (set by Service.replyToPeer's ack call site,
	// internal/bridge/service/question.go's maybeAckAnswer), as opposed
	// to a substantive agent message or a cron/run-failure notification
	// (both of which also route through replyToPeer but leave this
	// false). Slack, Mattermost, and Telegram never read this field —
	// only the "external" channel adapter does, to pick relay frame
	// kind "ack" vs "message" (bridge.Outbound carries no other signal
	// that would let it distinguish the two). Purely additive: adding
	// this field changes no existing adapter's behavior.
	IsAck bool
}

// SendResult reports the outcome of a single Adapter.Send call. Adapters
// MUST populate Delivered honestly — true means the platform API accepted
// the payload; false plus an Err means the platform rejected it. ResolvedPeer
// reports any platform-side resolution (e.g. Slack channel→thread mutation:
// the adapter returns the ts; Slack U-id→DM: the adapter returns the D-id).
// The orchestrator persists the resolved form back to bridge_sessions when
// appropriate.
type SendResult struct {
	Delivered    bool
	Err          error
	ResolvedPeer string
}

// AdapterStatus is the per-identity health snapshot reported via /router/health.
type AdapterStatus struct {
	// Status is one of "running", "degraded", "disabled", "error".
	Status string
	// LastError carries the most recent error message visible to operators.
	// Tokens MUST be redacted.
	LastError string
	// LastInboundAt is the unix-millis timestamp of the last received
	// inbound message, or 0 if none yet.
	LastInboundAt int64
	// LastFailureAt is the unix-millis timestamp of the last outbound
	// delivery failure, or 0 if none. Distinct from LastInboundAt so
	// transient delivery failures surface independently of inbound flow.
	LastFailureAt int64
	// BoundSessions is the count of active bridge_sessions rows for
	// this identity.
	BoundSessions int
}

// QuestionChoice is one option in a platform-native interactive
// question UI. Label is what the reviewer sees on the button; Value is
// the opaque callback payload the adapter forwards back when the
// reviewer clicks. The bridge's question router encodes the question's
// canonical answer label in Value for legacy questions; managed flow
// questions use a bounded opaque request/choice token decoded centrally.
type QuestionChoice struct {
	Label string
	Value string
	// Custom is a per-prompt flag replicated on every choice (the bridge's
	// question router sets it from `Prompt.IsCustomEnabled`). Adapters
	// read `choices[0].Custom` to decide whether to render the
	// "type your own answer" hint per bridge-question-custom-answer-hint.
	Custom bool
}

// AllowlistChecker reports whether the given peer / author / channel
// identifier is authorised for inbound on a given identity. Adapters
// receiving this callback consult it at the inbound entry point when
// their identity is configured for `access: "private"`. The Service
// implementation wires the callback to `Store.IsAllowlisted` for a
// specific (projectID, channel, identityID) triple.
//
// `identifier` is matched as an exact string against the
// `bridge_allowlist` table — callers MAY invoke it multiple times to
// check different shapes (e.g. peerID, then authorID, then channel-id
// prefix of a composite peer) per the per-adapter spec.
type AllowlistChecker func(ctx context.Context, identifier string) (bool, error)

// InteractiveQuestionSender is an OPTIONAL contract per-platform
// adapters MAY satisfy to render a question with platform-native UI
// (Slack interactive blocks, Telegram inline keyboards, etc).
//
// Adapters that don't satisfy this interface fall back to the
// numbered-text rendering. Adapters that DO satisfy it but fail at
// send time (missing scope, deprecated feature) MUST return an error
// — the bridge's question router catches it and retries with text.
//
// Returns the resolved peer-id of the posted message (e.g. Slack's
// "<channel>|<thread_ts>" when the message opens a new thread). The
// bridge service mutates the binding row's peer_id to this value so
// the reviewer's reply — which arrives keyed by the thread's
// composite peer-id — finds the original session instead of falling
// through resolveBinding's ErrNotFound branch and spawning a fresh
// coder session. Empty resolvedPeer means "no mutation needed"
// (e.g. Telegram chat-id stays stable).
type InteractiveQuestionSender interface {
	SendInteractiveQuestion(ctx context.Context, peer PeerRef, prompt string, choices []QuestionChoice) (resolvedPeer string, err error)
}

// AdapterInboundActiver is an OPTIONAL contract per-platform adapters
// MAY implement to report whether they open a platform listener at
// Start. Adapters in mediated-inbound mode (Identity.Inbound ==
// InboundDisabled) return false; the bridge service uses this to
// skip the per-identity lock acquisition.
//
// Adapters that don't implement this interface are treated as
// inbound-active (today's behaviour) — the lock is acquired and the
// listener may open at Start. This keeps the interface backwards
// compatible for callers (tests, future adapters) that don't need
// the gate.
type AdapterInboundActiver interface {
	// InboundActive reports whether this adapter will open a
	// platform listener at Start. When false, the bridge service
	// skips the per-identity GET_LOCK that prevents multi-process
	// Socket Mode collisions — moot when no listener opens.
	InboundActive() bool
}

// DirectPeerChecker is an OPTIONAL contract per-platform adapters MAY
// implement to report whether a binding's peer ID is a top-level direct
// message with one person: not a thread, not a channel, not a group
// chat. The heartbeat setup reminder (openspec capability
// bridge-heartbeat) is posted only to such peers, so it never lands in a
// shared channel or a thread the daemon was only @-mentioned in.
//
// Adapters that don't implement it get no reminder: the check fails
// closed. Slack, Mattermost and Telegram implement it.
type DirectPeerChecker interface {
	// IsDirectPeer reports whether peerID is a direct-message peer.
	// Implementations that must ask the platform return false on error.
	IsDirectPeer(ctx context.Context, peerID string) bool
}

// Adapter is the contract every per-platform implementation satisfies.
//
// The orchestrator constructs one Adapter per configured identity. Adapters
// run independently — failure or disconnect of one identity MUST NOT affect
// others. Every Adapter goroutine MUST wrap work in defer recover() so a
// panic in one identity cannot kill the opencode API server.
type Adapter interface {
	// Channel returns the platform name ("telegram", "slack", "mattermost").
	Channel() string

	// Identity returns the identity ID this adapter instance owns.
	Identity() string

	// Start connects to the platform and begins delivering inbound
	// messages onto the supplied channel. Start MUST return quickly —
	// long-running work (long-poll loops, WebSocket lifecycle) belongs in
	// background goroutines launched by Start. Stop is signalled by
	// context cancellation.
	Start(ctx context.Context, inbound chan<- Inbound) error

	// Send delivers an outbound message to the supplied peer. Adapters
	// MUST enforce per-platform size limits BEFORE attempting upload and
	// return a non-nil SendResult.Err in that case. ResolvedPeer is
	// populated when the adapter performed platform-side resolution
	// (Slack channel→thread, Slack U-id→DM, Mattermost root post capture).
	Send(ctx context.Context, out Outbound) SendResult

	// ResolveUserToDM resolves a user-id form to a DM channel form
	// (Slack U-id → D-id; Mattermost user-id → DM channel). Adapters
	// for which this distinction does not apply (Telegram) MUST return
	// the input peerID unchanged with a nil error.
	ResolveUserToDM(ctx context.Context, peerID string) (string, error)

	// Status returns the current health snapshot for this identity.
	Status() AdapterStatus
}

// UserEmailResolver is the optional capability an Adapter implements when
// the platform can map an inbound message's AuthorID to the author's email
// address (Slack users.info). The bridge uses it to attribute each turn's
// telemetry to the person who sent the message; adapters without it leave
// the raw AuthorID as the requester. Implementations return ("", nil) when
// the user exists but exposes no email (bots, missing scope on the profile).
type UserEmailResolver interface {
	ResolveUserEmail(ctx context.Context, userID string) (string, error)
}

// JobScopedAdapter is the optional capability an Adapter implements when
// its outbound frames carry the orchestrator's job identity, so the
// identity has to be rebound whenever the pod switches jobs.
//
// Per-Job pods never need it: they serve exactly one job and receive its
// identity as a boot-time env var. Pool pods do — one process serves many
// jobs over its lifetime, so the identity arrives per run in the POST
// /flow body and the bridge pushes it down here before the run starts.
// Adapters that don't stamp a job identity simply don't implement it.
//
// Implementations MUST be safe to call from any goroutine: the write
// comes from the flow runner while sends run on dispatcher and
// question-router goroutines.
type JobScopedAdapter interface {
	SetJobID(jobID string)
}

// QueueAckToken is the platform-native message identifier returned by
// QueuedAcknowledger.SendQueuedAck. It is an opaque string that is passed
// back to UpdateQueuedAck to edit the message in-place.
//
// Platform conventions:
//   - Telegram: string-encoded int message ID ("1234")
//   - Slack:    channelID + "\x00" + ts (both needed to call UpdateMessageContext)
//   - Mattermost: post ID (26-char string)
type QueueAckToken = string

// QueuedAcknowledger is an optional interface adapters may implement to
// send and in-place-edit queued-acknowledgement messages. Callers check
// with the ok-pattern and skip silently when not satisfied:
//
//	if ack, ok := adapter.(bridge.QueuedAcknowledger); ok { ... }
//
// UpdateQueuedAck position conventions:
//   - position > 0: queued; text reflects the ordinal (1 = "you're next")
//   - position == 0: sentinel for "run has started — resolve the ack"
//     (edit to "▶ Processing…" or equivalent)
//
// All three production adapters implement this interface. Test doubles
// that do not implement it behave as if QueueAcknowledgementsEnabled == false.
type QueuedAcknowledger interface {
	// SendQueuedAck sends the initial queued-ack message to peer and
	// returns a token for subsequent in-place edits. position is 1-based
	// (1 = "you're next").
	SendQueuedAck(ctx context.Context, peer PeerRef, position int) (QueueAckToken, error)

	// UpdateQueuedAck edits the message identified by token in-place.
	// Pass position == 0 to resolve the ack (run started).
	UpdateQueuedAck(ctx context.Context, peer PeerRef, token QueueAckToken, position int) error
}

// QueueAckText returns the chat text for a queued-acknowledgement message.
// position is 1-based: 1 means the message is next (only the current in-flight
// run is blocking it). position == 0 is the resolved sentinel; use ResolvedAckText.
func QueueAckText(position int) string {
	if position <= 1 {
		return "⏳ Your message is queued. I'll respond as soon as the current run finishes."
	}
	return fmt.Sprintf("⏳ Your message is queued — %d message(s) ahead. I'll respond once they finish.", position-1)
}

// ResolvedAckText is the text for the final in-place edit when the queued
// message's agent run begins. Displayed briefly before the agent's reply arrives.
const ResolvedAckText = "▶ Processing your message now…"

// EditableMessageToken is the platform-native identifier of a message
// posted through MessageEditor.SendEditable. Opaque to callers; passed
// back to EditMessage to change the message in place.
type EditableMessageToken = string

// MessageEditor is an optional interface adapters implement to post a
// plain-text message and later edit it in place. It is how one chat
// message can track something that changes over time — the per-run
// progress card at compact tool-update verbosity (see the chat-bridge
// spec, "Compact tool updates are one progress card per run, updated in
// place") — without posting a new message per change. Callers check
// with the ok-pattern and treat an adapter that lacks it as text-only:
//
//	if ed, ok := adapter.(bridge.MessageEditor); ok { ... }
//
// All three production adapters implement it; the external relay does
// not, since a relay frame has no notion of a message to edit; it takes
// the card's state through ProgressRelayer instead.
type MessageEditor interface {
	// SendEditable posts text to peer and returns a token for later
	// in-place edits.
	SendEditable(ctx context.Context, peer PeerRef, text string) (EditableMessageToken, error)

	// EditMessage replaces the text of the message identified by token.
	EditMessage(ctx context.Context, peer PeerRef, token EditableMessageToken, text string) error
}

// RunProgress is one state of a run's progress card in structured form.
// It is what a ProgressRelayer receives in place of the rendered card
// text, so a consumer that draws its own UI never parses the card.
type RunProgress struct {
	// Status is RunProgressRunning while the run is live, then
	// RunProgressOK, RunProgressError or RunProgressStopped at most once at
	// its end.
	Status string
	// ToolsDone counts completed tool calls, failed ones included.
	ToolsDone int
	// Failed counts completed tool calls that ended in an error.
	Failed int
	// Running counts tool calls currently in flight. Zero on a terminal
	// state.
	Running int
	// CurrentTool names the most recently started unfinished tool, or
	// is empty when none is in flight. Empty on a terminal state.
	CurrentTool string
	// CurrentToolDescription is the `description` argument of the call
	// CurrentTool names, flattened to one line and capped at 120 runes.
	// Empty when that call has no string description, when nothing is in
	// flight, and on a terminal state. No other argument is carried.
	CurrentToolDescription string
	// LastFailedTool and LastFailureReason describe the most recent
	// failure — the reason flattened to one line and rune-capped, as on
	// the card. Both are empty until a call fails. When several calls
	// fail between two states, Failed counts them all and these name
	// only the last, as the card does. The reason is the tool's own error
	// text; an adapter whose consumer is an end user does not pass it on.
	LastFailedTool    string
	LastFailureReason string
	// Elapsed is the run's wall-clock age at this state.
	Elapsed time.Duration
}

// RunProgress.Status values.
const (
	RunProgressRunning = "running"
	RunProgressOK      = "ok"
	RunProgressError   = "error"
	// RunProgressStopped ends a run whose turn the person stopped. It is
	// not a failure: nothing in the state names an error.
	RunProgressStopped = "stopped"
)

// ProgressRelayer is an optional interface adapters implement to receive
// the run progress card as structured state rather than as an edited
// chat message. It suits a relay with no message to edit, whose consumer
// renders progress itself. Callers check with the ok-pattern:
//
//	if pr, ok := adapter.(bridge.ProgressRelayer); ok { ... }
//
// An adapter that implements MessageEditor gets the rendered card through
// that and is not offered RunProgress. SendProgress receives every paced
// update of the run, starting with the "Thinking..." state and ending
// with one terminal state. In a run without a card (tool updates off, or
// full verbosity) the updates start at the first failed tool call, and a
// run with none sends nothing: such an adapter never gets tool cards or
// failure lines as text. Delivery is best-effort: a failed send is not
// retried, and a bridge stopped mid-run sends no terminal state, so a
// consumer treats the run's final reply as its authoritative end.
type ProgressRelayer interface {
	SendProgress(ctx context.Context, peer PeerRef, p RunProgress) error
}

// DeliveryAcker is an optional interface adapters implement to tell their
// peer which of its messages (Inbound.Messages ids) reached the agent.
// Callers check with the ok-pattern:
//
//	if da, ok := adapter.(bridge.DeliveryAcker); ok { ... }
//
// Chat adapters do not implement it: a chat message carries no id, so
// there is nothing to acknowledge. Delivery is best-effort; a sender that
// gets no acknowledgement re-sends, and the bridge skips the repeat and
// acknowledges it again.
type DeliveryAcker interface {
	SendDelivered(ctx context.Context, peer PeerRef, messageIDs []string) error
}

// Turn-stop outcomes, as TurnStopNotifier reports and POST /router/control
// answers them.
const (
	// StopOutcomeStopped: a run was cancelled and has ended.
	StopOutcomeStopped = "stopped"
	// StopOutcomeNothingRunning: no run was in flight and nothing was dropped.
	StopOutcomeNothingRunning = "nothing_running"
	// StopOutcomeStopping: the run was cancelled but had not ended when the
	// stop answered; the stopped frame follows when it does.
	StopOutcomeStopping = "stopping"
)

// TurnStopNotifier is an optional interface adapters implement to tell their
// peer that a turn stop it asked for has settled, after the last frame of the
// stopped run. Callers check with the ok-pattern:
//
//	if tn, ok := adapter.(bridge.TurnStopNotifier); ok { ... }
//
// Chat adapters do not implement it: a stop reaches the service only through
// POST /router/control, which the relay's orchestrator sends. Delivery is
// best-effort; the stop's HTTP answer carries the same outcome.
type TurnStopNotifier interface {
	// SendStopped reports the outcome of the stop requestID asked for, with
	// the ids of the inbound messages (Inbound.Messages) it dropped unread.
	// droppedMessageIDs may be empty.
	SendStopped(ctx context.Context, peer PeerRef, requestID, outcome string, droppedMessageIDs []string) error
}

// ReleaseAttachments is safe on non-HTTP input and on already-released copies.
func (in Inbound) ReleaseAttachments() {
	if in.AttachmentReservation != nil {
		in.AttachmentReservation.Release()
	}
}

// InputFailureNotifier carries a fixed machine-readable refusal without chat text.
type InputFailureNotifier interface {
	SendUndelivered(context.Context, PeerRef, []string) error
}

// DiscardAttachments ends an unpersisted item's ownership, allowing its retry.
func (in Inbound) DiscardAttachments() {
	if in.AttachmentFailed != nil {
		in.AttachmentFailed()
	}
	in.ReleaseAttachments()
}
