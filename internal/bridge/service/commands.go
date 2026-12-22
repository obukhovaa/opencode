package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/cron"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
	"github.com/opencode-ai/opencode/internal/session"
)

// CommandHandler is the contract chat-command implementations satisfy.
// Each handler is invoked synchronously from the dispatcher's inbound
// loop; the returned *CommandReply carries the chat-surface response.
// A nil reply (or one whose Text is empty AND Hint is nil) skips the
// reply. Long-running handlers MUST do work in a fresh goroutine
// rather than blocking the dispatcher.
//
// Reply.Text is the plain-text fallback; Reply.Hint is the optional
// structured render that rich-adapter-aware surfaces consume. Authors
// of new commands should ALWAYS populate Reply.Text for correctness on
// minimal adapters; Reply.Hint is opt-in for richer output. See
// bridge-command-render-native capability.
type CommandHandler func(ctx context.Context, in bridge.Inbound) *bridge.CommandReply

// replyText is a small helper for handlers that have no structured
// rendering — wraps a string as a text-only *CommandReply.
func replyText(text string) *bridge.CommandReply {
	return &bridge.CommandReply{Text: text}
}

// ChatCommands returns the chat-command surface the bridge exposes.
// Commands match the TS bridge's `bridge.ts` chat-command implementation
// minus /dir (workspace switching is not ported per the chat-bridge spec
// — one opencode process = one workspace).
//
// The returned map is keyed by command name (no leading slash). Handlers
// are stateless except for what's reachable via Service.
func (s *Service) ChatCommands() map[string]CommandHandler {
	return map[string]CommandHandler{
		"agent":     s.cmdAgent,
		"flow":      s.cmdFlow,
		"answer":    s.cmdFlowAnswer,
		"model":     s.cmdModel,
		"sessions":  s.cmdSessions,
		"session":   s.cmdSession,
		"rename":    s.cmdRename,
		"compact":   s.cmdCompact,
		"crons":     s.cmdCrons,
		"heartbeat": s.cmdHeartbeat,
		"reset":     s.cmdReset,
		"new":       s.cmdReset, // alias of /reset, matching the TUI's /new
		"abort":     s.cmdAbort,
		"stop":      s.cmdAbort, // alias of /abort: what users type to stop a run
		"cancel":    s.cmdAbort, // alias of /abort
		"pair":      s.cmdPair,
		"skip":      s.cmdSkip,
		"verbosity": s.cmdVerbosity,
		"help":      s.cmdHelp,
	}
}

// cmdAbort cancels any in-flight agent.Run on the current session and
// releases the busy lock. Use case: a subagent (`task` tool) calls an
// MCP tool that hangs forever — the parent run is wedged and the
// session won't accept new messages until aborted. Previously the
// reviewer had no way to recover without an HTTP POST to /session/<id>/abort
// or restarting opencode.
func (s *Service) cmdAbort(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	binding, err := s.resolveBinding(ctx, in.Peer)
	if err != nil {
		return replyText("Failed to resolve binding: " + err.Error())
	}
	if _, active := s.conversationFlow(ctx, binding.SessionID); active {
		in.CommandArgs = "cancel"
		return s.cmdFlow(ctx, in)
	}
	if s.app.ActiveAgent() == nil {
		return replyText("No active agent — nothing to abort.")
	}
	out := s.cancelSession(binding.SessionID)
	if !out.runCancelled && out.dropped == 0 && out.tasksKilled == 0 {
		return replyText(fmt.Sprintf("Session %s is not running anything to abort.",
			shortSessionID(binding.SessionID)))
	}
	var b strings.Builder
	if out.runCancelled {
		fmt.Fprintf(&b, "Aborted in-flight run on session %s.", shortSessionID(binding.SessionID))
	} else {
		fmt.Fprintf(&b, "Nothing was running on session %s.", shortSessionID(binding.SessionID))
	}
	if out.dropped > 0 {
		fmt.Fprintf(&b, " Dropped %d queued message(s).", out.dropped)
	}
	if out.tasksKilled > 0 {
		fmt.Fprintf(&b, " Stopped %d background task(s).", out.tasksKilled)
	}
	b.WriteString(" Send another message to continue.")
	return replyText(b.String())
}

