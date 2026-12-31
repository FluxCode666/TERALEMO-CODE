package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

func geminiNativeThinkingConfig(body []byte) gjson.Result {
	config := gjson.GetBytes(body, "generationConfig")
	if !config.Exists() {
		config = gjson.GetBytes(body, "generation_config")
	}
	thinking := config.Get("thinkingConfig")
	if !thinking.Exists() {
		thinking = config.Get("thinking_config")
	}
	return thinking
}

// generateContent nests the level inside thinkingConfig. Interactions puts it
// directly in generation_config. Only an explicit level sets a billing tier.
func geminiExplicitThinkingLevel(config gjson.Result) *string {
	level := config.Get("thinkingLevel")
	if !level.Exists() {
		level = config.Get("thinking_level")
	}
	effort := strings.ToLower(strings.TrimSpace(level.String()))
	switch effort {
	case "minimal", "low", "medium", "high", "xhigh":
		return &effort
	default:
		return nil
	}
}

// ExtractGeminiReasoningEffortFromBody reads the explicit generateContent level for routing and usage.
func ExtractGeminiReasoningEffortFromBody(body []byte) *string {
	return geminiExplicitThinkingLevel(geminiNativeThinkingConfig(body))
}

// A fixed Gemini 4 variant carries its level in the upstream model ID. The
// compatibility converter deliberately omits thinkingLevel for those models.
func geminiCompatReasoningEffort(model string, config gjson.Result) *string {
	if levels, _ := gemini4ThinkingLevels(model); len(levels) == 1 {
		return &levels[0]
	}
	return geminiExplicitThinkingLevel(config)
}
