package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/session"
	"github.com/opencode-ai/opencode/internal/tui/components/dialog"
	"github.com/opencode-ai/opencode/internal/tui/styles"
	"github.com/opencode-ai/opencode/internal/tui/theme"
	"github.com/opencode-ai/opencode/internal/tui/util"
)

type cacheItem struct {
	width    int
	expanded bool
	content  []uiMessage
}

func (c cacheItem) fresh(width int, expanded bool) bool {
	return c.width == width && c.expanded == expanded
}

type messagesCmp struct {
	app                                                                                *app.App
	width, height                                                                      int
	viewport                                                                           viewport.Model
	viewportCache                                                                      string
	viewportCacheOffset, viewportCacheXOffset, viewportCacheWidth, viewportCacheHeight int
	session                                                                            session.Session
	messages                                                                           []message.Message
	uiMessages                                                                         []uiMessage
	currentMsgID                                                                       string
	cachedContent                                                                      map[string]cacheItem
	spinner                                                                            spinner.Model
	spinnerActive                                                                      bool
	rendering                                                                          bool
	renderGeneration                                                                   uint64 // bumped by renderViewAsync and deletes; older render results are stale
	dirtyWhileRendering                                                                map[string]struct{}
	attachments                                                                        viewport.Model
	cachedPending                                                                      pendingToolCounts
	cachedUnfinished                                                                   bool
	taskMessages                                                                       map[string][]message.Message
	userScrolledUp                                                                     bool
	newMessageCount                                                                    int
	recapContent                                                                       string
	toolDetailsExpanded                                                                bool
	expandedToolDetails                                                                map[string]bool
}
type renderFinishedMsg struct {
	generation      uint64
	uiMessages      []uiMessage
	cacheUpdates    map[string]cacheItem
	viewportContent string
}

type renderAnchor struct {
	id          string
	messageType uiMessageType
	occurrence  int
	offset      int
	yOffset     int
}

type MessageKeys struct {
	PageDown     key.Binding
	PageUp       key.Binding
	HalfPageUp   key.Binding
	HalfPageDown key.Binding
}

var messageKeys = MessageKeys{
	PageDown: key.NewBinding(
		key.WithKeys("pgdown"),
		key.WithHelp("f/pgdn", "page down"),
	),
	PageUp: key.NewBinding(
		key.WithKeys("pgup"),
		key.WithHelp("b/pgup", "page up"),
	),
	HalfPageUp: key.NewBinding(
		key.WithKeys("ctrl+u"),
		key.WithHelp("ctrl+u", "½ page up"),
	),
	HalfPageDown: key.NewBinding(
		key.WithKeys("ctrl+d", "ctrl+d"),
		key.WithHelp("ctrl+d", "½ page down"),
	),
}

func (m *messagesCmp) Init() tea.Cmd {
	return m.viewport.Init()
}

