package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	slackgo "github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/markdown"
	"github.com/opencode-ai/opencode/internal/logging"
)

// Constants matching the TS bridge.
const (
	// MaxTextLength is Slack's per-message text cap.
	MaxTextLength = 39_000

	// MaxFileSize is Slack's files.uploadV2 limit (1 GiB). Larger
	// attachments are rejected pre-upload.
	MaxFileSize int64 = 1 * 1024 * 1024 * 1024

	// MarkdownPayloadBudget is Slack's documented cumulative character
	// cap across ALL `markdown`-type blocks in one chat.postMessage
	// payload. Exceeding it produces a blocks_too_long-class API error.
	MarkdownPayloadBudget = 12_000

	// MarkdownBlockTarget is the target size (in runes) of each
	// individual `markdown` block. Chosen as a sub-limit well under any
	// theoretical per-block cap, keeping each block a reasonably sized,
	// independently renderable chunk of markdown.
	MarkdownBlockTarget = 3_000

	// MaxBlocksPerMessage is Slack's absolute ceiling on blocks per
	// message (shared across all block types, not just `markdown`).
	// Enforced defensively here so a future change to the budget/target
	// constants above can never silently exceed it.
	MaxBlocksPerMessage = 50
)

// markdownTruncationMarker is appended to the last emitted `markdown`
// block when outbound text exceeds MarkdownPayloadBudget. Italic prose so
// it is visually distinct from agent-authored content.
const markdownTruncationMarker = markdown.TruncationMarker

// Identity configures one Slack app identity.
type Identity struct {
	ID            string
	BotToken      string // xoxb-...
	AppToken      string // xapp-... (Socket Mode app-level token)
	GroupsEnabled bool   // accept messages in public/private channels (not just DMs); spec calls this out as per-identity
	// Access is "private" or "public" (default). In private mode the
	// adapter gates inbound against the bridge_allowlist table for this
	// identity. See spec: slack-inbound-allowlist.
	Access string
	// Inbound controls whether Start opens the Socket Mode connection.
	// bridge.InboundDisabled skips the listener goroutine entirely;
	// outbound Send / Render / interactive-question posting remain
	// active. Used by orchestrator-mediated-inbound deployments. Empty
	// or bridge.InboundEnabled keeps today's behaviour.
	Inbound string
}

// AccessPrivate is the Identity.Access value that enables per-peer
// inbound gating. Empty or any other string is treated as public.
const AccessPrivate = "private"

// Options bundles construction-time knobs. Tests use APIURL +
// HTTPClient to point the REST surface at an httptest.Server; production
// callers leave them blank.
type Options struct {
	APIURL     string
	HTTPClient *http.Client
	MediaDir   string
	// Allowlisted is consulted at the inbound entry points when the
	// identity's Access == "private". Adapters that receive a nil
	// callback in private mode treat the bot as public and log warn
	// once at startup — they MUST NOT silently drop all inbound.
	Allowlisted bridge.AllowlistChecker
}

// Adapter is the bridge.Adapter implementation for one Slack app identity.
type Adapter struct {
	id        Identity
	mediaDir  string
	allowlist bridge.AllowlistChecker

	api    *slackgo.Client
	socket *socketmode.Client

	mu        sync.Mutex
	started   atomic.Bool
	stopping  atomic.Bool
	botUserID atomic.Value // string; set by Start (AuthTest)
	cancel    context.CancelFunc
	inbound   atomic.Value // chan<- bridge.Inbound

	statusVal     atomic.Value // string
	lastError     atomic.Value // string
	lastInboundAt atomic.Int64
	lastFailureAt atomic.Int64

	// markdownBlocksUnsupported is a sticky, per-Adapter-instance latch:
	// once a chat.postMessage call rejects `markdown` blocks with a
	// block-related API error, this identity's workspace/app is treated
	// as incapable of rendering them for the rest of the adapter's
	// lifetime, and Send skips straight to the plain-text path. This is
	// a workspace/app-level capability, not per-message state, so unlike
	// lastError/lastFailureAt it is never reset.
	markdownBlocksUnsupported atomic.Bool
	flowBlocksUnsupported     atomic.Bool

	// fileBaseURL overrides the URL prefix for file_private downloads.
	// Tests set this so the adapter fetches from their mock server.
	fileBaseURL atomic.Value // string

	// toolCardsOnce lazy-initialises the tool-call → message reference
	// cache used by RichRenderer.Render to coalesce a tool's call+result
	// into a single chat.update'd message. See bridge-tool-render-native.
	toolCardsOnce  sync.Once
	toolCardsCache *toolCardCache
}

// toolCards returns the adapter's lazily-initialised tool-card cache.
func (a *Adapter) toolCards() *toolCardCache {
	a.toolCardsOnce.Do(func() {
		a.toolCardsCache = newToolCardCache()
	})
	return a.toolCardsCache
}

// New constructs a Slack adapter. Bot token is required; app token is
// required UNLESS Identity.Inbound == bridge.InboundDisabled (orchestrator-
// mediated mode where outbound is the only responsibility — Socket Mode
// connection lives on the orchestrator side, not here).
func New(id Identity, opts Options) (*Adapter, error) {
	bot := strings.TrimSpace(id.BotToken)
	app := strings.TrimSpace(id.AppToken)
	if bot == "" {
		return nil, errors.New("slack: bot token is required")
	}
	if app == "" && !bridge.IsInboundDisabled(id.Inbound) {
		return nil, errors.New("slack: app token is required")
	}

	clientOpts := []slackgo.Option{slackgo.OptionAppLevelToken(app)}
	if opts.APIURL != "" {
		clientOpts = append(clientOpts, slackgo.OptionAPIURL(opts.APIURL))
	}
	if opts.HTTPClient != nil {
		clientOpts = append(clientOpts, slackgo.OptionHTTPClient(opts.HTTPClient))
	}
	api := slackgo.New(bot, clientOpts...)
	// Socket Mode client wraps the REST client and inherits its options.
	smc := socketmode.New(api)

	a := &Adapter{
		id:        id,
		mediaDir:  opts.MediaDir,
		allowlist: opts.Allowlisted,
		api:       api,
		socket:    smc,
	}
	a.statusVal.Store("disabled")
	a.lastError.Store("")
	a.botUserID.Store("")
	if id.Access == AccessPrivate && opts.Allowlisted == nil {
		// Fail-open guard: a private identity without a checker would
		// otherwise drop every inbound. One warn-level breadcrumb is
		// enough — the operator sees it at boot.
		logging.Warn("slack: private mode set but no allowlist checker — treating as public",
			"identity", id.ID)
	}
	return a, nil
}

