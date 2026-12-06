package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	agentregistry "github.com/opencode-ai/opencode/internal/agent"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/logging"
)

func mcpCompositionEnabled(info agentregistry.AgentInfo, cfg *config.Config) bool {
	if cfg == nil || cfg.MCPComposition == nil ||
		(cfg.MCPComposition.Mode != config.MCPCompositionAuto && len(cfg.MCPComposition.ReadTools) == 0) {
		return false
	}
	if info.AllowTools != nil {
		return slices.Contains(info.AllowTools, tools.MCPComposeToolName)
	}
	return info.Tools[tools.MCPComposeToolName]
}

func filterCompositionNameCollision(all []tools.BaseTool) []tools.BaseTool {
	builtin := false
	count := 0
	for _, tool := range all {
		if tool.Info().Name == tools.MCPComposeToolName {
			count++
			builtin = builtin || tools.IsMCPCompositionTool(tool)
		}
	}
	if !builtin || count < 2 {
		return all
	}
	logging.Warn("mcp_compose disabled because its name conflicts with another tool")
	return slices.DeleteFunc(all, func(tool tools.BaseTool) bool { return tool.Info().Name == tools.MCPComposeToolName })
}

func (a *agent) compositionConfig(ctx context.Context) (*config.Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tools.IsToolDenied(ctx, tools.MCPComposeToolName) {
		return nil, errors.New("MCP composition is denied by the flow step")
	}
	sessionID, messageID := tools.GetContextValues(ctx)
	if a.reg == nil || sessionID == "" || messageID == "" || tools.GetAgentID(ctx) != a.agentID {
		return nil, errors.New("composition context is unavailable")
	}
	info, ok := a.reg.Get(string(a.agentID))
	cfg := config.Get()
	if !ok || !mcpCompositionEnabled(info, cfg) || !a.reg.IsToolEnabled(string(a.agentID), tools.MCPComposeToolName) {
		return nil, errors.New("MCP composition is not enabled")
	}
	return cfg, nil
}

func (a *agent) compositionChildTool(ctx context.Context, name string) (tools.BaseTool, error) {
	cfg, err := a.compositionConfig(ctx)
	if err != nil {
		return nil, err
	}
	var found tools.BaseTool
	for _, candidate := range a.resolveTools() {
		if candidate.Info().Name != name {
			continue
		}
		if found != nil {
			return nil, errors.New("MCP tool name is ambiguous")
		}
		found = candidate
	}
	if a.compositionLeaf(ctx, cfg, name, found) == nil {
		return nil, errors.New("MCP tool is not eligible for composition")
	}
	return found, nil
}

func (a *agent) compositionLeaf(ctx context.Context, cfg *config.Config, name string, candidate tools.BaseTool) *mcpTool {
	if tools.IsToolDenied(ctx, name) || !a.reg.IsToolEnabled(string(a.agentID), name) {
		return nil
	}
	if wrapped, ok := candidate.(*tools.DeferredWrapper); ok {
		// Discovery controls schema delivery, not authorization.
		candidate = wrapped.Unwrap()
	}
	leaf, ok := candidate.(*mcpTool)
	if !ok || !composeReadEligible(cfg.MCPComposition, name, leaf.tool.Annotations.ReadOnlyHint) {
		return nil
	}
	if server, ok := cfg.MCPServers[leaf.mcpName]; !ok || server.Disabled {
		return nil
	}
	return leaf
}

func (a *agent) compositionCatalog(ctx context.Context) []tools.CompositionToolDescription {
	cfg, err := a.compositionConfig(ctx)
	if err != nil {
		return nil
	}
	candidates := map[string]tools.BaseTool{}
	for _, tool := range a.resolveTools() {
		name := tool.Info().Name
		if _, exists := candidates[name]; exists {
			candidates[name] = nil
		} else {
			candidates[name] = tool
		}
	}
	var result []tools.CompositionToolDescription
	for name, candidate := range candidates {
		leaf := a.compositionLeaf(ctx, cfg, name, candidate)
		if leaf == nil {
			continue
		}
		def := leaf.tool
		input := map[string]any{"type": def.InputSchema.Type, "properties": def.InputSchema.Properties, "required": def.InputSchema.Required}
		var output map[string]any
		if def.OutputSchema.Type != "" {
			output = map[string]any{"type": def.OutputSchema.Type, "properties": def.OutputSchema.Properties, "required": def.OutputSchema.Required}
		}
		if len(def.RawInputSchema) != 0 && len(def.RawInputSchema) <= 64*1024 {
			var raw map[string]any
			if json.Unmarshal(def.RawInputSchema, &raw) == nil && raw != nil {
				input = raw
			}
		}
		if len(def.RawOutputSchema) != 0 && len(def.RawOutputSchema) <= 64*1024 {
			_ = json.Unmarshal(def.RawOutputSchema, &output)
		}
		result = append(result, tools.CompositionToolDescription{Name: name, Description: def.Description, Input: input, Output: output})
	}
	return result
}

func composeReadEligible(cfg *config.MCPCompositionConfig, name string, readOnly *bool) bool {
	if readOnly != nil && !*readOnly {
		return false
	}
	return slices.Contains(cfg.ReadTools, name) || cfg.Mode == config.MCPCompositionAuto && readOnly != nil && *readOnly
}