func (m *messagesCmp) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case dialog.ThemeChangedMsg:
		styles.InvalidateMarkdownCache()
		if m.rendering {
			m.rendering = false
		}
		m.rerender()
	case ToggleToolDetailsMsg:
		m.toolDetailsExpanded = !m.toolDetailsExpanded
		if !m.toolDetailsExpanded {
			m.expandedToolDetails = nil
		}
		cmds = append(cmds, m.renderViewAsync(), m.updateScrollState())
	case SessionSelectedMsg:
		if msg.ID != m.session.ID {
			cmd := m.SetSession(msg)
			cmds = append(cmds, cmd)
		}
	case RecapReadyMsg:
		if msg.SessionID == m.session.ID && msg.Content != "" {
			m.recapContent = msg.Content
			if m.rendering {
				m.rendering = false
			}
			m.renderViewSync()
			m.viewport.GotoBottom()
			cmds = append(cmds, m.renderVisibleToolDetails())
		}
	case SessionClearedMsg:
		m.session = session.Session{}
		m.messages = make([]message.Message, 0)
		m.taskMessages = make(map[string][]message.Message)
		m.cachedContent = make(map[string]cacheItem)
		m.currentMsgID = ""
		m.recapContent = ""
		m.expandedToolDetails = nil
		m.rendering = false
		m.userScrolledUp = false
		m.newMessageCount = 0
		cmds = append(cmds, m.emitScrollState())

	case tea.KeyPressMsg:
		if key.Matches(msg, messageKeys.PageUp) || key.Matches(msg, messageKeys.PageDown) ||
			key.Matches(msg, messageKeys.HalfPageUp) || key.Matches(msg, messageKeys.HalfPageDown) {
			u, cmd := m.viewport.Update(msg)
			m.viewport = u
			cmds = append(cmds, cmd)
			cmds = append(cmds, m.updateScrollState())
			cmds = append(cmds, m.renderVisibleToolDetails())
		}
	case tea.MouseWheelMsg:
		u, cmd := m.viewport.Update(msg)
		m.viewport = u
		cmds = append(cmds, cmd)
		cmds = append(cmds, m.updateScrollState())
		cmds = append(cmds, m.renderVisibleToolDetails())

	case renderFinishedMsg:
		if !m.rendering || msg.generation != m.renderGeneration {
			// Superseded by a sync render, a delete or a newer async render;
			// its snapshot is stale, so discard it.
			break
		}
		m.rendering = false
		anchor := m.captureRenderAnchor()
		m.uiMessages = msg.uiMessages
		for id, item := range msg.cacheUpdates {
			if _, dirty := m.dirtyWhileRendering[id]; !dirty {
				m.cachedContent[id] = item
			}
		}
		m.dirtyWhileRendering = nil
		if m.userScrolledUp {
			m.viewportCache = ""
			m.viewport.SetContent(msg.viewportContent)
			m.restoreRenderAnchor(anchor)
		} else {
			m.viewportCache = ""
			m.viewport.SetContent(msg.viewportContent)
			m.viewport.GotoBottom()
		}
		// Messages may have arrived while the async render was in flight;
		// if so, kick off another render so they become visible immediately.
		if m.hasCacheMisses() {
			cmds = append(cmds, m.renderViewAsync())
		}
	case app.DrainEvent:
		// Queue state changed — re-render the banner (queueBanner queries
		// app.QueueLen in View, no local state needed).
		if msg.SessionID == m.session.ID {
			if m.rendering {
				m.rendering = false
			}
			m.renderViewSync()
		}
	case pubsub.Event[session.Session]:
		if msg.Type == pubsub.UpdatedEvent && msg.Payload.ID == m.session.ID {
			m.session = msg.Payload
			if m.session.SummaryMessageID == m.currentMsgID {
				m.invalidateCache(m.currentMsgID)
				if m.rendering {
					m.rendering = false
				}
				m.renderViewSync()
			}
		}
	case pubsub.Event[message.Message]:
		needsRerender := false
		if msg.Type == pubsub.CreatedEvent {
			if msg.Payload.SessionID == m.session.ID {

				messageExists := false
				for _, v := range m.messages {
					if v.ID == msg.Payload.ID {
						messageExists = true
						break
					}
				}

				if !messageExists {
					if len(m.messages) > 0 {
						lastMsgID := m.messages[len(m.messages)-1].ID
						m.invalidateCache(lastMsgID)
					}

					m.messages = append(m.messages, msg.Payload)
					m.invalidateCache(m.currentMsgID)
					m.currentMsgID = msg.Payload.ID
					needsRerender = true
					if msg.Payload.Role == message.User && m.recapContent != "" {
						m.recapContent = ""
					}
				}
			}
			// There are tool calls from the child task
			for _, v := range m.messages {
				for _, c := range v.ToolCalls() {
					if childID := taskChildID(c); m.matchesTaskSession(v, c, msg.Payload.SessionID) {
						m.taskMessages[childID] = append(m.taskMessages[childID], msg.Payload)
						m.invalidateCache(v.ID)
						needsRerender = true
					}
				}
			}
		} else if msg.Type == pubsub.UpdatedEvent {
			if msg.Payload.SessionID == m.session.ID {
				for i, v := range m.messages {
					if v.ID == msg.Payload.ID {
						m.messages[i] = msg.Payload
						m.invalidateCache(msg.Payload.ID)
						needsRerender = true
						break
					}
				}
			}
			for _, v := range m.messages {
				for _, c := range v.ToolCalls() {
					if childID := taskChildID(c); m.matchesTaskSession(v, c, msg.Payload.SessionID) {
						for i, tm := range m.taskMessages[childID] {
							if tm.ID == msg.Payload.ID {
								m.taskMessages[childID][i] = msg.Payload
								m.invalidateCache(v.ID)
								needsRerender = true
								break
							}
						}
					}
				}
			}
		} else if msg.Type == pubsub.DeletedEvent {
			// The agent deletes the partial assistant message of a turn whose
			// stream the peer reset before it resends the turn; left in the
			// list it would stay half-written and unfinished.
			if msg.Payload.SessionID == m.session.ID {
				for i, v := range m.messages {
					if v.ID == msg.Payload.ID {
						m.messages = append(m.messages[:i], m.messages[i+1:]...)
						m.invalidateCache(v.ID)
						if m.currentMsgID == v.ID {
							m.currentMsgID = ""
							if len(m.messages) > 0 {
								m.currentMsgID = m.messages[len(m.messages)-1].ID
							}
						}
						needsRerender = true
						break
					}
				}
			}
			for _, v := range m.messages {
				for _, c := range v.ToolCalls() {
					if childID := taskChildID(c); m.matchesTaskSession(v, c, msg.Payload.SessionID) {
						for i, tm := range m.taskMessages[childID] {
							if tm.ID == msg.Payload.ID {
								m.taskMessages[childID] = append(m.taskMessages[childID][:i], m.taskMessages[childID][i+1:]...)
								m.invalidateCache(v.ID)
								needsRerender = true
								break
							}
						}
					}
				}
			}
			// An async render in flight still holds the deleted message;
			// retire its generation so its result is dropped even after the
			// render below starts a replacement.
			if needsRerender {
				m.rendering = false
				m.renderGeneration++
			}
		}
		if needsRerender {
			m.recomputeToolState()
			if m.userScrolledUp {
				if !m.rendering && m.hasCacheMisses() {
					cmds = append(cmds, m.renderViewAsync())
				} else if !m.rendering {
					yOff := m.viewport.YOffset()
					m.renderViewSync()
					m.viewport.SetYOffset(yOff)
				}
			} else {
				if !m.rendering && m.hasCacheMisses() {
					cmds = append(cmds, m.renderViewAsync())
				} else if !m.rendering {
					m.renderViewSync()
				}
				if len(m.messages) > 0 {
					if (msg.Type == pubsub.CreatedEvent) ||
						(msg.Type == pubsub.UpdatedEvent && msg.Payload.ID == m.messages[len(m.messages)-1].ID) {
						m.viewport.GotoBottom()
					}
				}
			}
			if msg.Type == pubsub.CreatedEvent && msg.Payload.SessionID == m.session.ID {
				if m.userScrolledUp {
					if msg.Payload.Role == message.User {
						m.userScrolledUp = false
						m.newMessageCount = 0
						m.viewport.GotoBottom()
						cmds = append(cmds, m.emitScrollState())
					} else {
						m.newMessageCount++
						cmds = append(cmds, m.emitScrollState())
					}
				}
			}
		}
	}

	working := m.IsAgentWorking()
	if working && !m.spinnerActive {
		m.spinnerActive = true
		cmds = append(cmds, m.spinner.Tick)
	} else if !working && m.spinnerActive {
		m.spinnerActive = false
	}

	if m.spinnerActive {
		spinner, cmd := m.spinner.Update(msg)
		m.spinner = spinner
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

func (m *messagesCmp) IsAgentWorking() bool {
	return m.app.ActiveAgent().IsSessionBusy(m.session.ID)
}

func (m *messagesCmp) invalidateCache(id string) {
	delete(m.cachedContent, id)
	if m.rendering {
		if m.dirtyWhileRendering == nil {
			m.dirtyWhileRendering = make(map[string]struct{})
		}
		m.dirtyWhileRendering[id] = struct{}{}
	}
}

func (m *messagesCmp) expandedMessageIDs() map[string]bool {
	if !m.toolDetailsExpanded {
		return nil
	}
	height := m.viewport.Height()
	if height <= 0 {
		height = 1
	}
	start := m.viewport.YOffset() - height
	end := m.viewport.YOffset() + 2*height
	ids := make(map[string]bool)
	if m.expandedToolDetails == nil {
		m.expandedToolDetails = make(map[string]bool)
	}
	for _, msg := range m.uiMessages {
		if msg.position < end && msg.position+msg.height > start {
			m.expandedToolDetails[msg.ID] = true
		}
	}
	for id := range m.expandedToolDetails {
		ids[id] = true
	}
	return ids
}

func messageDetailsExpanded(msg message.Message, expanded bool, expandedIDs map[string]bool) bool {
	if !expanded {
		return false
	}
	if expandedIDs[msg.ID] {
		return true
	}
	for _, call := range msg.ToolCalls() {
		if expandedIDs[call.ID] {
			return true
		}
	}
	return false
}

func (m *messagesCmp) renderVisibleToolDetails() tea.Cmd {
	if m.rendering || !m.hasCacheMisses() {
		return nil
	}
	return m.renderViewAsync()
}

func (m *messagesCmp) captureRenderAnchor() renderAnchor {
	type anchorKey struct {
		id          string
		messageType uiMessageType
	}
	seen := make(map[anchorKey]int)
	yOffset := m.viewport.YOffset()
	for _, msg := range m.uiMessages {
		key := anchorKey{id: msg.ID, messageType: msg.messageType}
		occurrence := seen[key]
		seen[key]++
		if msg.position+msg.height > yOffset {
			offset := max(0, yOffset-msg.position)
			return renderAnchor{
				id:          msg.ID,
				messageType: msg.messageType,
				occurrence:  occurrence,
				offset:      offset,
				yOffset:     yOffset,
			}
		}
	}
	return renderAnchor{yOffset: yOffset}
}

func (m *messagesCmp) restoreRenderAnchor(anchor renderAnchor) {
	type anchorKey struct {
		id          string
		messageType uiMessageType
	}
	seen := make(map[anchorKey]int)
	for _, msg := range m.uiMessages {
		key := anchorKey{id: msg.ID, messageType: msg.messageType}
		occurrence := seen[key]
		seen[key]++
		if key.id == anchor.id && key.messageType == anchor.messageType && occurrence == anchor.occurrence {
			m.viewport.SetYOffset(msg.position + anchor.offset)
			return
		}
	}
	m.viewport.SetYOffset(anchor.yOffset)
}

func (m *messagesCmp) hasCacheMisses() bool {
	expandedIDs := m.expandedMessageIDs()
	for _, msg := range m.messages {
		if msg.Role == message.User || msg.Role == message.Assistant {
			expanded := messageDetailsExpanded(msg, m.toolDetailsExpanded, expandedIDs)
			if cache, ok := m.cachedContent[msg.ID]; !ok || !cache.fresh(m.width, expanded) {
				return true
			}
		}
	}
	return false
}

func renderRecapBlock(content string, width int) string {
	if content == "" || width < 4 {
		return ""
	}
	t := theme.CurrentTheme()
	baseStyle := styles.BaseStyle()
	marker := baseStyle.
		Foreground(t.TextMuted()).
		Render("◆ ")
	markerWidth := lipgloss.Width(marker)
	text := baseStyle.
		Foreground(t.TextMuted()).
		Italic(true).
		Width(width - markerWidth).
		Render(content)
	return baseStyle.
		Width(width).
		Render(marker + text)
}

type renderResult struct {
	uiMessages   []uiMessage
	cacheUpdates map[string]cacheItem
}

func appendCachedMessages(dst []uiMessage, cached []uiMessage, pos *int) []uiMessage {
	for _, msg := range cached {
		msg.position = *pos
		dst = append(dst, msg)
		*pos += msg.height + 1
	}
	return dst
}

func (m *messagesCmp) computeRender() renderResult {
	var uiMsgs []uiMessage
	cacheUpdates := make(map[string]cacheItem)
	expandedIDs := m.expandedMessageIDs()
	pos := 0

	for inx, msg := range m.messages {
		expanded := messageDetailsExpanded(msg, m.toolDetailsExpanded, expandedIDs)
		switch msg.Role {
		case message.User:
			if cache, ok := m.cachedContent[msg.ID]; ok && cache.fresh(m.width, expanded) {
				uiMsgs = appendCachedMessages(uiMsgs, cache.content, &pos)
				continue
			}
			userMsg := renderUserMessage(
				msg,
				msg.ID == m.currentMsgID,
				m.width,
				pos,
				expanded,
			)
			uiMsgs = append(uiMsgs, userMsg)
			cacheUpdates[msg.ID] = cacheItem{
				width:    m.width,
				expanded: expanded,
				content:  []uiMessage{userMsg},
			}
			pos += userMsg.height + 1
		case message.Assistant:
			if cache, ok := m.cachedContent[msg.ID]; ok && cache.fresh(m.width, expanded) {
				uiMsgs = appendCachedMessages(uiMsgs, cache.content, &pos)
				continue
			}
			isSummary := m.session.SummaryMessageID == msg.ID

			assistantMessages := renderAssistantMessage(
				msg,
				inx,
				m.messages,
				m.taskMessages,
				m.currentMsgID,
				isSummary,
				m.width,
				pos,
				expanded,
			)
			for _, am := range assistantMessages {
				uiMsgs = append(uiMsgs, am)
				pos += am.height + 1
			}
			cacheUpdates[msg.ID] = cacheItem{
				width:    m.width,
				expanded: expanded,
				content:  assistantMessages,
			}
		}
	}

	return renderResult{uiMessages: uiMsgs, cacheUpdates: cacheUpdates}
}

func (m *messagesCmp) applyRender(result renderResult) {
	m.uiMessages = result.uiMessages
	for id, item := range result.cacheUpdates {
		m.cachedContent[id] = item
	}

	baseStyle := styles.BaseStyle()
	var sections []string

	for _, v := range m.uiMessages {
		sections = append(sections, lipgloss.JoinVertical(lipgloss.Left, v.content),
			baseStyle.
				Width(m.width).
				Render(
					"",
				),
		)
	}

	if recap := renderRecapBlock(m.recapContent, m.width); recap != "" {
		sections = append(sections, recap)
	}

	m.viewportCache = ""
	m.viewport.SetContent(
		baseStyle.
			Width(m.width).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Top,
					sections...,
				),
			),
	)
}