// Channel implements bridge.Adapter.
func (a *Adapter) Channel() string { return "slack" }

// Identity implements bridge.Adapter.
func (a *Adapter) Identity() string { return a.id.ID }

// InboundActive implements bridge.AdapterInboundActiver. Returns
// false when the identity is configured with `inbound: "disabled"`
// (orchestrator-mediated mode) — the bridge service uses this to
// skip the per-identity GET_LOCK, which is unnecessary when no
// Socket Mode listener will open and BREAKS multi-runner-on-same-
// identity that mediated-inbound was designed to enable.
func (a *Adapter) InboundActive() bool {
	return !bridge.IsInboundDisabled(a.id.Inbound)
}

// IsDirectPeer implements bridge.DirectPeerChecker: a DM channel
// (D-prefix) without a thread ts.
func (a *Adapter) IsDirectPeer(_ context.Context, peerID string) bool {
	p := ParsePeerID(peerID)
	return p.ThreadTS == "" && IsDM(p.ChannelID)
}

// Status implements bridge.Adapter.
func (a *Adapter) Status() bridge.AdapterStatus {
	return bridge.AdapterStatus{
		Status:        getString(&a.statusVal),
		LastError:     getString(&a.lastError),
		LastInboundAt: a.lastInboundAt.Load(),
		LastFailureAt: a.lastFailureAt.Load(),
	}
}

// SetBotUserID injects the bot's Slack user ID. Tests use this to skip
// the AuthTest round-trip; production code lets Start populate it.
func (a *Adapter) SetBotUserID(id string) { a.botUserID.Store(id) }

// BotUserID returns the bot's resolved Slack user ID (or "" before Start).
func (a *Adapter) BotUserID() string { return getString(&a.botUserID) }

// SetFileBaseURL overrides the URL prefix used for downloading inbound
// files. Tests point this at their mock server.
func (a *Adapter) SetFileBaseURL(base string) {
	a.fileBaseURL.Store(strings.TrimRight(base, "/"))
}

// API returns the underlying *slackgo.Client. Production callers don't
// need this; tests use it to drive bound HTTP fixtures.
func (a *Adapter) API() *slackgo.Client { return a.api }

// Start implements bridge.Adapter. AuthTest is called first to learn the
// bot's user ID; then the Socket Mode connection runs in its own
// goroutine. Start returns immediately after the goroutine is launched.
//
// When Identity.Inbound == bridge.InboundDisabled the listener goroutines
// are skipped entirely: no AuthTest round-trip, no Socket Mode connect.
// Outbound paths (Send, SendInteractive*) keep working because they only
// depend on the REST client + bot token, which New already wired.
func (a *Adapter) Start(ctx context.Context, inbound chan<- bridge.Inbound) error {
	if !a.started.CompareAndSwap(false, true) {
		return errors.New("slack: adapter already started")
	}
	a.inbound.Store(inbound)

	if bridge.IsInboundDisabled(a.id.Inbound) {
		a.statusVal.Store("running")
		logging.Info("slack: inbound disabled — Socket Mode listener skipped; outbound active",
			"identity", a.id.ID)
		return nil
	}

	// AuthTest reveals the bot user ID we need for own-message + mention
	// filtering. Tests inject via SetBotUserID before Start to skip this.
	if a.BotUserID() == "" {
		resp, err := a.api.AuthTestContext(ctx)
		if err == nil && resp != nil {
			a.botUserID.Store(resp.UserID)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.statusVal.Store("running")

	// Socket Mode dispatch goroutine. Reads from a.socket.Events and
	// fans into a.dispatchEvent. Errors from the lib's reconnect loop are
	// logged; the lib itself reconnects per the chat-bridge spec ("Socket
	// Mode handshake retries and reconnects MUST rely on the library's
	// built-in behavior rather than re-implementing in-process retry
	// logic"). When runCtx is cancelled the lib's Run() returns.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logging.Error("slack: dispatch goroutine panicked",
					"identity", a.id.ID, "panic", r)
			}
		}()
		for {
			select {
			case <-runCtx.Done():
				return
			case ev, ok := <-a.socket.Events:
				if !ok {
					return
				}
				a.dispatchSocketModeEvent(runCtx, ev)
			}
		}
	}()

	// Run the Socket Mode client (blocking until disconnect). Wrapped in
	// its own goroutine so Start can return after kickoff.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logging.Error("slack: Socket Mode Run panicked",
					"identity", a.id.ID, "panic", r)
			}
		}()
		if err := a.socket.RunContext(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			logging.Warn("slack: Socket Mode Run returned",
				"identity", a.id.ID, "err", err)
		}
	}()
	return nil
}

// Stop cancels the Socket Mode connection. Idempotent.
func (a *Adapter) Stop() error {
	if !a.stopping.CompareAndSwap(false, true) {
		return nil
	}
	if a.cancel != nil {
		a.cancel()
	}
	a.statusVal.Store("disabled")
	return nil
}

