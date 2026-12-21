package agent

import (
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
	"github.com/opencode-ai/opencode/internal/session"
)

// NewForTest builds the agent loop over the given provider, stores and tools,
// without the registry, factory, MCP and hook wiring NewAgent does, so tests
// of packages that drive an agent (the chat bridge) can run real turns against
// a scripted provider. config must be loaded. It is only for use in tests and
// must not be called in production code.
func NewForTest(p provider.Provider, sessions session.Service, messages message.Service, ts []tools.BaseTool) Service {
	toolsCh := make(chan tools.BaseTool, len(ts))
	for _, t := range ts {
		toolsCh <- t
	}
	close(toolsCh)
	return &agent{
		Broker:   pubsub.NewBroker[AgentEvent](),
		sessions: sessions,
		messages: messages,
		agentID:  config.AgentName("coder"),
		toolsCh:  toolsCh,
		provider: p,
	}
}