// cmdAgent: list available agents or switch the active one.
// "/agent" (no args) → reply with the available list.
// "/agent coder" → switch active agent to "coder": the default for new
// sessions, and — when a session is bound here — the agent that session keeps
// across restarts. Refused while a run is in flight on the bound session:
// switching mid-run starts the next run under another agent while the first
// one is still alive.
func (s *Service) cmdAgent(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	args := strings.TrimSpace(in.CommandArgs)
	if args == "" {
		names := s.app.PrimaryAgentKeys
		title, activeLabel, empty := "Available agents", "active", "No primary agents registered."
		if russianBridge() {
			title, activeLabel, empty = "Доступные агенты", "активен", "Нет доступных агентов."
		}
		if len(names) == 0 {
			return replyText(empty)
		}
		active := s.app.ActiveAgentName()
		// Build both text fallback and structured hint.
		textLines := make([]string, len(names))
		items := make([]bridge.ListItem, len(names))
		for i, n := range names {
			marker := ""
			textMarker := ""
			if n == active {
				marker = activeLabel
				textMarker = " (" + activeLabel + ")"
			}
			textLines[i] = fmt.Sprintf("- %s%s", n, textMarker)
			items[i] = bridge.ListItem{Label: n, Marker: marker}
		}
		return &bridge.CommandReply{
			Text: title + ":\n" + strings.Join(textLines, "\n"),
			Hint: bridge.NewListHint(title, items, activeLabel),
		}
	}
	target := config.AgentName(args)
	// GetBinding, not resolveBinding: /agent in an unbound chat must not
	// allocate a session as a side effect.
	binding, err := s.store.GetBinding(ctx, s.projectID, in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID)
	bound := err == nil && binding.SessionID != ""
	if bound {
		if _, active := s.conversationFlow(ctx, binding.SessionID); active {
			return replyText("A flow owns this conversation; finish or terminate it before switching agents.")
		}
		if ag := s.app.ActiveAgent(); ag != nil && ag.IsSessionBusy(binding.SessionID) {
			return replyText(fmt.Sprintf("A run is in progress on session %s; /stop it first, then switch the agent.",
				shortSessionID(binding.SessionID)))
		}
	}
	if err := s.app.SetActiveAgent(target); err != nil {
		return replyText(fmt.Sprintf("Failed to set agent %q: %v", args, err))
	}
	stale := false
	if bound {
		// Compare-and-set against the value read here: a run starting on
		// this session stamps its agent too, and neither write may blindly
		// overwrite the other. One re-read lets the explicit choice win over
		// a stamp that landed in between.
		for attempt := 0; attempt < 2; attempt++ {
			prev := s.storedSessionAgent(ctx, binding.SessionID)
			// MySQL reports 0 rows affected for a no-op UPDATE, which
			// SetAgentNameIf cannot tell apart from a lost compare-and-set.
			if prev == string(target) {
				break
			}
			ok, err := s.app.Sessions.SetAgentNameIf(ctx, binding.SessionID, prev, string(target))
			if err != nil {
				logging.Warn("bridge: /agent could not persist the choice on the session",
					"session", binding.SessionID, "agent", args, "err", err)
				break
			}
			if ok {
				break
			}
			stale = attempt == 1
		}
	}
	body := fmt.Sprintf("Active agent: %s", args)
	if stale {
		body += fmt.Sprintf(" (this session's agent changed meanwhile and was kept; send /agent %s again to switch it)", args)
	}
	return &bridge.CommandReply{
		Text: body,
		Hint: bridge.NewStatusHint(body),
	}
}

// cmdModel: list available models or switch the active agent's model.
// "/model" → list supported models for the active agent's provider.
// "/model <id>" → call config.UpdateAgentModel for the active agent.
func (s *Service) cmdModel(_ context.Context, in bridge.Inbound) *bridge.CommandReply {
	args := strings.TrimSpace(in.CommandArgs)
	if args == "" {
		ids := make([]string, 0, len(models.SupportedModels))
		for id, m := range models.SupportedModels {
			if !m.Provider.AllowedInRuntime() {
				continue
			}
			ids = append(ids, string(id))
		}
		sort.Strings(ids)
		items := make([]bridge.ListItem, len(ids))
		for i, id := range ids {
			items[i] = bridge.ListItem{Label: id}
		}
		return &bridge.CommandReply{
			Text: "Models:\n" + strings.Join(ids, "\n"),
			Hint: bridge.NewListHint("Models", items, ""),
		}
	}
	id := models.ModelID(args)
	if m, ok := models.SupportedModels[id]; !ok {
		return replyText(fmt.Sprintf("Unknown model %q", args))
	} else if !m.Provider.AllowedInRuntime() {
		if models.DaemonProvider() == models.ProviderKimi {
			return replyText("Daemon inference requires a Kimi model.")
		}
		return replyText("Daemon inference requires a Bedrock model.")
	}
	active := s.app.ActiveAgentName()
	if err := config.UpdateAgentModel(active, id); err != nil {
		return replyText(fmt.Sprintf("Failed to update model: %v", err))
	}
	return replyText(fmt.Sprintf("Active model: %s (agent %s)", args, active))
}