// SendInteractiveQuestion implements bridge.InteractiveQuestionSender —
// renders the question as a Slack `chat.postMessage` with an actions
// block (one button per choice). The button's `value` field carries the
// callback payload; when the reviewer clicks, Socket Mode delivers a
// `block_actions` envelope that handleInteractiveCallback parses.
func (a *Adapter) SendInteractiveQuestion(ctx context.Context, peer bridge.PeerRef, prompt string, choices []bridge.QuestionChoice) (string, error) {
	parsed := ParsePeerID(peer.PeerID)
	if parsed.ChannelID == "" {
		return "", ErrInvalidPeerID
	}
	if len(choices) == 0 {
		return "", errors.New("slack: SendInteractiveQuestion requires at least one choice")
	}

	// Slack's block-kit Section requires text.text to have >=1 char when
	// markdown-typed. Agents sometimes emit `question` tool calls with
	// only `options` populated (question text goes into a preceding
	// `router_send` greeting), which would otherwise trigger Slack's
	// `invalid_blocks` and silently drop back to text-numbered rendering.
	textBlock := slackgo.NewTextBlockObject(slackgo.MarkdownType, defaultQuestionPrompt(prompt), false, false)
	header := slackgo.NewSectionBlock(textBlock, nil, nil)

	buttons := make([]slackgo.BlockElement, 0, len(choices))
	for i, c := range choices {
		btnID := fmt.Sprintf("router_q_%d", i)
		btnText := slackgo.NewTextBlockObject(slackgo.PlainTextType, c.Label, false, false)
		btn := slackgo.NewButtonBlockElement(btnID, c.Value, btnText)
		buttons = append(buttons, btn)
	}
	actions := slackgo.NewActionBlock("router_question", buttons...)

	blocks := []slackgo.Block{header, actions}
	if choices[0].Custom {
		blocks = append(blocks, customAnswerHintBlock())
	}
	opts := []slackgo.MsgOption{slackgo.MsgOptionBlocks(blocks...)}
	if parsed.ThreadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(parsed.ThreadTS))
	}
	_, ts, err := a.api.PostMessageContext(ctx, parsed.ChannelID, opts...)
	if err != nil {
		return "", fmt.Errorf("slack: SendInteractiveQuestion: %w", err)
	}
	// Mutation guard: only echo the resolved composite peer-id when the
	// bind STARTED channel-only AND the post is on a channel (not DM).
	// When the bind was already composite (e.g. "C123|<thread_ts>"), the
	// post uses MsgOptionTS(threadTS) and lands INSIDE that thread; the
	// returned `ts` is the new MESSAGE'S ts (different from the thread
	// ts) — mutating to that would BREAK subsequent inbound routing
	// because the reviewer's reply arrives keyed by the THREAD ts, not
	// the message ts. See bridge-question-binding-anchoring scenario
	// "Subsequent question in the same thread is a no-op for the binding".
	if parsed.ThreadTS != "" || IsDM(parsed.ChannelID) {
		return "", nil
	}
	resolved := FormatPeerID(Peer{ChannelID: parsed.ChannelID, ThreadTS: ts})
	return resolved, nil
}

// MultiSelectMaxOptions is Slack's documented upper bound for the
// multi_static_select element's options list. Prompts with more
// choices fall back to a numbered-text render that accepts a typed
// comma-separated reply (parseQuestionAnswers handles it).
const MultiSelectMaxOptions = 50

// SendInteractiveMultiSelect implements bridge.InteractiveMultiSelectSender.
// Renders a `Multiple = true` question as a Slack Block Kit message with
// a multi_static_select element + Apply button. The reviewer toggles
// selections in the menu; on Apply, Slack delivers a `block_actions`
// envelope whose state holds the selected option list — the adapter's
// callback handler reads it and pushes a comma-separated inbound for the
// bridge's parseQuestionAnswers to consume.
//
// When len(choices) > MultiSelectMaxOptions, returns ErrTooManyOptions
// so the router falls back to the numbered-text path.
func (a *Adapter) SendInteractiveMultiSelect(ctx context.Context, peer bridge.PeerRef, prompt string, choices []bridge.QuestionChoice) (string, error) {
	parsed := ParsePeerID(peer.PeerID)
	if parsed.ChannelID == "" {
		return "", ErrInvalidPeerID
	}
	if len(choices) == 0 {
		return "", errors.New("slack: SendInteractiveMultiSelect requires at least one choice")
	}
	if len(choices) > MultiSelectMaxOptions {
		return "", ErrTooManyOptions
	}

	// Same empty-prompt guard as SendInteractiveQuestion — see comment there.
	textBlock := slackgo.NewTextBlockObject(slackgo.MarkdownType, defaultQuestionPrompt(prompt), false, false)
	header := slackgo.NewSectionBlock(textBlock, nil, nil)

	options := make([]*slackgo.OptionBlockObject, 0, len(choices))
	for _, c := range choices {
		label := slackgo.NewTextBlockObject(slackgo.PlainTextType, c.Label, false, false)
		options = append(options, slackgo.NewOptionBlockObject(c.Value, label, nil))
	}
	multi := slackgo.NewOptionsMultiSelectBlockElement(
		slackgo.MultiOptTypeStatic,
		slackgo.NewTextBlockObject(slackgo.PlainTextType, "Select options", false, false),
		"router_multi_select",
		options...,
	)
	applyBtn := slackgo.NewButtonBlockElement(
		"router_multi_apply",
		"submit",
		slackgo.NewTextBlockObject(slackgo.PlainTextType, "Apply", false, false),
	)
	actions := slackgo.NewActionBlock("router_multi", multi, applyBtn)

	blocks := []slackgo.Block{header, actions}
	if choices[0].Custom {
		blocks = append(blocks, customAnswerHintBlock())
	}
	opts := []slackgo.MsgOption{slackgo.MsgOptionBlocks(blocks...)}
	if parsed.ThreadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(parsed.ThreadTS))
	}
	_, ts, err := a.api.PostMessageContext(ctx, parsed.ChannelID, opts...)
	if err != nil {
		return "", fmt.Errorf("slack: SendInteractiveMultiSelect: %w", err)
	}
	// Same guard as SendInteractiveQuestion: only mutate when bind
	// started channel-only.
	if parsed.ThreadTS != "" || IsDM(parsed.ChannelID) {
		return "", nil
	}
	resolved := FormatPeerID(Peer{ChannelID: parsed.ChannelID, ThreadTS: ts})
	return resolved, nil
}

// ErrTooManyOptions signals the caller that the choice list exceeds
// Slack's multi-select widget capacity — the question router catches
// this and falls back to the numbered-text path.
var ErrTooManyOptions = errors.New("slack: too many options for multi_static_select widget")

