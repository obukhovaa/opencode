package models

import (
	"math"
	"testing"
)

func TestClaude56Catalog(t *testing.T) {
	for _, tc := range []struct {
		id       ModelID
		provider ModelProvider
		api      string
		input    float64
	}{
		{Claude56Opus, ProviderAnthropic, "claude-opus-5-6", 4},
		{Claude56Sonnet, ProviderAnthropic, "claude-sonnet-5-6", 2},
		{BedrockOpus56, ProviderBedrock, "global.anthropic.claude-opus-5-6", 4},
		{BedrockSonnet56, ProviderBedrock, "global.anthropic.claude-sonnet-5-6", 2},
		{BedrockUSOpus56, ProviderBedrock, "us.anthropic.claude-opus-5-6", 4.4},
		{BedrockUSSonnet56, ProviderBedrock, "us.anthropic.claude-sonnet-5-6", 2.2},
		{BedrockINSonnet56, ProviderBedrock, "in.anthropic.claude-sonnet-5-6", 2.2},
		{VertexAIOpus56, ProviderVertexAI, "claude-opus-5-6", 4},
		{VertexAISonnet56, ProviderVertexAI, "claude-sonnet-5-6", 2},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			m, ok := SupportedModels[tc.id]
			if !ok || m.ID != tc.id || m.Provider != tc.provider || m.APIModel != tc.api || m.BedrockOpenAIChat() {
				t.Fatalf("incorrect registration: %+v", m)
			}
			if m.ContextWindow != 1_000_000 || m.DefaultMaxTokens != 128_000 || m.LongContextThreshold != 0 || m.DefaultReasoningEffort != "medium" || !m.SupportsAttachments || !m.SupportsAdaptiveThinking || !m.SupportsTaskBudget || !m.SupportsToolSearch || !m.RejectsForcedToolChoice {
				t.Fatalf("incorrect capabilities: %+v", m)
			}
			for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
				if err := ValidateReasoningEffort(m, effort); err != nil {
					t.Error(err)
				}
			}
			rates := []float64{m.CostPer1MIn, m.CostPer1MOut, m.CostPer1MInCached, m.CostPer1MOutCached}
			for i, factor := range []float64{1, 5, 1.25, 0.05} {
				if math.Abs(rates[i]-tc.input*factor) > 1e-9 {
					t.Fatalf("unexpected input, output, write, read rates: %v", rates)
				}
			}
		})
	}
}