// cmdSessions: list recent sessions. Truncates to top-10 by recency.
// IDs are shown as 8-char prefixes so the reviewer can type a short
// suffix into `/session <prefix>` to switch. The current binding's
// session is marked with `★` so the reviewer can tell which row is
// active without running `/session`.
//
// Filtering: empty placeholder sessions are hidden from the listing.
// `bridge.Service.Bind` creates a session row up-front via
// ensureSession so the FK constraint on bridge_sessions can be
// satisfied; if no inbound ever arrives, that row stays at
// MessageCount==0 with the default "chat-bridge" title. Hiding them
// keeps the listing focused on real conversations the reviewer has
// had — operators can still find them via the HTTP API. The current
// binding's session is ALWAYS shown even if empty (you should be able
// to see what `/session` reports for the row you're on).
//
// With router.isolateExternalSessions on, sessions of an external
// conversation's run — bound to an external peer, or sharing a root with
// one that is — are hidden too (see chatSessionVisible); the current
// binding's session still always shows. A caller on the external channel
// sees only its current session.
func (s *Service) cmdSessions(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args, err := parseSessionListArgs(in.CommandArgs)
	if err != nil {
		return replyText(err.Error())
	}
	currentID := ""
	if binding, resolveErr := s.resolveBinding(ctx, in.Peer); resolveErr == nil {
		currentID = binding.SessionID
	}
	options := session.PageOptions{Limit: 10, Cursor: args.cursor, Search: args.search, RootsOnly: !args.all && args.search == "", HideEmpty: true}
	if args.search == "" && in.Peer.Channel != externalChannel {
		// Pin the binding on page one without repeating it on a later page.
		options.ExcludeID = currentID
	}
	page, err := s.bridgeSessionPage(ctx, in, currentID, options)
	if err != nil {
		return replyText("Failed to list sessions: " + err.Error())
	}
	sessions := page.Sessions
	if args.cursor == "" && args.search == "" && currentID != "" {
		found := false
		for _, row := range sessions {
			found = found || row.ID == currentID
		}
		if !found {
			if current, getErr := s.app.Sessions.Get(ctx, currentID); getErr == nil {
				sessions = append([]session.Session{current}, sessions...)
			}
		}
	}
	if len(sessions) == 0 {
		return replyText("No sessions match. Use `/sessions --all` to include flow steps.")
	}
	now := time.Now().UnixMilli()
	lines := make([]string, 0, len(sessions))
	tableRows := make([][]string, 0, len(sessions))
	for _, sess := range sessions {
		marker := "  "
		if sess.ID == currentID {
			marker = "★ "
		}
		// The list shows the last reported context snapshot. /session adds
		// unsent-message estimates and separate cumulative usage counters.
		lines = append(lines, fmt.Sprintf("%s%s · %s · %s tokens · %s · updated %s",
			marker, shortSessionID(sess.ID), sess.Title,
			formatTokens(sess.PromptTokens+sess.CompletionTokens),
			formatCost(sess.Cost),
			formatRelativeAge(sess.UpdatedAt*1000, now),
		))
		tableRows = append(tableRows, []string{
			strings.TrimSpace(marker) + shortSessionID(sess.ID),
			sess.Title,
			formatTokens(sess.PromptTokens + sess.CompletionTokens),
			formatCost(sess.Cost),
			formatRelativeAge(sess.UpdatedAt*1000, now),
		})
	}
	footer := "★ = current. Switch with `/session <id-prefix>`."
	if page.NextCursor != "" {
		command := "/sessions"
		if args.all {
			command += " --all"
		}
		if args.search != "" {
			command += " " + args.search
		}
		footer += "\nMore: `" + command + " --more " + page.NextCursor + "`."
	}
	return &bridge.CommandReply{
		Text: "Recent sessions:\n" + strings.Join(lines, "\n") + "\n\n" + footer,
		Hint: bridge.NewTableHint([]string{"ID", "Title", "Context", "Cost", "Updated"}, tableRows, footer),
	}
}