func (m *messagesCmp) renderViewSync() {
	if m.width == 0 {
		return
	}
	result := m.computeRender()
	m.applyRender(result)
}

func (m *messagesCmp) renderViewAsync() tea.Cmd {
	if m.width == 0 {
		return nil
	}
	m.rendering = true
	m.renderGeneration++
	generation := m.renderGeneration
	m.dirtyWhileRendering = nil

	msgsCopy := make([]message.Message, len(m.messages))
	copy(msgsCopy, m.messages)

	taskMsgsCopy := make(map[string][]message.Message, len(m.taskMessages))
	for k, v := range m.taskMessages {
		taskMsgsCopy[k] = append([]message.Message(nil), v...)
	}

	cacheCopy := make(map[string]cacheItem, len(m.cachedContent))
	for k, v := range m.cachedContent {
		cacheCopy[k] = v
	}

	width := m.width
	expanded := m.toolDetailsExpanded
	expandedIDs := m.expandedMessageIDs()
	currentMsgID := m.currentMsgID
	summaryMsgID := m.session.SummaryMessageID
	recapContent := m.recapContent

	return func() tea.Msg {
		var uiMsgs []uiMessage
		cacheUpdates := make(map[string]cacheItem)
		pos := 0

		for inx, msg := range msgsCopy {
			messageExpanded := messageDetailsExpanded(msg, expanded, expandedIDs)
			switch msg.Role {
			case message.User:
				if cache, ok := cacheCopy[msg.ID]; ok && cache.fresh(width, messageExpanded) {
					uiMsgs = appendCachedMessages(uiMsgs, cache.content, &pos)
					continue
				}
				userMsg := renderUserMessage(
					msg,
					msg.ID == currentMsgID,
					width,
					pos,
					messageExpanded,
				)
				uiMsgs = append(uiMsgs, userMsg)
				cacheUpdates[msg.ID] = cacheItem{
					width:    width,
					expanded: messageExpanded,
					content:  []uiMessage{userMsg},
				}
				pos += userMsg.height + 1
			case message.Assistant:
				if cache, ok := cacheCopy[msg.ID]; ok && cache.fresh(width, messageExpanded) {
					uiMsgs = appendCachedMessages(uiMsgs, cache.content, &pos)
					continue
				}
				isSummary := summaryMsgID == msg.ID

				assistantMessages := renderAssistantMessage(
					msg,
					inx,
					msgsCopy,
					taskMsgsCopy,
					currentMsgID,
					isSummary,
					width,
					pos,
					messageExpanded,
				)
				for _, am := range assistantMessages {
					uiMsgs = append(uiMsgs, am)
					pos += am.height + 1
				}
				cacheUpdates[msg.ID] = cacheItem{
					width:    width,
					expanded: messageExpanded,
					content:  assistantMessages,
				}
			}
		}

		baseStyle := styles.BaseStyle()
		var sections []string

		for _, v := range uiMsgs {
			sections = append(sections, lipgloss.JoinVertical(lipgloss.Left, v.content),
				baseStyle.
					Width(width).
					Render(
						"",
					),
			)
		}

		if recap := renderRecapBlock(recapContent, width); recap != "" {
			sections = append(sections, recap)
		}

		viewportContent := baseStyle.
			Width(width).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Top,
					sections...,
				),
			)

		return renderFinishedMsg{
			generation:      generation,
			uiMessages:      uiMsgs,
			cacheUpdates:    cacheUpdates,
			viewportContent: viewportContent,
		}
	}
}

