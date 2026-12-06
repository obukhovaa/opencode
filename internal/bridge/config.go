package bridge

import "strings"

// Config is the top-level configuration block hosted under the `router` key
// in .opencode.json. It is referenced by internal/config.Config.Router so the
// bridge boots when the operator opts in by adding this section.
//
// This file MUST NOT import internal/config — config imports bridge for this
// type, so the bridge package depends on config only via constructor
// arguments, never via import. Keeping config.go zero-dependency preserves
// that one-way import direction.
type Config struct {
	// QuestionMode controls how questions from the agent are surfaced on
	// chat: "interactive" renders platform-native UI (buttons/blocks),
	// "auto-reject" returns the default answer without prompting,
	// "disabled" suppresses the question flow entirely.
	QuestionMode string `json:"questionMode,omitempty"`

	// PermissionMode is how permission requests from the agent are handled
	// while routed via chat: "allow" auto-approves, "deny" auto-denies.
	// More modes may be added in future without a config break.
	PermissionMode string `json:"permissionMode,omitempty"`

	// ToolUpdatesEnabled controls whether the bridge surfaces tool
	// transition events ([tool] pending|running|completed) to the chat
	// surface. When false, only typing indicators and final agent
	// messages are emitted.
	ToolUpdatesEnabled bool `json:"toolUpdatesEnabled,omitempty"`

	// ToolUpdateVerbosity selects how tool activity reaches chat when
	// ToolUpdatesEnabled is true:
	//
	//   "compact" (default) — one progress card per agent run, edited in
	//       place: "Thinking..." at run start, then the running count of
	//       completed tool calls, the tool in flight, elapsed time, and
	//       any failure's one-line reason; a final edit closes it when
	//       the run ends. No per-tool-call messages. Arguments and result
	//       bodies stay out of chat; they're in the session store and the
	//       telemetry backend.
	//   "full" — one card per tool call with the argument summary on the
	//       call line and a truncated result body on completion. Useful
	//       when watching a single run closely, noisy in a long thread.
	//       "verbose" and "debug" are accepted as aliases.
	//
	// Unrecognised values resolve to "compact" (fail-safe to the quiet
	// option). Reviewers can flip this per-process at runtime with the
	// `/verbosity` chat command without editing config.
	ToolUpdateVerbosity string `json:"toolUpdateVerbosity,omitempty"`

	// Channels carries per-platform configuration and identity lists.
	Channels ChannelsConfig `json:"channels,omitempty"`

	// AgentPeerAllowlist is a forward-compat hook for restricting the
	// router_send agent tool to specific peers. NOT enforced in v1 (see
	// chat-bridge-agent-tool spec). Schema-defined but ignored at runtime.
	AgentPeerAllowlist []PeerRef `json:"agentPeerAllowlist,omitempty"`

	// QuestionNudgeIntervalSeconds is the idle gap after which the question
	// router re-posts a short "still waiting for your answer" status to the
	// bound peers of a session with an outstanding question, and the spacing
	// between subsequent nudges. It re-surfaces a question whose answer was
	// lost in transit (e.g. a misrouted bridge reply) instead of letting the
	// interactive step sit silent until the job's hard deadline.
	//   0  → use the built-in default (QuestionNudgeDefaultInterval)
	//   <0 → disable nudging entirely
	QuestionNudgeIntervalSeconds int `json:"questionNudgeIntervalSeconds,omitempty"`

	// QuestionNudgeMax caps how many nudges are sent for a single pending
	// question (so a walked-away reviewer can't be pinged forever).
	//   0  → use the built-in default (QuestionNudgeDefaultMax)
	//   <0 → unlimited (bounded in practice by the job deadline)
	QuestionNudgeMax int `json:"questionNudgeMax,omitempty"`

	// QueueAcknowledgementsEnabled controls whether the bridge sends an
	// in-place-editable acknowledgement to a sender whose inbound message
	// is enqueued behind an in-flight agent run. When true, the sender
	// receives a "⏳ queued" note that is edited as the queue drains and
	// resolved to "▶ Processing…" when the run starts. When false (the
	// default), messages queue silently as before. Adapters that do not
	// implement bridge.QueuedAcknowledger are silently skipped.
	QueueAcknowledgementsEnabled bool `json:"queueAcknowledgementsEnabled,omitempty"`

	// HeartbeatReminder controls the weekly heartbeat setup reminder a
	// daemon posts to direct-message chats whose heartbeat was never
	// turned on or off (openspec capability bridge-heartbeat). A *bool so
	// unset means on; false turns the reminder off for every chat of this
	// process. /heartbeat and scheduled beats are unaffected.
	HeartbeatReminder *bool `json:"heartbeatReminder,omitempty"`

	// IsolateExternalSessions keeps chat peers out of external
	// conversations. Each peer on the "external" channel is a separate
	// conversation, often of another tenant, while the chat session
	// commands (/sessions, /session <id-prefix>, /crons) work over every
	// session of the project. Unless false, those commands neither show
	// nor switch into a session of an external conversation's run — one
	// that holds a binding on the external channel, or shares its root
	// session with one that does (the step sessions of one flow run) —
	// except the caller's own current session. A *bool so unset means on,
	// as router_send keeps chat turns out of external conversations
	// unconditionally; false restores the unscoped commands.
	IsolateExternalSessions *bool `json:"isolateExternalSessions,omitempty"`
}