// cmdSession: show details for the current session OR switch to a
// different one by ID prefix. Switching:
//   - resolves the prefix against the full session list (substring of
//     the UUID's leading characters); ambiguous matches reply with the
//     candidates and don't pick.
//   - updates this peer's binding row to point at the target session.
//     Other peers in a multi-reviewer fan-out (separate binding rows)
//     are NOT affected.
//   - ensures a dispatcher exists for the new session before returning,
//     so the next inbound from this peer routes immediately.
//   - refuses if EITHER the current or target session has a run in
//     flight, since switching mid-run would split agent output across
//     two dispatchers.
//   - with router.isolateExternalSessions on, leaves sessions of an
//     external conversation's run out of the prefix match (see
//     chatSessionVisible): such a prefix gets the ordinary "no session
//     matches" reply and no ambiguous listing names them, so neither
//     their title nor their id leaks. A caller on the external channel
//     matches only its current session, so it can never bind another.
func (s *Service) cmdSession(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	args := strings.TrimSpace(in.CommandArgs)
	binding, err := s.resolveBinding(ctx, in.Peer)
	if err != nil {
		return replyText("Failed to resolve binding: " + err.Error())
	}

	if args == "" {
		sess, err := s.app.Sessions.Get(ctx, binding.SessionID)
		if err != nil {
			return replyText("Failed to get session: " + err.Error())
		}
		// Context is the latest pass (plus unsent messages where available).
		// Usage totals sum all calls, including cached input and hidden passes.
		usage := fmt.Sprintf("%s in / %s out", formatTokens(sess.TotalPromptTokens), formatTokens(sess.TotalCompletionTokens))
		if sess.TotalPromptTokens == 0 && sess.TotalCompletionTokens == 0 && sess.PromptTokens+sess.CompletionTokens > 0 {
			usage = "not recorded"
		}
		return replyText(fmt.Sprintf("★ Session %s\nTitle: %s\nContext: %s\nUsage (session total): %s\nCost: %s\nMessages: %d\n\nUse `/sessions` to list, `/session <id-prefix>` to switch.",
			shortSessionID(sess.ID), sess.Title, s.sessionContextLabel(ctx, sess), usage,
			formatCost(sess.Cost), sess.MessageCount,
		))
	}

	// Switch path. Resolve the prefix.
	page, err := s.bridgeSessionPage(ctx, in, binding.SessionID, session.PageOptions{Limit: 21, IDPrefix: args})
	if err != nil {
		return replyText("Failed to find sessions: " + err.Error())
	}
	var matches []sessionMatch
	for _, row := range page.Sessions {
		matches = append(matches, sessionMatch{ID: row.ID, Title: row.Title})
	}
	switch len(matches) {
	case 0:
		return replyText(fmt.Sprintf("No session matches prefix %q. Use `/sessions` to see recent IDs.", args))
	case 1:
		// proceed
	default:
		// Cap the listing so a one-character prefix on a large
		// workspace doesn't flood chat with hundreds of lines.
		const maxAmbiguousList = 20
		display := matches
		more := 0
		if len(display) > maxAmbiguousList {
			more = len(display) - maxAmbiguousList
			display = display[:maxAmbiguousList]
		}
		lines := make([]string, len(display))
		for i, m := range display {
			lines[i] = fmt.Sprintf("- %s · %s", shortSessionID(m.ID), m.Title)
		}
		footer := ""
		if more > 0 {
			footer = fmt.Sprintf("\n…and %d more. Use a longer prefix to disambiguate.", more)
		}
		count := fmt.Sprint(len(matches))
		if page.NextCursor != "" {
			count = "at least " + count
			footer = "\nMore matches exist. Use a longer prefix to disambiguate."
		}
		return replyText(fmt.Sprintf("Prefix %q is ambiguous — %s matches:\n%s%s", args, count, strings.Join(lines, "\n"), footer))
	}
	target := matches[0]
	if target.ID == binding.SessionID {
		return replyText(fmt.Sprintf("Already on session %s · %s.", shortSessionID(target.ID), target.Title))
	}

	if _, active := s.conversationFlow(ctx, binding.SessionID); active {
		return replyText("A flow owns this conversation; finish or terminate it before switching sessions.")
	}
	if _, active := s.conversationFlow(ctx, target.ID); active {
		return replyText("The target conversation is owned by a flow.")
	}
	// Refuse mid-run on either side. Tells the user explicitly rather
	// than silently splitting traffic.
	activeAgent := s.app.ActiveAgent()
	if activeAgent != nil {
		if activeAgent.IsSessionBusy(binding.SessionID) {
			return replyText(fmt.Sprintf("Current session %s is mid-run — wait for it to finish or `/reset` first.",
				shortSessionID(binding.SessionID)))
		}
		if activeAgent.IsSessionBusy(target.ID) {
			return replyText(fmt.Sprintf("Target session %s is mid-run — try again in a moment.",
				shortSessionID(target.ID)))
		}
	}

	if err := s.store.UpdateBindingSessionID(ctx, s.projectID,
		in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID, target.ID); err != nil {
		return replyText("Failed to switch session: " + err.Error())
	}
	// Binding-derived caches now hold stale verdicts for BOTH sessions —
	// without this the cron scheduler's HasPermissionResolver gate kept
	// seeing the pre-switch answer and jobs on the re-bound session
	// deferred 60s/tick forever (until process restart).
	s.invalidateSessionScopeCaches()
	// A reviewer is now attached to the target session, so it is no longer
	// unattended: a `question` raised there must reach this chat instead of
	// being auto-answered. Matters when the target is a former flow-step
	// session (flow.Service.runStep marks every step session unattended).
	if s.app != nil && s.app.Permissions != nil {
		s.app.Permissions.RemoveUnattendedSession(target.ID)
	}
	// Ensure the dispatcher for the new session is up so the next
	// inbound routes without a cold-start delay. The old session's
	// dispatcher is left alone — closeDispatcherIfEmpty would tear it
	// down later if no other peers point at it.
	_ = s.dispatcherFor(target.ID)

	return replyText(fmt.Sprintf("Switched to session %s · %s. Next message routes there.",
		shortSessionID(target.ID), target.Title))
}

// sessionContextLabel uses the bound session's own agent/model. Native agents
// can account for unsent tool results/flow notes without an inference request.
func (s *Service) sessionContextLabel(ctx context.Context, sess session.Session) string {
	tokens := sess.PromptTokens + sess.CompletionTokens
	reported, estimated := tokens > 0, false
	suffix := " (last reported)"
	ag := s.app.AgentForSession(ctx, sess.ID)
	if reader, ok := ag.(interface {
		ContextUsage(context.Context, string) (agentpkg.SessionContextUsage, error)
	}); ok {
		usage, err := reader.ContextUsage(ctx, sess.ID)
		if err == nil && usage.Reported {
			tokens, reported, estimated = usage.Tokens, usage.Reported, usage.Estimated
			suffix = ""
		}
	}
	if !reported {
		return "not reported yet"
	}
	label := formatTokens(tokens) + " tokens"
	if ag != nil {
		if window := ag.Model().ContextWindow; window > 0 {
			label = fmt.Sprintf("%s / %s tokens (%.1f%%)", formatTokens(tokens), formatTokens(window), 100*float64(tokens)/float64(window))
		}
	}
	if estimated {
		label = "~" + label + " (estimated)"
	}
	return label + suffix
}