func (m *messagesCmp) View() tea.View {
	baseStyle := styles.BaseStyle()

	if len(m.messages) == 0 {
		content := baseStyle.
			Width(m.width).
			Height(m.height - 2).
			Render(
				m.initialScreen(),
			)

		return tea.NewView(baseStyle.
			Width(m.width).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Top,
					content,
					"",
					m.footer(),
				),
			))
	}

	return tea.NewView(baseStyle.
		Width(m.width).
		Render(
			lipgloss.JoinVertical(
				lipgloss.Top,
				m.cachedViewport(),
				m.working(),
				m.footer(),
			),
		))
}

// cachedViewport avoids ANSI layout work on each editor keystroke. Content
// changes explicitly invalidate it; scrolling and geometry form the key.
func (m *messagesCmp) cachedViewport() string {
	if m.viewportCache == "" || m.viewportCacheOffset != m.viewport.YOffset() || m.viewportCacheXOffset != m.viewport.XOffset() || m.viewportCacheWidth != m.width || m.viewportCacheHeight != m.height {
		m.viewportCache = m.viewport.View()
		m.viewportCacheXOffset = m.viewport.XOffset()
		m.viewportCacheOffset, m.viewportCacheWidth, m.viewportCacheHeight = m.viewport.YOffset(), m.width, m.height
	}
	return m.viewportCache
}