// ResolveUserToDM implements bridge.Adapter. Slack user-id form (U-prefix)
// is resolved to a DM channel via conversations.open; D-prefix and C-prefix
// (channel) values pass through unchanged.
func (a *Adapter) ResolveUserToDM(ctx context.Context, peerID string) (string, error) {
	if !LooksLikeUserID(peerID) {
		return peerID, nil
	}
	ch, _, _, err := a.api.OpenConversationContext(ctx, &slackgo.OpenConversationParameters{
		Users: []string{peerID},
	})
	if err != nil {
		return "", fmt.Errorf("slack: conversations.open: %w", err)
	}
	if ch == nil || ch.ID == "" {
		return "", errors.New("slack: conversations.open returned empty channel")
	}
	return ch.ID, nil
}

// ResolveUserEmail implements bridge.UserEmailResolver via users.info. The
// email is only returned when the app holds the users:read.email scope;
// without it Slack answers the profile with an empty email and this
// returns ("", nil). Both workspace (U) and Enterprise Grid (W) user IDs
// are looked up; anything else (bot ids, junk) is not.
func (a *Adapter) ResolveUserEmail(ctx context.Context, userID string) (string, error) {
	if !authorIDPattern.MatchString(userID) {
		return "", nil
	}
	u, err := a.api.GetUserInfoContext(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("slack: users.info: %w", err)
	}
	if u == nil {
		return "", nil
	}
	return u.Profile.Email, nil
}

// dispatchSocketModeEvent handles one Socket Mode envelope. ack is always
// called (per the lib's contract); the inner Events API event is then
// classified into message / app_mention / other.
func (a *Adapter) dispatchSocketModeEvent(ctx context.Context, env socketmode.Event) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("slack: dispatchSocketModeEvent panic",
				"identity", a.id.ID, "panic", r)
		}
	}()

	// Acknowledge envelopes so Slack doesn't retry-storm.
	if env.Request != nil && (env.Type == socketmode.EventTypeEventsAPI || env.Type == socketmode.EventTypeInteractive) {
		_ = a.socket.Ack(*env.Request)
	}

	switch env.Type {
	case socketmode.EventTypeEventsAPI:
		apiEvent, ok := env.Data.(slackevents.EventsAPIEvent)
		if !ok || apiEvent.Type != slackevents.CallbackEvent {
			return
		}
		switch ev := apiEvent.InnerEvent.Data.(type) {
		case *slackevents.MessageEvent:
			a.handleMessageEvent(ctx, ev)
		case *slackevents.AppMentionEvent:
			a.handleAppMention(ctx, ev)
		}
	case socketmode.EventTypeInteractive:
		// block_actions click → synthesize an inbound carrying the
		// button's value so the bridge's QuestionRouter parses it as
		// a question reply.
		callback, ok := env.Data.(slackgo.InteractionCallback)
		if !ok {
			return
		}
		a.handleInteractiveCallback(ctx, callback)
	}
}

// handleInteractiveCallback converts a Slack `block_actions` click into
// a bridge.Inbound whose Text is the action's value (the question
// choice's canonical answer label). The bridge's QuestionRouter does
// the rest.
//
// Single-select (button): action.Value carries the answer.
// Multi-select (Apply button): the most recent multi_static_select
// state lives on callback.BlockActionState (or in the action's
// SelectedOptions field). We snapshot it as a comma-separated list and
// emit one inbound — the bridge's parseQuestionAnswers honours the same
// format as a comma-separated typed reply.
func (a *Adapter) handleInteractiveCallback(ctx context.Context, callback slackgo.InteractionCallback) {
	if callback.Type == slackgo.InteractionTypeViewSubmission {
		var meta CustomAnswerMetadata
		if json.Unmarshal([]byte(callback.View.PrivateMetadata), &meta) != nil || meta.PeerID == "" || callback.View.State == nil {
			return
		}
		answer := ""
		for _, actions := range callback.View.State.Values {
			if action, ok := actions["custom_answer"]; ok {
				answer = strings.TrimSpace(action.Value)
			}
		}
		if answer == "" || !a.isInboundAllowed(ctx, meta.PeerID, callback.User.ID, ParsePeerID(meta.PeerID).ChannelID) {
			return
		}
		a.pushInbound(ctx, bridge.Inbound{Peer: bridge.PeerRef{Channel: "slack", Identity: a.id.ID, PeerID: meta.PeerID}, QuestionRequestID: meta.RequestID, Text: answer, AuthorID: callback.User.ID, ReceivedAt: time.Now().UnixMilli(), Source: bridge.InboundSourceModal})
		return
	}
	if len(callback.ActionCallback.BlockActions) == 0 {
		return
	}
	action := callback.ActionCallback.BlockActions[0]
	value := action.Value
	// Multi-select Apply button: collect SelectedOptions from the message
	// state (the multi_static_select element's accumulated selection).
	if action.ActionID == "router_multi_apply" {
		selected := collectMultiSelectAnswers(callback)
		if len(selected) == 0 {
			// Nothing selected — silently ignore; reviewer can re-submit.
			return
		}
		value = strings.Join(selected, ", ")
	} else if action.ActionID == "router_multi_select" {
		// Toggle event for the multi-select widget — DO NOT emit an
		// inbound; wait for the Apply button. Slack delivers a
		// block_actions on every selection change but we coalesce into
		// the Apply press to give the reviewer one chance to revise.
		return
	}
	if value == "" {
		return
	}
	channel := callback.Channel.ID
	if channel == "" {
		return
	}
	// Thread context: only meaningful for channel peers (C-prefix). DMs
	// (D-prefix) don't have threads — the bound peer_id stays as the
	// flat D-channel id, so we MUST NOT append the message's ts here.
	// Without this guard the synthesized inbound's peer_id is
	// "D<id>|<ts>", which doesn't match the bound "D<id>"; the bridge
	// then routes the click to a fresh session and the QuestionRouter
	// can't reconcile the answer with its pending request.
	var peerID string
	if IsDM(channel) {
		peerID = FormatPeerID(Peer{ChannelID: channel})
	} else {
		threadTS := callback.Message.ThreadTimestamp
		if threadTS == "" {
			threadTS = callback.Message.Timestamp
		}
		peerID = FormatPeerID(Peer{ChannelID: channel, ThreadTS: threadTS})
	}

	a.pushInbound(ctx, bridge.Inbound{
		Peer: bridge.PeerRef{
			Channel:  "slack",
			Identity: a.id.ID,
			PeerID:   peerID,
		},
		Text:       value,
		AuthorID:   callback.User.ID,
		ReceivedAt: time.Now().UnixMilli(),
		// Button click: updateAnsweredWidget (below) rewrites the message
		// to "✓ Answered", so the question router must NOT send a second
		// acknowledgment.
		Source: bridge.InboundSourceButton,
	})

	// Replace the actionable widget with a confirmation. Inbound has
	// already been pushed; update failure is non-fatal — log warn and
	// move on. See spec: bridge-question-answered-widget-update.
	a.updateAnsweredWidget(ctx, callback, nativeChoiceDisplay(callback, value))
}