// cmdRename sets the user-facing title of the peer's currently bound session.
// The whole argument string is the new title. Renaming marks the session
// user-titled so automatic title generation won't overwrite it, and the
// UpdatedEvent it publishes keeps every other consumer (TUI, SSE, other bound
// peers) consistent.
func (s *Service) cmdRename(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	title := strings.TrimSpace(in.CommandArgs)
	if title == "" {
		return replyText("Usage: `/rename <new title>`")
	}
	binding, err := s.resolveBinding(ctx, in.Peer)
	if err != nil {
		return replyText("Failed to resolve binding: " + err.Error())
	}
	if binding.SessionID == "" {
		return replyText("No session bound here yet — send a message first, then `/rename`.")
	}
	if _, err := s.app.Sessions.Rename(ctx, binding.SessionID, title); err != nil {
		return replyText("Failed to rename session: " + err.Error())
	}
	return replyText(fmt.Sprintf("Renamed session %s to: %s", shortSessionID(binding.SessionID), title))
}

// compactSummaryMinChars is the floor for how much of the retained summary is
// echoed back to chat. The actual limit scales with the model's context window
// (see compactSummaryLimit) so large-context models — whose summaries run
// correspondingly longer — aren't truncated as aggressively. This bounds only
// the chat echo; the full summary is always retained in the session as the
// forward-context message.
const compactSummaryMinChars = 2000

// compactSummaryLimit is the maximum number of summary characters echoed into
// the chat reply: 2% of the active model's context window, floored at
// compactSummaryMinChars (and used as-is when no context window is advertised).
func (s *Service) compactSummaryLimit() int {
	limit := compactSummaryMinChars
	if aa := s.app.ActiveAgent(); aa != nil {
		if cw := aa.Model().ContextWindow; cw > 0 {
			if scaled := int(float64(cw) * 0.02); scaled > limit {
				limit = scaled
			}
		}
	}
	return limit
}

// cmdCompact summarizes (compacts) the peer's bound session — the bridge
// equivalent of the TUI /compact command. It acknowledges immediately with the
// current context size, runs the summarization synchronously in a background
// goroutine (the CommandHandler contract requires long work off the inbound
// loop), then posts a second message with the new context size and the retained
// summary. The compaction takes the session-busy lock, so it will not race an
// in-flight agent turn.
func (s *Service) cmdCompact(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	binding, err := s.resolveBinding(ctx, in.Peer)
	if err != nil {
		return replyText("Failed to resolve binding: " + err.Error())
	}
	if binding.SessionID == "" {
		return replyText("No session bound here yet — send a message first, then `/compact`.")
	}
	activeAgent := s.app.AgentForSession(ctx, binding.SessionID)
	if activeAgent == nil {
		return replyText("No active agent — cannot compact.")
	}
	sess, err := s.app.Sessions.Get(ctx, binding.SessionID)
	if err != nil {
		return replyText("Failed to get session: " + err.Error())
	}
	if activeAgent.IsSessionBusy(binding.SessionID) {
		return replyText(fmt.Sprintf("Session %s is mid-run — wait for it to finish or `/abort` first.",
			shortSessionID(binding.SessionID)))
	}

	sessionID := binding.SessionID
	peer := in.Peer
	beforeTokens := sess.PromptTokens + sess.CompletionTokens

	go func() {
		// Detached from the inbound ctx: compaction outlives the command turn,
		// and the inbound ctx may be cancelled once we return the ack below.
		bg := context.Background()
		// Attribute the summarizer trace to the command's author, as a chat
		// turn is. Resolved here so a slow lookup never delays the ack.
		summarizeCtx := tools.WithRequester(bg, s.requesterFor(bg, in))
		if err := activeAgent.SummarizeSync(summarizeCtx, sessionID); err != nil {
			s.replyToPeerWithHint(bg, peer, replyText(fmt.Sprintf(
				"Compaction failed for session %s: %s", shortSessionID(sessionID), err.Error())))
			return
		}
		newSess, err := s.app.Sessions.Get(bg, sessionID)
		if err != nil {
			s.replyToPeerWithHint(bg, peer, replyText(
				"Compaction finished, but reading the new session state failed: "+err.Error()))
			return
		}
		afterTokens := newSess.PromptTokens + newSess.CompletionTokens
		s.replyToPeerWithHint(bg, peer, replyText(fmt.Sprintf(
			"✓ Compaction complete for session %s.\nContext: %s → %s\n\nRetained summary:\n%s",
			shortSessionID(sessionID),
			s.contextSizeLabel(beforeTokens),
			s.contextSizeLabel(afterTokens),
			s.retainedSummary(bg, newSess.SummaryMessageID))))
	}()

	return replyText(fmt.Sprintf(
		"Compaction started for session %s (current context: %s). I'll post the result here when it's done.",
		shortSessionID(sessionID), s.contextSizeLabel(beforeTokens)))
}