type pendingToolCounts struct {
	tools     int
	subagents int
}

func (p pendingToolCounts) total() int {
	return p.tools + p.subagents
}

// A provider can reuse a correlation ID in the next turn. Walk events in
// order so an earlier result does not hide a later call with the same ID.
func countToolsWithoutResponse(messages []message.Message) pendingToolCounts {
	pending := map[string]string{}
	for _, msg := range messages {
		for _, call := range msg.ToolCalls() {
			if call.Finished {
				pending[call.ID] = call.Name
			}
		}
		for _, result := range msg.ToolResults() {
			delete(pending, result.ToolCallID)
		}
	}
	var counts pendingToolCounts
	for _, name := range pending {
		if name == agent.TaskToolName {
			counts.subagents++
		} else {
			counts.tools++
		}
	}
	return counts
}

// Never associate an old provider ID or a requested resume with another
// parent's child merely because its name matches an incoming event.
func (m *messagesCmp) matchesTaskSession(owner message.Message, call message.ToolCall, incoming string) bool {
	if call.Name != agent.TaskToolName || incoming == "" || incoming == owner.SessionID {
		return false
	}
	if call.TaskSessionID == incoming {
		return true
	}
	if taskChildID(call) != incoming {
		if !strings.Contains(call.Input, incoming) {
			return false
		}
		var params agent.TaskParams
		if json.Unmarshal([]byte(call.Input), &params) != nil || params.TaskID != incoming {
			return false
		}
	}
	child, err := m.app.Sessions.Get(context.Background(), incoming)
	return err == nil && child.ParentSessionID == owner.SessionID
}