// HeartbeatReminderEnabled reports whether the heartbeat setup reminder
// is posted. A nil config or an unset field both mean on.
func (c *Config) HeartbeatReminderEnabled() bool {
	return c == nil || c.HeartbeatReminder == nil || *c.HeartbeatReminder
}

// ExternalSessionsIsolated reports whether chat session commands hide
// external-bound sessions. A nil config or an unset field both mean on.
func (c *Config) ExternalSessionsIsolated() bool {
	return c == nil || c.IsolateExternalSessions == nil || *c.IsolateExternalSessions
}

// ChannelsConfig holds per-platform channel sections.
type ChannelsConfig struct {
	Telegram   *TelegramChannelConfig   `json:"telegram,omitempty"`
	Slack      *SlackChannelConfig      `json:"slack,omitempty"`
	Mattermost *MattermostChannelConfig `json:"mattermost,omitempty"`
	External   *ExternalChannelConfig   `json:"external,omitempty"`
}

// TelegramChannelConfig configures the Telegram channel and its bot identities.
type TelegramChannelConfig struct {
	Enabled bool               `json:"enabled"`
	Bots    []TelegramIdentity `json:"bots,omitempty"`
}

// TelegramIdentity is a single Telegram bot identity.
type TelegramIdentity struct {
	DisableCommands bool   `json:"disableCommands,omitempty"`
	ID              string `json:"id"`
	Token           string `json:"token,omitempty"`
	Enabled         bool   `json:"enabled"`
	// Access is "private" or "public". In private mode the bot only
	// responds to peers in the allowlist; public mode accepts any peer
	// who messages the bot.
	Access          string `json:"access,omitempty"`
	PairingCodeHash string `json:"pairingCodeHash,omitempty"`
	GroupsEnabled   bool   `json:"groupsEnabled,omitempty"`
	// Inbound controls whether this identity's adapter opens its own
	// platform listener at Start. Values: "" (default → enabled),
	// "enabled", "disabled". When "disabled" the adapter skips its
	// listener goroutine but outbound (Send / Render) stays active —
	// used by orchestrator-mediated-inbound deployments where the
	// c2-agent orchestrator owns the single platform connection and
	// forwards each inbound to the right runner via HTTP.
	Inbound string `json:"inbound,omitempty"`
}

// SlackChannelConfig configures the Slack channel and its app identities.
type SlackChannelConfig struct {
	Enabled bool            `json:"enabled"`
	Apps    []SlackIdentity `json:"apps,omitempty"`
}

// SlackIdentity is a single Slack app identity (Socket Mode).
type SlackIdentity struct {
	ID            string `json:"id"`
	BotToken      string `json:"botToken,omitempty"`
	AppToken      string `json:"appToken,omitempty"`
	Enabled       bool   `json:"enabled"`
	GroupsEnabled bool   `json:"groupsEnabled,omitempty"`
	// DisableCommands prevents built-in chat commands from running on this Slack identity.
	DisableCommands bool `json:"disableCommands,omitempty"`
	// Access is "private" or "public". In private mode the adapter only
	// accepts inbound from peers in PeerAllowlist (seeded into
	// bridge_allowlist at Service.Start). Default (empty or "public")
	// preserves today's accept-all behaviour. See spec:
	// slack-inbound-allowlist.
	Access string `json:"access,omitempty"`
	// PeerAllowlist is the static seed of authorised peer identifiers
	// for this Slack identity when Access == "private". Accepted shapes:
	// user IDs ("U…"), DM channel IDs ("D…"), or channel IDs ("C…").
	// Empty when Access is unset/public.
	PeerAllowlist []string `json:"peerAllowlist,omitempty"`
	// Inbound controls whether this identity's adapter opens its own
	// platform listener at Start. See TelegramIdentity.Inbound.
	Inbound string `json:"inbound,omitempty"`
}