// contextSizeLabel renders a token count, adding a context-window percentage
// when the active model advertises a window.
func (s *Service) contextSizeLabel(tokens int64) string {
	label := formatTokens(tokens) + " tokens"
	if aa := s.app.ActiveAgent(); aa != nil {
		if cw := aa.Model().ContextWindow; cw > 0 {
			label += fmt.Sprintf(" (%d%% of context)", int(float64(tokens)/float64(cw)*100))
		}
	}
	return label
}

// retainedSummary reads the compaction summary message back and truncates it
// for chat display. Best-effort: a missing/unreadable summary is reported
// inline rather than failing the whole reply.
func (s *Service) retainedSummary(ctx context.Context, summaryMessageID string) string {
	if summaryMessageID == "" || s.app.Messages == nil {
		return "(summary unavailable)"
	}
	msg, err := s.app.Messages.Get(ctx, summaryMessageID)
	if err != nil {
		return "(summary unavailable: " + err.Error() + ")"
	}
	text := strings.TrimSpace(msg.Content().String())
	if text == "" {
		return "(empty summary)"
	}
	return truncateRunes(text, s.compactSummaryLimit())
}

// cmdCrons: list active scheduled cron jobs across the workspace.
// Shows each job's ID prefix, task title, human-readable schedule, next
// fire time, source (loop/agent), and the session it belongs to. Jobs
// in the current binding's session are marked with ★ so the reviewer
// can tell which ones belong to "this" conversation.
//
// Jobs that are currently firing are flagged with `(firing)` next to the
// next-run column so the reviewer doesn't think a long-running job is
// stuck. Empty list short-circuits with a friendlier message than an
// empty table.
//
// With router.isolateExternalSessions on, jobs of sessions of an external
// conversation's run are left out (see cronSessionVisible): a job's task
// title and prompt belong to that conversation. Jobs of the current
// binding's session always show. A caller on the external channel sees
// only its current session's jobs.
func (s *Service) cmdCrons(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	if s.app.Crons == nil {
		return replyText("Cron service is not enabled in this deployment.")
	}
	jobs, err := s.app.Crons.ListActive(ctx)
	if err != nil {
		return replyText("Failed to list cron jobs: " + err.Error())
	}
	if len(jobs) == 0 {
		return replyText("No active scheduled cron jobs.")
	}
	currentSessionID := ""
	if b, err := s.resolveBinding(ctx, in.Peer); err == nil {
		currentSessionID = b.SessionID
	}
	if s.cfg.ExternalSessionsIsolated() || in.Peer.Channel == externalChannel {
		visible := s.cronSessionVisible(ctx, in.Peer.Channel, currentSessionID, jobs)
		kept := make([]cron.CronJob, 0, len(jobs))
		for _, job := range jobs {
			if visible(job.SessionID) {
				kept = append(kept, job)
			}
		}
		if jobs = kept; len(jobs) == 0 {
			return replyText("No active scheduled cron jobs.")
		}
	}
	now := time.Now()
	lines := make([]string, 0, len(jobs))
	tableRows := make([][]string, 0, len(jobs))
	for _, job := range jobs {
		marker := "  "
		if currentSessionID != "" && job.SessionID == currentSessionID {
			marker = "★ "
		}
		task := job.TaskTitle
		if task == "" {
			task = truncateOneLine(job.Prompt, 60)
		}
		schedule := cron.CronToHuman(job.Schedule)
		nextRun := formatNextRun(job.NextRunAt, now)
		if job.Firing {
			nextRun += " (firing)"
		}
		lines = append(lines, fmt.Sprintf("%s%s · %s · %s · next %s · %s · session %s",
			marker, shortSessionID(job.ID), task, schedule, nextRun, job.Source, shortSessionID(job.SessionID),
		))
		tableRows = append(tableRows, []string{
			strings.TrimSpace(marker) + shortSessionID(job.ID),
			task,
			schedule,
			nextRun,
			job.Source,
			shortSessionID(job.SessionID),
		})
	}
	text := "Active cron jobs (★ = current session):\n" + strings.Join(lines, "\n")
	return &bridge.CommandReply{
		Text: text,
		Hint: bridge.NewTableHint([]string{"ID", "Task", "Schedule", "Next", "Source", "Session"}, tableRows),
	}
}

// sessionMatch is the trimmed view of session.List() used by the switch
// path so we don't keep the full Session struct around.
type sessionMatch struct {
	ID    string
	Title string
}

// shortSessionID returns the first 8 characters of a UUID-style session
// ID. Used by `/sessions` and `/session` to keep chat lines compact
// while still being unique enough to prefix-match on switch.
func shortSessionID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

