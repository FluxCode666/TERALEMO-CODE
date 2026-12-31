package service

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// geminiThinkingParam 是上游模型接受的思考参数形态。
type geminiThinkingParam int

const (
	geminiThinkingParamNone geminiThinkingParam = iota
	geminiThinkingParamBudget
	geminiThinkingParamLevel
)

const (
	geminiThinkingBudgetLowMax         = 1024
	geminiThinkingBudgetMediumMax      = 8192
	gemini25ProMaxThinkingBudget       = 32768
	gemini25ProMinThinkingBudget       = 128
	gemini25FlashMaxThinkingBudget     = 24576
	gemini25FlashLiteMinThinkingBudget = 512
)

// Gemini 4 的兼容转发和模型目录共用同一份档位表。档位按从低到高排列。
// https://ai.google.dev/gemini-api/docs/thinking#thinking-levels
func gemini4ThinkingLevels(model string) (levels []string, defaultLevel string) {
	name := strings.ToLower(strings.TrimSpace(lastSegment(model)))
	if !strings.HasPrefix(name, "gemini-4-") && !strings.HasPrefix(name, "gemini-helium") {
		return nil, ""
	}
	if geminiThinkingParamForModel(name) != geminiThinkingParamLevel {
		return nil, ""
	}
	// 按完整系列名匹配，兼容 gemini-4-neon-001 等版本后缀。
	family, _, _ := strings.Cut(strings.TrimPrefix(name, "gemini-4-"), "-")
	switch {
	case name == "gemini-helium" || strings.HasPrefix(name, "gemini-helium-"):
		levels, defaultLevel = []string{"minimal", "low", "medium", "high", "xhigh"}, "high"
	case family == "hydrogen" || family == "neon":
		levels, defaultLevel = []string{"low", "medium", "high", "xhigh"}, "high"
	case family == "carbon" || family == "argon":
		levels, defaultLevel = []string{"low", "medium", "high"}, "medium"
	default:
		return nil, ""
	}
	if fixed := geminiModelThinkingTier(name); fixed != "" && fixed != "tiered" {
		return []string{fixed}, fixed
	}
	return levels, defaultLevel
}

// Gemini 2.5 使用 thinkingBudget，3 及以上和无版本号的 Helium 使用 thinkingLevel。
func geminiThinkingParamForModel(model string) geminiThinkingParam {
	name := strings.ToLower(strings.TrimSpace(lastSegment(model)))
	rest, ok := strings.CutPrefix(name, "gemini-")
	if !ok {
		return geminiThinkingParamNone
	}
	for _, kind := range []string{"image", "tts", "embedding", "live", "audio"} {
		if strings.Contains(rest, kind) {
			return geminiThinkingParamNone
		}
	}
	version, _, _ := strings.Cut(rest, "-")
	if version == "helium" {
		return geminiThinkingParamLevel
	}
	majorText, minorText, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorText)
	if err != nil {
		return geminiThinkingParamNone
	}
	minor := 0
	if minorText != "" {
		if minor, err = strconv.Atoi(minorText); err != nil {
			return geminiThinkingParamNone
		}
	}
	switch {
	case major >= 3:
		return geminiThinkingParamLevel
	case major == 2 && minor >= 5:
		return geminiThinkingParamBudget
	default:
		return geminiThinkingParamNone
	}
}

// 带档位后缀的模型由上游按名字选档，不再叠加思考档位参数。
func geminiModelThinkingTier(model string) string {
	name := strings.ToLower(strings.TrimSpace(model))
	idx := strings.LastIndexByte(name, '-')
	if idx < 0 {
		return ""
	}
	tier := name[idx+1:]
	switch tier {
	case "minimal", "low", "medium", "high", "xhigh", "max", "tiered":
		return tier
	}
	return ""
}

// claudeThinkingIntent 是 Anthropic 请求体里与思考相关的意图。
type claudeThinkingIntent struct {
	thinkingType string // enabled / adaptive / disabled / 空
	tier         string // minimal / low / medium / high / xhigh / 空
	budgetTokens int    // thinking.type=enabled 时的 budget_tokens
}