// MattermostChannelConfig configures the Mattermost channel and its instance
// identities.
type MattermostChannelConfig struct {
	Enabled   bool                 `json:"enabled"`
	Instances []MattermostIdentity `json:"instances,omitempty"`
}

// MattermostIdentity is a single Mattermost server connection.
type MattermostIdentity struct {
	DisableCommands bool   `json:"disableCommands,omitempty"`
	ID              string `json:"id"`
	ServerURL       string `json:"serverUrl,omitempty"`
	AccessToken     string `json:"accessToken,omitempty"`
	Enabled         bool   `json:"enabled"`
	GroupsEnabled   bool   `json:"groupsEnabled,omitempty"`
	// Access is "private" or "public" — same semantics as
	// SlackIdentity.Access. See spec: mattermost-inbound-allowlist.
	Access string `json:"access,omitempty"`
	// PeerAllowlist is the static seed of authorised peer identifiers
	// (26-char user IDs or channel IDs) for this Mattermost identity
	// when Access == "private".
	PeerAllowlist []string `json:"peerAllowlist,omitempty"`
	// Inbound controls whether this identity's adapter opens its own
	// platform listener at Start. See TelegramIdentity.Inbound.
	Inbound string `json:"inbound,omitempty"`
}

// ExternalChannelConfig configures the "external" channel — a relay
// channel with no chat-platform connection of its own. Outbound
// messages/questions are POSTed to the orchestrator's
// /router/external/outbound endpoint, which fans them out over SSE to a
// non-chat consumer (e.g. c3). Inbound arrives exclusively via the
// orchestrator's existing forward-to-/router/inbound path, identical to
// every other channel's mediated-inbound mode — there is no
// external-specific inbound wiring.
type ExternalChannelConfig struct {
	Enabled   bool               `json:"enabled"`
	Consumers []ExternalIdentity `json:"consumers,omitempty"`
	// Commands lists the chat commands an external peer may run. Each
	// external peer is one end user's conversation, so the default is only
	// what that user needs to control its own run: stop and reset. A known
	// command off the list is refused with a reply. An alias counts as the
	// command it stands for. Unset or empty means the default.
	Commands []string `json:"commands,omitempty"`
}

// DefaultExternalCommands is the external channel's command allowlist when
// router.channels.external.commands is unset or empty.
var DefaultExternalCommands = []string{"abort", "reset"}

// commandAliases maps each chat-command alias to the command it runs.
var commandAliases = map[string]string{
	"stop":   "abort",
	"cancel": "abort",
	"new":    "reset",
}

// CanonicalCommand returns the command name that cmd stands for: trimmed,
// lower-cased, without a leading "/", and with an alias resolved to its
// command ("stop" → "abort").
func CanonicalCommand(cmd string) string {
	cmd = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd), "/"))
	if c, ok := commandAliases[cmd]; ok {
		return c
	}
	return cmd
}

// ExternalCommandAllowed reports whether a peer on the external channel
// may run cmd: whether CanonicalCommand(cmd) is on
// router.channels.external.commands, or on DefaultExternalCommands when
// that is unset or empty. Nil-safe.
func (c *Config) ExternalCommandAllowed(cmd string) bool {
	list := DefaultExternalCommands
	if c != nil && c.Channels.External != nil && len(c.Channels.External.Commands) > 0 {
		list = c.Channels.External.Commands
	}
	want := CanonicalCommand(cmd)
	for _, entry := range list {
		if CanonicalCommand(entry) == want {
			return true
		}
	}
	return false
}

// ExternalIdentity is a single external relay consumer (e.g. "c3").
type ExternalIdentity struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
	// RelayURL / RelayCredential mirror the orchestrator's binding-registrar
	// URL/credential. cmd/serve.go prefers these when set and falls back to
	// OPENCODE_BRIDGE_REGISTRAR_URL/_PASSWORD otherwise, so a consumer
	// configured purely through `.opencode.json` or
	// POST /router/identities/external is deliverable without the env vars
	// being present.
	RelayURL        string `json:"relayUrl,omitempty"`
	RelayCredential string `json:"relayCredential,omitempty"`
}