// updateAnsweredWidget rewrites the question message to drop its
// actions block and add a "✓ Answered: …" confirmation section.
// Selected labels for multi-select come from the comma-joined `value`
// the caller already produced for the inbound.
func (a *Adapter) updateAnsweredWidget(ctx context.Context, callback slackgo.InteractionCallback, value string) {
	if callback.Container.ChannelID == "" || callback.Container.MessageTs == "" {
		return
	}
	labels := splitMultiSelectValue(value)
	originalBlocks := callback.Message.Blocks.BlockSet
	fallback := callback.Message.Text
	newBlocks := buildAnsweredBlocks(originalBlocks, fallback, labels)
	_, _, _, err := a.api.UpdateMessageContext(ctx,
		callback.Container.ChannelID,
		callback.Container.MessageTs,
		slackgo.MsgOptionBlocks(newBlocks...),
	)
	if err != nil {
		logging.Warn("bridge: slack answered widget update failed",
			"channel", callback.Container.ChannelID,
			"ts", callback.Container.MessageTs,
			"err", err,
		)
	}
}

// splitMultiSelectValue splits the comma-joined Apply value back into
// labels; single-select inbounds carry one element.
func splitMultiSelectValue(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = append(out, strings.TrimSpace(value))
	}
	return out
}

// collectMultiSelectAnswers extracts the selected values from a multi-
// select widget's state attached to a block_actions callback. The
// state shape is callback.BlockActionState.Values[blockID][actionID]
// .SelectedOptions for multi_static_select. Returns the slice of
// canonical answer labels (Option.Value) in selection order; nil when
// no state OR no selection.
func collectMultiSelectAnswers(callback slackgo.InteractionCallback) []string {
	if callback.BlockActionState == nil {
		return nil
	}
	for _, blockState := range callback.BlockActionState.Values {
		if action, ok := blockState["router_multi_select"]; ok {
			out := make([]string, 0, len(action.SelectedOptions))
			for _, opt := range action.SelectedOptions {
				out = append(out, opt.Value)
			}
			return out
		}
	}
	return nil
}

// SetInbound stores the orchestrator's inbound channel. Tests use this
// to inject a synthetic channel before driving HandleMessageEvent /
// HandleAppMention; production code goes through Start instead.
func (a *Adapter) SetInbound(ch chan<- bridge.Inbound) {
	a.inbound.Store(ch)
}

// HandleMessageEvent is the test-driven entry point: tests construct
// a synthetic *slackevents.MessageEvent and call this directly. Production
// dispatch goes through dispatchSocketModeEvent.
func (a *Adapter) HandleMessageEvent(ctx context.Context, ev *slackevents.MessageEvent) {
	a.handleMessageEvent(ctx, ev)
}

// HandleAppMention is the test-driven entry point for app_mention events.
func (a *Adapter) HandleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) {
	a.handleAppMention(ctx, ev)
}

// handleMessageEvent processes a `message` Events API event. Per the spec,
// only DMs are routed automatically; channel messages require an explicit
// @mention (handled by handleAppMention).
func (a *Adapter) handleMessageEvent(ctx context.Context, ev *slackevents.MessageEvent) {
	if ev == nil || ev.Channel == "" {
		return
	}
	// Subtype filtering: skip bot/edits/joins, accept the empty subtype
	// (regular user message) and `file_share` (user attached a file).
	if ev.BotID != "" {
		return
	}
	if ev.SubType != "" && ev.SubType != "file_share" {
		return
	}
	if ev.User != "" && ev.User == a.BotUserID() {
		return
	}

	// Only DMs are routed automatically. Public/private channel messages
	// flow through handleAppMention.
	if !IsDM(ev.Channel) {
		return
	}

	peerID := FormatPeerID(Peer{ChannelID: ev.Channel, ThreadTS: ev.ThreadTimeStamp})
	if !a.isInboundAllowed(ctx, peerID, ev.User, ev.Channel) {
		logging.Info("slack: inbound dropped — not allowlisted",
			"identity", a.id.ID, "peer_id", peerID, "author_id", ev.User, "channel", ev.Channel)
		return
	}
	// MessageEvent's custom UnmarshalJSON normalises top-level fields
	// (including `files`) into ev.Message, even for regular messages.
	// See slackevents/inner_events.go's UnmarshalJSON.
	var files []slackgo.File
	if ev.Message != nil {
		files = ev.Message.Files
	}
	atts := a.downloadFiles(ctx, peerID, files)
	text := strings.TrimSpace(ev.Text)
	if text == "" && len(atts) == 0 {
		return
	}

	a.pushInbound(ctx, bridge.Inbound{
		Peer: bridge.PeerRef{
			Channel:  "slack",
			Identity: a.id.ID,
			PeerID:   peerID,
		},
		Text:        text,
		Attachments: atts,
		AuthorID:    ev.User,
		ReceivedAt:  time.Now().UnixMilli(),
		// Free-text DM/message: no widget feedback, so a typed answer to a
		// pending question gets an explicit acknowledgment downstream.
		Source: bridge.InboundSourceMessage,
	})
}