// parseClaudeThinkingIntent 读取 Anthropic 请求的思考参数。thinking.type=disabled 优先于
// output_config.effort。Chat Completions 经 Anthropic 桥接时 xhigh 会写成 max，
// 先保留最高档意图，再按实际的上游模型限制档位。
func parseClaudeThinkingIntent(claudeBody []byte) claudeThinkingIntent {
	intent := claudeThinkingIntent{
		thinkingType: strings.ToLower(strings.TrimSpace(gjson.GetBytes(claudeBody, "thinking.type").String())),
	}
	if intent.thinkingType == "disabled" {
		intent.tier = "minimal"
		return intent
	}
	effort := strings.ToLower(strings.TrimSpace(gjson.GetBytes(claudeBody, "output_config.effort").String()))
	switch effort {
	case "none":
		intent.tier = "minimal"
	case "minimal", "low", "medium", "high", "xhigh":
		intent.tier = effort
	case "max":
		intent.tier = "xhigh"
	}
	if intent.thinkingType == "enabled" {
		intent.budgetTokens = int(gjson.GetBytes(claudeBody, "thinking.budget_tokens").Int())
	}
	return intent
}

// claudeRequestEnablesThinking 判断 Anthropic 请求是否开启了思考输出。
func claudeRequestEnablesThinking(claudeBody []byte) bool {
	switch parseClaudeThinkingIntent(claudeBody).thinkingType {
	case "enabled", "adaptive":
		return true
	default:
		return false
	}
}

func geminiLevelForBudget(budget int) string {
	switch {
	case budget <= geminiThinkingBudgetLowMax:
		return "low"
	case budget <= geminiThinkingBudgetMediumMax:
		return "medium"
	default:
		return "high"
	}
}

// 固定档位模型以模型名为准。未指定档位时由上游使用默认值。
func gemini4CompatThinkingLevel(model, effort string) (string, bool) {
	levels, _ := gemini4ThinkingLevels(model)
	if len(levels) == 0 {
		return "", false
	}
	if len(levels) == 1 {
		return levels[0], true
	}
	switch effort {
	case "minimal":
		return levels[0], true
	case "xhigh", "max":
		return levels[len(levels)-1], true
	default:
		return effort, true
	}
}

func (intent claudeThinkingIntent) level() string {
	if intent.tier == "" && intent.budgetTokens > 0 {
		return geminiLevelForBudget(intent.budgetTokens)
	}
	return intent.tier
}

// geminiThinkingLevelFor 把思考意图映射为 thinkingLevel；返回空串表示交给模型默认档位。
func geminiThinkingLevelFor(model string, intent claudeThinkingIntent) string {
	tier := intent.level()
	if level, ok := gemini4CompatThinkingLevel(model, tier); ok {
		return level
	}
	name := strings.ToLower(strings.TrimSpace(lastSegment(model)))
	isFlash := strings.Contains(name, "flash")
	switch {
	case tier == "minimal" && !isFlash:
		return "low"
	case tier == "medium" && !isFlash && !strings.HasPrefix(name, "gemini-3.1-pro"):
		return "high"
	case tier == "xhigh":
		return "high"
	}
	return tier
}

// geminiThinkingBudgetFor 把思考意图映射为 Gemini 2.5 的 thinkingBudget；ok=false 表示交给
// 模型动态预算。Pro 不能关闭思考（最小 128，最大 32768），Flash 为 0–24576，
// Flash-Lite 的正预算最小 512。
func geminiThinkingBudgetFor(model string, intent claudeThinkingIntent) (budget int, ok bool) {
	name := strings.ToLower(model)
	isPro := strings.Contains(name, "pro")
	maxBudget, minPositive := gemini25FlashMaxThinkingBudget, 1
	switch {
	case isPro:
		maxBudget, minPositive = gemini25ProMaxThinkingBudget, gemini25ProMinThinkingBudget
	case strings.Contains(name, "flash-lite"):
		minPositive = gemini25FlashLiteMinThinkingBudget
	}
	switch intent.tier {
	case "minimal":
		if isPro {
			return gemini25ProMinThinkingBudget, true
		}
		return 0, true
	case "low":
		budget = geminiThinkingBudgetLowMax
	case "medium":
		budget = geminiThinkingBudgetMediumMax
	case "high", "xhigh":
		budget = maxBudget
	default:
		if intent.budgetTokens <= 0 {
			return 0, false
		}
		budget = intent.budgetTokens
	}
	budget = min(max(budget, minPositive), maxBudget)
	return budget, true
}