func pendingTaskDescription(p pendingToolCounts) string {
	switch {
	case p.tools == 0:
		return fmt.Sprintf("Running %d subagents", p.subagents)
	case p.subagents == 0:
		return fmt.Sprintf("Running %d tools", p.tools)
	default:
		return fmt.Sprintf("Running %d tools and %d subagents", p.tools, p.subagents)
	}
}

func hasUnfinishedToolCalls(messages []message.Message) bool {
	toolCalls := make([]message.ToolCall, 0)
	for _, m := range messages {
		toolCalls = append(toolCalls, m.ToolCalls()...)
	}
	for _, v := range toolCalls {
		if !v.Finished {
			return true
		}
	}
	return false
}

func (m *messagesCmp) recomputeToolState() {
	m.cachedPending = countToolsWithoutResponse(m.messages)
	m.cachedUnfinished = hasUnfinishedToolCalls(m.messages)
}

func (m *messagesCmp) working() string {
	text := ""
	if m.IsAgentWorking() && len(m.messages) > 0 {
		t := theme.CurrentTheme()
		baseStyle := styles.BaseStyle()

		task := "Thinking"
		lastMessage := m.messages[len(m.messages)-1]
		if m.cachedPending.total() > 1 {
			task = pendingTaskDescription(m.cachedPending)
		} else if m.cachedPending.total() == 1 {
			if m.cachedPending.subagents == 1 {
				task = "Running subagent"
			} else {
				task = "Waiting for tool"
			}
		} else if m.cachedUnfinished {
			task = "Building tool call"
		} else if !lastMessage.IsFinished() {
			task = "Generating"
		}
		if task != "" {
			text += baseStyle.
				Width(m.width).
				Foreground(t.Primary()).
				Bold(true).
				Render(fmt.Sprintf("%s %s ", m.spinner.View(), task))
		}
	}
	return text
}

