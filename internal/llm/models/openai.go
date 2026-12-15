package models

const (
	ProviderOpenAI ModelProvider = "openai"
	GPT63Astra     ModelID       = "gpt-6.3-astra"
	GPT62Sol       ModelID       = "gpt-6.2-sol"
)

var OpenAIModels = map[ModelID]Model{
	GPT63Astra: gpt6Model(GPT63Astra, "GPT-6.3 Astra", 8),
	GPT62Sol:   gpt6Model(GPT62Sol, "GPT-6.2 Sol", 2),
}

// GPT-6.2 Sol and GPT-6.3 Astra share the same ratios. The cache fields
// represent writes and reads respectively, as consumed by CalculateCost.
func gpt6Model(id ModelID, name string, input float64) Model {
	return Model{
		ID:                              id,
		Name:                            name,
		Provider:                        ProviderOpenAI,
		APIModel:                        string(id),
		CostPer1MIn:                     input,
		CostPer1MOut:                    input * 5,
		CostPer1MInCached:               input * 1.25,
		CostPer1MOutCached:              input * 0.05,
		ContextWindow:                   1_050_000,
		DefaultMaxTokens:                128_000,
		CanReason:                       true,
		SupportsXHighThinking:           true,
		SupportsMaximumThinking:         true,
		SupportsAttachments:             true,
		LongContextThreshold:            272_000,
		LongContextCostMultiplier:       2,
		LongContextOutputCostMultiplier: 1.5,
		DefaultReasoningEffort:          ReasoningEffortMedium,
	}
}