// cmdReset: forget the current binding so the next inbound creates a
// fresh session. Equivalent to /router/unbind for the inbound's
// (channel, identity, peerKey) tuple. Also tears down the per-session
// dispatcher when no other peer references the session, so a deployment
// where users `/reset` frequently doesn't accumulate idle dispatcher
// goroutines.
func (s *Service) cmdReset(ctx context.Context, in bridge.Inbound) *bridge.CommandReply {
	// Look up the existing binding directly (no resolveBinding — that
	// would auto-allocate a fresh session for a missing row).
	existing, _ := s.store.GetBinding(ctx, s.projectID,
		in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID)
	if err := s.store.DeleteBindingByPeer(
		ctx, s.projectID, in.Peer.Channel, in.Peer.Identity, in.Peer.PeerID,
	); err != nil {
		return replyText("Failed to reset binding: " + err.Error())
	}
	s.advanceBindingGeneration(in.Peer)
	// Only the last peer's reset stops the session: another peer bound to it
	// keeps its run, and an interactive flow step owns its session's lifetime.
	var out cancelOutcome
	flowStopRequested := false
	if existing.SessionID != "" && s.resetOwnsSession(ctx, existing.SessionID) {
		if _, active := s.conversationFlow(ctx, existing.SessionID); active {
			flowStopRequested = true
			controller := s.flowController()
			lifetime := s.ctx
			if lifetime == nil {
				lifetime = context.Background()
			}
			go func() {
				stopCtx, cancel := context.WithTimeout(lifetime, 30*time.Second)
				defer cancel()
				if err := controller.ControlFlow(stopCtx, existing.SessionID, "", "terminate"); err != nil {
					s.replyToPeer(stopCtx, in.Peer, "Workflow termination failed: "+err.Error(), false, existing.SessionID)
				}
			}()
		}
		out = s.cancelSession(existing.SessionID)
	}
	s.invalidateSessionScopeCaches()
	if existing.SessionID != "" {
		s.closeDispatcherIfEmpty(ctx, existing.SessionID)
	}
	if flowStopRequested {
		return replyText("Workflow termination requested. Session reset; next message starts fresh.")
	}
	if out.runCancelled {
		return replyText(fmt.Sprintf("Cancelled the run on session %s. Session reset; next message starts fresh.",
			shortSessionID(existing.SessionID)))
	}
	return replyText("Session reset; next message starts fresh.")
}

// resetOwnsSession reports whether a /reset that just unbound its peer may
// stop sessionID: no other peer is bound to it and it is not an interactive
// flow step's session. A binding lookup failure keeps the run alive.
func (s *Service) resetOwnsSession(ctx context.Context, sessionID string) bool {
	if s.app != nil && s.app.Permissions != nil && s.app.Permissions.IsInteractiveSession(sessionID) {
		return false
	}
	remaining, err := s.store.ListBindingsBySession(ctx, s.projectID, sessionID)
	return err == nil && len(remaining) == 0
}

// cmdPair: surface the pairing-code allowlist mechanism for the
// inbound's peer. Phase 4 (Telegram adapter) provides the
// pairing-code-hash check; this command is a no-op stub until then.
func (s *Service) cmdPair(_ context.Context, _ bridge.Inbound) *bridge.CommandReply {
	return replyText("Pairing is configured via .opencode.json router.channels.telegram.bots[].pairingCodeHash")
}

// cmdSkip: skip the current pending agent question (if any). Phase 3.7
// (question protocol) wires this; for now the stub explains.
func (s *Service) cmdSkip(_ context.Context, _ bridge.Inbound) *bridge.CommandReply {
	return replyText("No pending question to skip.")
}

// cmdVerbosity: show or switch how much detail tool updates carry.
// "/verbosity"         → report the live mode and the alternatives.
// "/verbosity full"    → include tool arguments and result bodies.
// "/verbosity compact" → back to one line per call (the default).
//
// The switch is process-wide and in-memory: it affects every bound
// session immediately and is forgotten on restart, which returns to
// router.toolUpdateVerbosity. Deliberately NOT persisted — a reviewer
// turning on detail to watch one run should not silently reconfigure
// the deployment.
func (s *Service) cmdVerbosity(_ context.Context, in bridge.Inbound) *bridge.CommandReply {
	args := strings.TrimSpace(in.CommandArgs)
	if args == "" {
		current := s.ToolVerbosity()
		items := []bridge.ListItem{
			{
				Label:    bridge.ToolUpdateVerbosityCompact,
				Sublabel: "one progress card per run, updated in place: tool calls done, elapsed, failures (default)",
			},
			{
				Label:    bridge.ToolUpdateVerbosityFull,
				Sublabel: "one card per tool call with arguments and result bodies (aliases: verbose, debug)",
			},
		}
		for i := range items {
			if items[i].Label == current {
				items[i].Marker = "active"
			}
		}
		text := fmt.Sprintf("Tool-update verbosity: %s\n- %s: %s\n- %s: %s\nSwitch with /verbosity <mode>.",
			current,
			bridge.ToolUpdateVerbosityCompact, items[0].Sublabel,
			bridge.ToolUpdateVerbosityFull, items[1].Sublabel)
		return &bridge.CommandReply{
			Text: text,
			Hint: bridge.NewListHint("Tool-update verbosity", items, "active"),
		}
	}
	mode, err := s.SetToolVerbosity(args)
	if err != nil {
		return replyText(fmt.Sprintf("Failed to set verbosity: %v", err))
	}
	body := fmt.Sprintf("Tool-update verbosity: %s (this process only; restart restores the configured value)", mode)
	return &bridge.CommandReply{
		Text: body,
		Hint: bridge.NewStatusHint(body),
	}
}