func (m *messagesCmp) help() string {
	t := theme.CurrentTheme()
	baseStyle := styles.BaseStyle()

	text := ""

	if m.app.ActiveAgent().IsBusy() {
		text += lipgloss.JoinHorizontal(
			lipgloss.Left,
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render("press "),
			baseStyle.Foreground(t.Text()).Bold(true).Render("esc"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" to cancel"),
		)
	} else {
		text += lipgloss.JoinHorizontal(
			lipgloss.Left,
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render("press "),
			baseStyle.Foreground(t.Text()).Bold(true).Render("enter"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" to send,"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" type"),
			baseStyle.Foreground(t.Text()).Bold(true).Render(" \\"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" to add a new line,"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" type"),
			baseStyle.Foreground(t.Text()).Bold(true).Render(" /"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" to command,"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" type"),
			baseStyle.Foreground(t.Text()).Bold(true).Render(" !"),
			baseStyle.Foreground(t.TextMuted()).Bold(true).Render(" for shell"),
		)
	}
	return text
}

// footer renders the status row below the working spinner: the queue
// affordance while messages are waiting, otherwise the key help.
//
// It MUST render exactly one line. The viewport is sized to m.height-2 (see
// SetSize), so this component may only emit two further rows — working() and
// footer(). A third row overflows the container's MaxHeight and the bottom
// line is silently clipped; that is how the queue banner used to swallow the
// help bar for the rest of the session. Overlong text is therefore truncated
// rather than wrapped.
func (m *messagesCmp) footer() string {
	text := m.queueBanner()
	if text == "" {
		text = m.help()
	}
	if m.width > 0 {
		text = ansi.Truncate(text, m.width, "…")
	}
	return styles.BaseStyle().
		Width(m.width).
		MaxHeight(1).
		Render(text)
}

// queueBanner renders the in-memory queue affordance when messages are
// waiting, replacing the help bar for as long as the queue is non-empty. It is
// styled distinctly from persisted chat messages (muted colour, no chat
// bubble) and advertises both queue keys: ctrl+g to inspect the queued text,
// ctrl+x to discard it. Returns "" when nothing is queued.
func (m *messagesCmp) queueBanner() string {
	if m.session.ID == "" {
		return ""
	}
	n := m.app.QueueLen(m.session.ID)
	if n == 0 {
		return ""
	}
	t := theme.CurrentTheme()
	baseStyle := styles.BaseStyle()
	noun := "message"
	if n != 1 {
		noun = "messages"
	}
	hints := "ctrl+g to view, ctrl+x to discard"
	if m.app.ActiveAgent().IsBusy() {
		// The help bar is hidden while the banner is up, so keep the cancel
		// hint reachable — a queue almost always means a running request.
		hints += ", esc to cancel"
	}
	return baseStyle.
		Foreground(t.TextMuted()).
		Italic(true).
		Render(fmt.Sprintf("%d %s queued — press %s", n, noun, hints))
}