// handleAppMention processes an `app_mention` event — the bot is @-mentioned
// in a public or private channel. Per spec the bridge MUST forward these
// (provided the identity's groupsEnabled is true, or the spec defaults
// app_mentions to "always forward" since the mention is explicit consent).
// The TS bridge always forwards app_mentions; we follow.
func (a *Adapter) handleAppMention(ctx context.Context, ev *slackevents.AppMentionEvent) {
	if ev == nil || ev.Channel == "" {
		return
	}
	if ev.BotID != "" {
		return
	}
	if ev.User != "" && ev.User == a.BotUserID() {
		return
	}

	// app_mention has no SubType; treat it as a normal message. Thread
	// resolution: if ThreadTimeStamp is set, use it; otherwise the mention
	// IS the thread root and we use its own ts.
	rootTS := ev.ThreadTimeStamp
	if rootTS == "" {
		rootTS = ev.TimeStamp
	}
	peerID := FormatPeerID(Peer{ChannelID: ev.Channel, ThreadTS: rootTS})
	if !a.isInboundAllowed(ctx, peerID, ev.User, ev.Channel) {
		logging.Info("slack: app-mention dropped — not allowlisted",
			"identity", a.id.ID, "peer_id", peerID, "author_id", ev.User, "channel", ev.Channel)
		return
	}
	atts := a.downloadFiles(ctx, peerID, ev.Files)
	text := StripMention(ev.Text, a.BotUserID())
	if text == "" && len(atts) == 0 {
		return
	}

	a.pushInbound(ctx, bridge.Inbound{
		Peer: bridge.PeerRef{
			Channel:  "slack",
			Identity: a.id.ID,
			PeerID:   peerID,
		},
		Text:        text,
		Attachments: atts,
		AuthorID:    ev.User,
		ReceivedAt:  time.Now().UnixMilli(),
		// @-mention answer: no widget feedback, so it gets an explicit
		// acknowledgment downstream (see QuestionRouter.TryHandleQuestionReply).
		Source: bridge.InboundSourceAppMention,
	})
}

// isInboundAllowed reports whether an inbound from (peerID, authorID,
// channelID) is permitted. Public mode (default) always allows. Private
// mode with no checker fails-open (and logged warn at construction).
// Private mode with a checker tries the peer-id, then the author-id,
// then the channel-id in turn — matching whichever shape the operator
// chose for the allowlist seed.
func (a *Adapter) isInboundAllowed(ctx context.Context, peerID, authorID, channelID string) bool {
	if a.id.Access != AccessPrivate || a.allowlist == nil {
		return true
	}
	candidates := []string{peerID, authorID, channelID}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		ok, err := a.allowlist(ctx, c)
		if err != nil {
			logging.Warn("slack: allowlist lookup failed — failing closed",
				"identity", a.id.ID, "identifier", c, "err", err)
			return false
		}
		if ok {
			return true
		}
	}
	return false
}

// pushInbound forwards an Inbound onto the orchestrator's channel, with
// ctx-cancellation tolerance.
func (a *Adapter) pushInbound(ctx context.Context, in bridge.Inbound) {
	a.lastInboundAt.Store(in.ReceivedAt)
	ch := a.inboundChan()
	if ch == nil {
		return
	}
	bridge.SendInbound(ctx, ch, in)
}

func (a *Adapter) inboundChan() chan<- bridge.Inbound {
	v := a.inbound.Load()
	if v == nil {
		return nil
	}
	if ch, ok := v.(chan<- bridge.Inbound); ok {
		return ch
	}
	return nil
}

// downloadFiles fetches every inbound attachment. Returns the resulting
// bridge.Attachment slice; individual failures are logged and skipped.
func (a *Adapter) downloadFiles(ctx context.Context, peerID string, files []slackgo.File) []bridge.Attachment {
	if len(files) == 0 {
		return nil
	}
	out := make([]bridge.Attachment, 0, len(files))
	for _, f := range files {
		url := f.URLPrivateDownload
		if url == "" {
			url = f.URLPrivate
		}
		if url == "" || f.ID == "" {
			continue
		}
		// Rewrite to the test base URL if configured. Slack file URLs
		// look like https://files.slack.com/... — tests can swap them
		// for an httptest endpoint by setting SetFileBaseURL.
		if base := getString(&a.fileBaseURL); base != "" {
			// Use base + "/file/" + fileID as the canonical mock path.
			url = base + "/file/" + f.ID
		}
		att, err := a.downloadOne(ctx, peerID, url, f)
		if err != nil {
			logging.Warn("slack: file download failed",
				"identity", a.id.ID, "peer", peerID, "file", f.ID, "err", err)
			continue
		}
		out = append(out, att)
	}
	return out
}

func (a *Adapter) downloadOne(ctx context.Context, peerID, url string, f slackgo.File) (bridge.Attachment, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return bridge.Attachment{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.id.BotToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return bridge.Attachment{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return bridge.Attachment{}, fmt.Errorf("slack: download %s: %d %s", f.ID, resp.StatusCode, string(body))
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return bridge.Attachment{}, err
	}
	filename := f.Name
	if filename == "" {
		filename = "file-" + f.ID
	}
	att := bridge.Attachment{
		FileName: filename,
		MimeType: f.Mimetype,
		Content:  data,
	}
	if a.mediaDir != "" {
		if err := os.MkdirAll(a.mediaDir, 0o700); err != nil {
			return att, fmt.Errorf("slack: media dir: %w", err)
		}
		path := filepath.Join(a.mediaDir, f.ID+"-"+filename)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return att, fmt.Errorf("slack: write attachment: %w", err)
		}
		att.FilePath = path
	}
	return att, nil
}