// applyGeminiCompatThinkingConfig 把兼容入口（Anthropic 形态请求体）的思考意图写进转换后的
// Gemini 请求 generationConfig.thinkingConfig。includeThoughts 为 true 时要求上游返回
// 思考摘要（thought=true 的 part）；思考被关闭（预算为 0）时不要求。
func applyGeminiCompatThinkingConfig(geminiReq, claudeBody []byte, upstreamModel string, includeThoughts bool) []byte {
	param := geminiThinkingParamForModel(upstreamModel)
	if param == geminiThinkingParamNone {
		return geminiReq
	}
	intent := parseClaudeThinkingIntent(claudeBody)
	out := geminiReq
	thinkingOff := false
	if geminiModelThinkingTier(upstreamModel) == "" {
		switch param {
		case geminiThinkingParamLevel:
			if level := geminiThinkingLevelFor(upstreamModel, intent); level != "" {
				out = setGeminiThinkingField(out, "thinkingLevel", level)
			}
		case geminiThinkingParamBudget:
			if budget, ok := geminiThinkingBudgetFor(upstreamModel, intent); ok {
				out = setGeminiThinkingField(out, "thinkingBudget", budget)
				thinkingOff = budget == 0
			}
		}
	}
	if includeThoughts && !thinkingOff {
		out = setGeminiThinkingField(out, "includeThoughts", true)
	}
	return out
}

func setGeminiThinkingField(body []byte, field string, value any) []byte {
	updated, err := sjson.SetBytes(body, "generationConfig.thinkingConfig."+field, value)
	if err != nil {
		return body
	}
	return updated
}

// isGeminiThoughtPart 判断响应 part 是否为思考摘要。
func isGeminiThoughtPart(part map[string]any) bool {
	thought, _ := part["thought"].(bool)
	return thought
}

// dropClaudeHistoryThinkingBlocks 删除 Anthropic 请求历史消息里的 thinking/redacted_thinking 块，
// 只含思考块的消息整条删除；与 convertClaudeMessagesToGeminiContents 的取舍一致，供签名降级
// 重试在把思考块改写成正文之前使用。
func dropClaudeHistoryThinkingBlocks(claudeBody []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(claudeBody, &req); err != nil {
		return claudeBody
	}
	messages, ok := req["messages"].([]any)
	if !ok {
		return claudeBody
	}
	changed := false
	kept := make([]any, 0, len(messages))
	for _, m := range messages {
		mm, ok := m.(map[string]any)
		if !ok {
			kept = append(kept, m)
			continue
		}
		blocks, ok := mm["content"].([]any)
		if !ok {
			kept = append(kept, m)
			continue
		}
		filtered := make([]any, 0, len(blocks))
		for _, block := range blocks {
			if bm, ok := block.(map[string]any); ok {
				if bt, _ := bm["type"].(string); bt == "thinking" || bt == "redacted_thinking" {
					continue
				}
			}
			filtered = append(filtered, block)
		}
		if len(filtered) == len(blocks) {
			kept = append(kept, m)
			continue
		}
		// 原消息是多块，转换器会过滤空白正文块；删掉思考块后同样过滤，避免剩下的单块空白正文被原样发出。
		nonBlank := filtered[:0]
		for _, block := range filtered {
			if bm, ok := block.(map[string]any); ok {
				if bt, _ := bm["type"].(string); bt == "text" {
					if text, _ := bm["text"].(string); strings.TrimSpace(text) == "" {
						continue
					}
				}
			}
			nonBlank = append(nonBlank, block)
		}
		filtered = nonBlank
		changed = true
		if len(filtered) == 0 {
			continue
		}
		mm["content"] = filtered
		kept = append(kept, mm)
	}
	if !changed {
		return claudeBody
	}
	req["messages"] = kept
	out, err := json.Marshal(req)
	if err != nil {
		return claudeBody
	}
	return out
}

// dropChatReasoningContentParts 删除 Chat Completions assistant 消息 content 数组里
// type 为 thinking/reasoning 的部分；字符串形态的 content 原样返回。
func dropChatReasoningContentParts(content json.RawMessage) json.RawMessage {
	if !bytes.HasPrefix(bytes.TrimSpace(content), []byte("[")) {
		return content
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(content, &parts); err != nil {
		return content
	}
	kept := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		switch gjson.GetBytes(part, "type").String() {
		case "thinking", "reasoning":
			continue
		}
		kept = append(kept, part)
	}
	if len(kept) == len(parts) {
		return content
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return content
	}
	return out
}