func (m *messagesCmp) initialScreen() string {
	baseStyle := styles.BaseStyle()

	sections := []string{
		header(m.width),
		"",
	}

	if lspSection := lspsConfigured(m.width, m.app); lspSection != "" {
		sections = append(sections, lspSection)
	}

	if mcpSection := mcpServersConfigured(m.width, m.app); mcpSection != "" {
		sections = append(sections, "", mcpSection)
	}

	return baseStyle.Width(m.width).Render(
		lipgloss.JoinVertical(
			lipgloss.Top,
			sections...,
		),
	)
}

func (m *messagesCmp) updateScrollState() tea.Cmd {
	wasScrolledUp := m.userScrolledUp
	m.userScrolledUp = !m.viewport.AtBottom()
	if wasScrolledUp != m.userScrolledUp {
		if !m.userScrolledUp {
			m.newMessageCount = 0
		}
		return m.emitScrollState()
	}
	return nil
}

func (m *messagesCmp) emitScrollState() tea.Cmd {
	return util.CmdHandler(ScrollStateMsg{
		Locked:      m.userScrolledUp,
		NewMessages: m.newMessageCount,
	})
}

func (m *messagesCmp) rerender() {
	for _, msg := range m.messages {
		delete(m.cachedContent, msg.ID)
	}
	m.renderViewSync()
}

func (m *messagesCmp) SetSize(width, height int) tea.Cmd {
	if m.width == width && m.height == height {
		return nil
	}
	m.width = width
	m.height = height
	m.viewport.SetWidth(width)
	m.viewport.SetHeight(height - 2)
	m.attachments.SetWidth(width + 40)
	m.attachments.SetHeight(3)
	m.rerender()
	return m.renderVisibleToolDetails()
}

func (m *messagesCmp) GetSize() (int, int) {
	return m.width, m.height
}

func (m *messagesCmp) SetSession(session session.Session) tea.Cmd {
	if m.session.ID == session.ID {
		return nil
	}
	m.session = session
	m.recapContent = ""
	messages, err := m.app.Messages.List(context.Background(), session.ID)
	if err != nil {
		return util.ReportError(err)
	}
	m.messages = messages
	m.cachedContent = make(map[string]cacheItem)
	m.expandedToolDetails = nil
	m.taskMessages = make(map[string][]message.Message)
	for i, msg := range m.messages {
		for _, tc := range msg.ToolCalls() {
			key := taskChildID(tc)
			if key == "" {
				continue
			}
			childID := key
			if result := findToolResponse(tc.ID, m.messages[i+1:]); result != nil {
				var metadata agent.TaskResponseMetadata
				if json.Unmarshal([]byte(result.Metadata), &metadata) == nil && metadata.TaskID != "" {
					childID = metadata.TaskID // includes explicit resumes
				}
			}
			child, err := m.app.Sessions.Get(context.Background(), childID)
			if err != nil || child.ParentSessionID != msg.SessionID {
				continue
			}
			if taskMsgs, err := m.app.Messages.List(context.Background(), childID); err == nil {
				m.taskMessages[key] = taskMsgs
			}
		}
	}
	if len(m.messages) > 0 {
		m.currentMsgID = m.messages[len(m.messages)-1].ID
	}
	m.recomputeToolState()
	m.renderViewSync()
	m.viewport.GotoBottom()
	m.userScrolledUp = false
	m.newMessageCount = 0
	return tea.Batch(m.emitScrollState(), m.renderVisibleToolDetails())
}

func (m *messagesCmp) BindingKeys() []key.Binding {
	return []key.Binding{
		m.viewport.KeyMap.PageDown,
		m.viewport.KeyMap.PageUp,
		m.viewport.KeyMap.HalfPageUp,
		m.viewport.KeyMap.HalfPageDown,
	}
}

func NewMessagesCmp(app *app.App) tea.Model {
	s := spinner.New()
	s.Spinner = spinner.Points
	vp := viewport.New()
	attachmets := viewport.New()
	vp.KeyMap.PageUp = messageKeys.PageUp
	vp.KeyMap.PageDown = messageKeys.PageDown
	vp.KeyMap.HalfPageUp = messageKeys.HalfPageUp
	vp.KeyMap.HalfPageDown = messageKeys.HalfPageDown
	return &messagesCmp{
		app:           app,
		cachedContent: make(map[string]cacheItem),
		taskMessages:  make(map[string][]message.Message),
		viewport:      vp,
		spinner:       s,
		attachments:   attachmets,
	}
}