// Inbound-mode values for SlackIdentity.Inbound / TelegramIdentity.Inbound /
// MattermostIdentity.Inbound. Empty string is treated as InboundEnabled to
// preserve existing config compatibility.
const (
	InboundEnabled  = "enabled"
	InboundDisabled = "disabled"
)

// Tool-update verbosity values for Config.ToolUpdateVerbosity.
const (
	// ToolUpdateVerbosityCompact emits one progress card per run,
	// edited in place.
	ToolUpdateVerbosityCompact = "compact"
	// ToolUpdateVerbosityFull emits one card per tool call with
	// argument and result detail.
	ToolUpdateVerbosityFull = "full"
)

// NormalizeToolUpdateVerbosity canonicalises a verbosity value
// (trimmed, lower-cased). ok reports whether the input named a known
// mode; an empty input is a valid request for the default, so it
// returns (compact, true). Unknown values return (compact, false) so
// callers can fail safe to the quiet mode AND warn about the typo.
func NormalizeToolUpdateVerbosity(v string) (mode string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return ToolUpdateVerbosityCompact, true
	case ToolUpdateVerbosityCompact:
		return ToolUpdateVerbosityCompact, true
	case ToolUpdateVerbosityFull, "verbose", "debug":
		// "verbose" and "debug" are the words people reach for when they
		// mean "show me everything"; accept them rather than WARN and
		// silently hand back the quiet mode.
		return ToolUpdateVerbosityFull, true
	default:
		return ToolUpdateVerbosityCompact, false
	}
}

// ToolVerbosity resolves the configured tool-update verbosity, applying
// the compact default. Returns compact for a nil receiver.
func (c *Config) ToolVerbosity() string {
	if c == nil {
		return ToolUpdateVerbosityCompact
	}
	mode, _ := NormalizeToolUpdateVerbosity(c.ToolUpdateVerbosity)
	return mode
}

// IsInboundDisabled reports whether the given inbound-mode value disables
// the adapter's listener goroutine. Centralised here so every adapter
// applies the same parsing rule.
func IsInboundDisabled(mode string) bool {
	return mode == InboundDisabled
}

// HasTokenBearingFields reports whether the config contains any token-bearing
// field that warrants 0o600 mode on the .opencode.json file. Used by
// config.UpdateCfgFile to decide whether to force-tighten the file mode on
// write. Returns false for a nil receiver.
func (c *Config) HasTokenBearingFields() bool {
	if c == nil {
		return false
	}
	if t := c.Channels.Telegram; t != nil {
		for i := range t.Bots {
			if t.Bots[i].Token != "" {
				return true
			}
		}
	}
	if s := c.Channels.Slack; s != nil {
		for i := range s.Apps {
			if s.Apps[i].BotToken != "" || s.Apps[i].AppToken != "" {
				return true
			}
		}
	}
	if m := c.Channels.Mattermost; m != nil {
		for i := range m.Instances {
			if m.Instances[i].AccessToken != "" {
				return true
			}
		}
	}
	if e := c.Channels.External; e != nil {
		for i := range e.Consumers {
			if e.Consumers[i].RelayCredential != "" {
				return true
			}
		}
	}
	return false
}

// AnyChannelEnabled reports whether at least one channel has at least one
// enabled identity. Used by cmd/serve.go to decide whether to instantiate
// the orchestrator. Returns false for a nil receiver.
func (c *Config) AnyChannelEnabled() bool {
	if c == nil {
		return false
	}
	if t := c.Channels.Telegram; t != nil && t.Enabled {
		for i := range t.Bots {
			if t.Bots[i].Enabled {
				return true
			}
		}
	}
	if s := c.Channels.Slack; s != nil && s.Enabled {
		for i := range s.Apps {
			if s.Apps[i].Enabled {
				return true
			}
		}
	}
	if m := c.Channels.Mattermost; m != nil && m.Enabled {
		for i := range m.Instances {
			if m.Instances[i].Enabled {
				return true
			}
		}
	}
	if e := c.Channels.External; e != nil && e.Enabled {
		for i := range e.Consumers {
			if e.Consumers[i].Enabled {
				return true
			}
		}
	}
	return false
}