// Send implements bridge.Adapter. Channel-only peers (C... or G... without
// thread ts) return ResolvedPeer = "<channel>|<ts>" on first post so the
// orchestrator can mutate the binding to channel+thread form.
func (a *Adapter) Send(ctx context.Context, out bridge.Outbound) bridge.SendResult {
	peer := ParsePeerID(out.Peer.PeerID)
	if peer.ChannelID == "" {
		return bridge.SendResult{Err: ErrInvalidPeerID}
	}

	// Prepend the mention FIRST so it lands inside the rendered content
	// (blocks or plain text) rather than being a separate, unstyled
	// prefix — see the double-mention-prepend regression test.
	text := bridge.PrependMentionIfMissing(out.Mention, bridge.PrependToolHeader(out.ToolHeader, out.Text))

	// Text part first.
	resolved := ""
	if text != "" {
		ts, err := a.sendText(ctx, peer, text)
		if err != nil {
			a.recordFailure(err)
			return bridge.SendResult{Err: fmt.Errorf("slack postMessage: %w", err)}
		}
		// On the first outbound to a channel-only peer, surface the
		// returned ts so the orchestrator can rewrite the binding's
		// peer_id to channel+thread form. We only do this when no
		// thread ts was supplied (DM-form peers don't need rewriting).
		if peer.ThreadTS == "" && !IsDM(peer.ChannelID) && ts != "" {
			resolved = FormatPeerID(Peer{ChannelID: peer.ChannelID, ThreadTS: ts})
		}
	}

	// Attachments.
	for _, att := range out.Attachments {
		if int64(len(att.Content)) > MaxFileSize {
			err := fmt.Errorf("slack: attachment %q exceeds %d byte limit", att.FileName, MaxFileSize)
			a.recordFailure(err)
			return bridge.SendResult{Err: err}
		}
		filename := att.FileName
		if filename == "" {
			filename = "attachment"
		}
		params := slackgo.UploadFileParameters{
			Filename: filename,
			Reader:   bytes.NewReader(att.Content),
			FileSize: len(att.Content),
			Channel:  peer.ChannelID,
		}
		if peer.ThreadTS != "" {
			params.ThreadTimestamp = peer.ThreadTS
		}
		_, err := a.api.UploadFileContext(ctx, params)
		if err != nil {
			a.recordFailure(err)
			return bridge.SendResult{Err: fmt.Errorf("slack uploadFile: %w", err)}
		}
	}

	return bridge.SendResult{Delivered: true, ResolvedPeer: resolved}
}

// sendText posts the text part of an outbound message. It prefers
// Block Kit `markdown` blocks — real GFM rendering, chunked to Slack's
// 12,000-character cumulative budget across all `markdown` blocks in one
// payload — over the legacy mrkdwn `text` field. The top-level `text`
// field is still set alongside the blocks: Slack uses it as the
// notification/accessibility fallback (it is not shown in the message
// body when `blocks` is present), so it carries the rune-truncated plain
// text rather than the full markdown content.
//
// If blocks are rejected by a block-related Slack API error (see
// isBlockError), this identity's markdownBlocksUnsupported latch is set
// and the SAME send is retried once via the plain-text path before
// returning. Once latched, subsequent calls skip the blocks attempt
// entirely. A truncation performed by markdown.BuildBlockChunks is
// expected, user-visible (via the marker) behavior, not an error — it
// never triggers the plain-text fallback.
func (a *Adapter) sendText(ctx context.Context, peer Peer, text string) (string, error) {
	// Slack counts MaxTextLength in characters, not bytes. Slicing at a
	// byte boundary that lands mid-codepoint produces invalid UTF-8 that
	// the API can reject and renders as the replacement character. Cap
	// by rune so the cut always lands on a codepoint boundary.
	fallback := truncateRunes(text, MaxTextLength)

	if a.markdownBlocksUnsupported.Load() {
		return a.postPlainText(ctx, peer, fallback)
	}

	chunks, _ := markdown.BuildBlockChunks(text, MarkdownPayloadBudget, MarkdownBlockTarget, markdownTruncationMarker)
	if len(chunks) == 0 {
		return a.postPlainText(ctx, peer, fallback)
	}
	if len(chunks) > MaxBlocksPerMessage {
		chunks = chunks[:MaxBlocksPerMessage]
	}
	blocks := make([]slackgo.Block, 0, len(chunks))
	for _, c := range chunks {
		blocks = append(blocks, slackgo.NewMarkdownBlock("", c))
	}

	opts := []slackgo.MsgOption{
		slackgo.MsgOptionBlocks(blocks...),
		slackgo.MsgOptionText(fallback, false),
	}
	if peer.ThreadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(peer.ThreadTS))
	}
	_, ts, err := a.api.PostMessageContext(ctx, peer.ChannelID, opts...)
	if err == nil {
		return ts, nil
	}
	if !isBlockError(err) {
		return "", err
	}

	// Only an unambiguous block-capability rejection latches: an
	// ambiguous error (e.g. invalid_arguments, which Slack also returns
	// for unrelated reasons like a bad channel or timestamp) self-heals
	// on its own — the next Send simply tries blocks again, costing at
	// most one extra API call if it really was block-related. Latching
	// on an ambiguous error would permanently downgrade formatting for
	// this identity because of a failure that may have nothing to do
	// with block support.
	if isBlockCapabilityError(err) && a.markdownBlocksUnsupported.CompareAndSwap(false, true) {
		logging.Warn("bridge: slack markdown blocks rejected, falling back to plain text",
			"identity", a.id.ID, "err", err)
	}
	return a.postPlainText(ctx, peer, fallback)
}

// postPlainText posts text via the legacy mrkdwn `text` field only — no
// blocks. Used both for the sticky post-latch path and the one-time
// retry after a block-related API rejection.
func (a *Adapter) postPlainText(ctx context.Context, peer Peer, text string) (string, error) {
	opts := []slackgo.MsgOption{slackgo.MsgOptionText(text, false)}
	if peer.ThreadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(peer.ThreadTS))
	}
	_, ts, err := a.api.PostMessageContext(ctx, peer.ChannelID, opts...)
	return ts, err
}