// helpEntry pairs a command's display form with its description for
// rich rendering. The list is iterated for both the text fallback and
// the structured hint to keep them in sync.
type helpEntry struct {
	Cmd  string
	Desc string
}

// helpEntriesForChannel returns the slash-command help entries that
// apply to the given channel. /pair only renders on Telegram (per
// bridge-adapter-scoped-commands). Pass channel="" for an all-channels
// view (introspection / operator debug — not used by the chat surface).
func (s *Service) helpEntriesForChannel(channel string) []helpEntry {
	all := []helpEntry{
		{Cmd: "/agent [name]", Desc: "list or switch the active agent (refused while a run is in progress)"},
		{Cmd: "/model [id]", Desc: "list or switch the model"},
		{Cmd: "/sessions", Desc: "list recent sessions (★ = current)"},
		{Cmd: "/session [id-prefix]", Desc: "show details or switch by ID prefix"},
		{Cmd: "/rename <new title>", Desc: "rename the current session"},
		{Cmd: "/compact", Desc: "summarize the current session to shrink its context"},
		{Cmd: "/answer <text>", Desc: "answer the visible flow question explicitly"},
		{Cmd: "/flow [resume|terminate]", Desc: "inspect or control the conversation workflow"},
		{Cmd: "/crons", Desc: "list active scheduled cron jobs (★ = current session)"},
		{Cmd: "/heartbeat [on|off|now|…]", Desc: "show or set this chat's heartbeat (scheduled check-ins)"},
		{Cmd: "/reset", Desc: "cancel any run, forget this binding; next message starts fresh"},
		{Cmd: "/new", Desc: "alias of /reset"},
		{Cmd: "/abort", Desc: "cancel an in-flight run on the current session and drop queued messages"},
		{Cmd: "/stop", Desc: "alias of /abort"},
		{Cmd: "/cancel", Desc: "alias of /abort"},
		{Cmd: "/pair", Desc: "pairing-code information"},
		{Cmd: "/skip", Desc: "skip the current pending question"},
		{Cmd: "/verbosity [mode]", Desc: "show or switch tool-update detail (compact|full)"},
		{Cmd: "/help", Desc: "this listing"},
	}
	if channel == "" || channel == "telegram" {
		return all
	}
	// Non-Telegram channels: drop /pair. The external channel lists only
	// the commands on its allowlist.
	out := make([]helpEntry, 0, len(all)-1)
	for _, e := range all {
		if e.Cmd == "/pair" {
			continue
		}
		if channel == externalChannel && !s.externalCommandAllowed(helpEntryCommand(e)) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// helpEntryCommand is the command name of a help entry: "/agent [name]"
// and "/stop, /cancel" give "agent" and "stop".
func helpEntryCommand(e helpEntry) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(e.Cmd, "/"), " ")
	return strings.TrimSuffix(name, ",")
}

// cmdHelp: list every command available on the current channel.
func (s *Service) cmdHelp(_ context.Context, in bridge.Inbound) *bridge.CommandReply {
	entries := s.helpEntriesForChannel(in.Peer.Channel)
	textLines := make([]string, len(entries))
	items := make([]bridge.ListItem, len(entries))
	for i, e := range entries {
		textLines[i] = fmt.Sprintf("%-22s %s", e.Cmd, e.Desc)
		items[i] = bridge.ListItem{Label: e.Cmd, Sublabel: e.Desc}
	}
	return &bridge.CommandReply{
		Text: strings.Join(textLines, "\n"),
		Hint: bridge.NewListHint("Commands", items, ""),
	}
}

// storedSessionAgent is the agent persisted on the session, "" when none is
// stamped or it cannot be read.
func (s *Service) storedSessionAgent(ctx context.Context, sessionID string) string {
	if sessionID == "" || s.app.Sessions == nil {
		return ""
	}
	sess, err := s.app.Sessions.Get(ctx, sessionID)
	if err != nil {
		return ""
	}
	return sess.AgentName
}

// stampSessionAgent records on the session the primary agent a run is about to
// use, so the session keeps it across restarts. prev is the stored agent the
// choice was made against: the write is a compare-and-set on it, so an agent
// stored meanwhile by /agent is not overwritten. A failure is logged and never
// fails the run.
func (s *Service) stampSessionAgent(ctx context.Context, sessionID string, name config.AgentName, prev string) {
	if sessionID == "" || name == "" || s.app.Sessions == nil || prev == string(name) {
		return
	}
	if _, ok := s.app.PrimaryAgents[name]; !ok {
		return
	}
	ok, err := s.app.Sessions.SetAgentNameIf(ctx, sessionID, prev, string(name))
	switch {
	case err != nil:
		logging.Warn("bridge: could not stamp the agent on the session", "session", sessionID, "agent", name, "err", err)
	case !ok:
		logging.Debug("bridge: session agent changed during the run start; keeping the stored one", "session", sessionID, "agent", name)
	}
}