// isBlockError reports whether err looks like a Slack API rejection of
// the message's Block Kit blocks, as opposed to an unrelated failure
// (e.g. channel_not_found). slack-go surfaces API errors as
// SlackErrorResponse, whose Error() is just the bare API error code, so
// case-insensitive substring matching against the known block-related
// codes is sufficient. Matching is deliberately broad — it includes
// invalid_arguments, which Slack also returns for many non-block
// reasons (bad channel, bad timestamp, ...) — because this predicate
// only gates the one-time plain-text RETRY for the current send, not
// the sticky latch: a false positive here just costs one extra
// plain-text send this time, which is always safe; a false negative
// just retries the blocks path again on the next Send. See
// isBlockCapabilityError for the narrower predicate that gates the
// sticky latch.
func isBlockError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{
		"invalid_blocks",
		"invalid_block",
		"blocks_too_long",
		"invalid_arguments",
		"msg_blocks_too_long",
		"invalid_block_id",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// isBlockCapabilityError reports whether err unambiguously indicates
// that this Slack workspace/app cannot use Block Kit `markdown` blocks
// at all, as opposed to a merely block-shaped but potentially unrelated
// error. Deliberately narrower than isBlockError: it excludes
// invalid_arguments, which Slack also returns for reasons that have
// nothing to do with block support (bad channel, bad ts, ...) — setting
// the sticky markdownBlocksUnsupported latch on such an ambiguous error
// would permanently downgrade formatting for this identity because of
// an unrelated failure. Only an error code that Slack documents as
// specifically about block content/shape justifies paying that
// permanent cost.
func isBlockCapabilityError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{
		"invalid_blocks",
		"invalid_block",
		"blocks_too_long",
		"msg_blocks_too_long",
		"invalid_block_id",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func (a *Adapter) recordFailure(err error) {
	if err == nil {
		return
	}
	a.lastError.Store(redactToken(err.Error(), a.id.BotToken))
	a.lastFailureAt.Store(time.Now().UnixMilli())
}

func getString(v *atomic.Value) string {
	if v == nil {
		return ""
	}
	s, _ := v.Load().(string)
	return s
}

// redactToken replaces the bot token in s with "<redacted>".
func redactToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<redacted>")
}

// truncateRunes returns s capped to maxRunes codepoints. Cutting a
// UTF-8 string at a byte index can land mid-codepoint and produce
// invalid UTF-8; counting runes guarantees the cut is at a codepoint
// boundary. No ellipsis is appended — the Slack post is rendered as-is.
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// Compile-time assertions: Adapter implements bridge.QueuedAcknowledger
// and bridge.MessageEditor.
var (
	_ bridge.QueuedAcknowledger = (*Adapter)(nil)
	_ bridge.MessageEditor      = (*Adapter)(nil)
)

// SendEditable posts a plain-text message to the peer and returns a token
// encoding the channel ID and message ts for subsequent in-place edits.
// Token format: channelID + "\x00" + ts (null-separated; neither field contains null bytes).
func (a *Adapter) SendEditable(ctx context.Context, peer bridge.PeerRef, text string) (bridge.EditableMessageToken, error) {
	parsed := ParsePeerID(peer.PeerID)
	if parsed.ChannelID == "" {
		return "", ErrInvalidPeerID
	}
	opts := []slackgo.MsgOption{slackgo.MsgOptionText(text, false)}
	if parsed.ThreadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(parsed.ThreadTS))
	}
	_, ts, err := a.api.PostMessageContext(ctx, parsed.ChannelID, opts...)
	if err != nil {
		a.recordFailure(err)
		return "", fmt.Errorf("slack: SendEditable: %w", err)
	}
	return parsed.ChannelID + "\x00" + ts, nil
}

// EditMessage replaces the text of the message identified by token
// (the value returned by SendEditable) via chat.update.
func (a *Adapter) EditMessage(ctx context.Context, _ bridge.PeerRef, token bridge.EditableMessageToken, text string) error {
	parts := strings.SplitN(token, "\x00", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("slack: EditMessage: invalid token %q", token)
	}
	_, _, _, err := a.api.UpdateMessageContext(ctx, parts[0], parts[1], slackgo.MsgOptionText(text, false))
	if err != nil {
		return fmt.Errorf("slack: EditMessage: %w", err)
	}
	return nil
}

// SendQueuedAck posts a queued-acknowledgement message to the peer and returns
// a token for subsequent in-place edits. position is 1-based (1 = "you're next").
func (a *Adapter) SendQueuedAck(ctx context.Context, peer bridge.PeerRef, position int) (bridge.QueueAckToken, error) {
	tok, err := a.SendEditable(ctx, peer, bridge.QueueAckText(position))
	if err != nil {
		return "", fmt.Errorf("slack: SendQueuedAck: %w", err)
	}
	return tok, nil
}

// UpdateQueuedAck edits the queued-ack message identified by token in-place.
// Pass position == 0 to resolve the ack ("▶ Processing…").
func (a *Adapter) UpdateQueuedAck(ctx context.Context, peer bridge.PeerRef, token bridge.QueueAckToken, position int) error {
	text := bridge.ResolvedAckText
	if position != 0 {
		text = bridge.QueueAckText(position)
	}
	if err := a.EditMessage(ctx, peer, token, text); err != nil {
		return fmt.Errorf("slack: UpdateQueuedAck: %w", err)
	}
	return nil
}

func nativeChoiceDisplay(callback slackgo.InteractionCallback, value string) string {
	if !bridge.IsFlowQuestionValue(strings.TrimSpace(strings.Split(value, ",")[0])) {
		return value
	}
	if callback.BlockActionState != nil {
		for _, state := range callback.BlockActionState.Values {
			if selected, ok := state["router_multi_select"]; ok {
				labels := []string{}
				for _, option := range selected.SelectedOptions {
					labels = append(labels, option.Text.Text)
				}
				if len(labels) > 0 {
					return strings.Join(labels, ", ")
				}
			}
		}
	}
	if len(callback.ActionCallback.BlockActions) > 0 && callback.ActionCallback.BlockActions[0].Text.Text != "" {
		return callback.ActionCallback.BlockActions[0].Text.Text
	}
	return "selection recorded"
}
