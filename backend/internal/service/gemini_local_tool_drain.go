package service

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// geminiLocalToolDrainHeader 是 vm2api/open-agy 在零 token 本地工具续传 drain 响应上
// 下发的显式标识头：该请求只从同一模型回合的挂起工具队列中弹出下一个工具调用，
// 完整 token 用量已在父回合结清，下游网关不应重复记录 0/0 usage_logs 或重复按次计费。
const geminiLocalToolDrainHeader = "x-vm2api-local-tool-drain"

func hasExplicitGeminiLocalToolDrainHeader(headers http.Header) bool {
	if headers == nil {
		return false
	}
	v := strings.TrimSpace(headers.Get(geminiLocalToolDrainHeader))
	return v == "1" || strings.EqualFold(v, "true")
}

// isGeminiModelTurn 判断一条原始 Gemini contents 条目是否代表模型输出。
// 与 vm2api 的 is_gemini_model_turn 保持一致：google-genai-sdk (agy) 回传工具结果时，
// 会把 functionResponse 放在独立的 role:"model" 条目里（且 parts 全部是对象型 functionResponse，
// 不混排 functionCall / text）。这类条目属于工具结果，不应被误判成上一轮模型输出的边界。
func isGeminiModelTurn(turn gjson.Result) bool {
	if strings.TrimSpace(turn.Get("role").String()) != "model" {
		return false
	}
	parts := turn.Get("parts")
	if !parts.IsArray() {
		return true
	}
	partSlice := parts.Array()
	if len(partSlice) == 0 {
		return true
	}
	allFunctionResponses := true
	for _, part := range partSlice {
		fr := part.Get("functionResponse")
		if !fr.Exists() {
			fr = part.Get("function_response")
		}
		if !fr.Exists() || !fr.IsObject() {
			allFunctionResponses = false
			break
		}
		fc := part.Get("functionCall")
		if !fc.Exists() {
			fc = part.Get("function_call")
		}
		if fc.Exists() && fc.Type != gjson.Null {
			allFunctionResponses = false
			break
		}
		if text := part.Get("text"); text.Exists() && text.Type != gjson.Null {
			allFunctionResponses = false
			break
		}
	}
	return !allFunctionResponses
}

// geminiRequestHasTrailingToolResults 判断 Gemini 原生请求体末尾（上一条模型输出之后）
// 是否携带了工具结果（functionResponse / function_response）。
func geminiRequestHasTrailingToolResults(body []byte) bool {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return false
	}
	contents := gjson.GetBytes(body, "contents")
	if !contents.IsArray() {
		return false
	}
	turns := contents.Array()
	for i := len(turns) - 1; i >= 0; i-- {
		turn := turns[i]
		if isGeminiModelTurn(turn) {
			break
		}
		parts := turn.Get("parts")
		if !parts.IsArray() {
			continue
		}
		for _, part := range parts.Array() {
			fr := part.Get("functionResponse")
			if !fr.Exists() {
				fr = part.Get("function_response")
			}
			if fr.Exists() && fr.IsObject() {
				return true
			}
		}
	}
	return false
}

// geminiInspectPayloadContent 检查单条或数组形态的 Gemini 响应载荷中是否包含工具调用
// (functionCall) 或可见内容产出（非空 text/thought、inlineData、executableCode、codeExecutionResult）。
func geminiInspectPayloadContent(payload []byte) (hasFunctionCall bool, hasVisibleOutput bool) {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return false, false
	}
	parsed := gjson.ParseBytes(payload)
	if parsed.IsArray() {
		parsed.ForEach(func(_, item gjson.Result) bool {
			fc, vis := geminiInspectResponseObject(item)
			hasFunctionCall = hasFunctionCall || fc
			hasVisibleOutput = hasVisibleOutput || vis
			return !(hasFunctionCall && hasVisibleOutput)
		})
		return hasFunctionCall, hasVisibleOutput
	}
	return geminiInspectResponseObject(parsed)
}

func geminiInspectResponseObject(obj gjson.Result) (hasFunctionCall bool, hasVisibleOutput bool) {
	if !obj.IsObject() {
		return false, false
	}
	if inner := obj.Get("response"); inner.Exists() && inner.IsObject() {
		obj = inner
	}
	candidates := obj.Get("candidates")
	if !candidates.IsArray() {
		return false, false
	}
	candidates.ForEach(func(_, cand gjson.Result) bool {
		parts := cand.Get("content.parts")
		if !parts.IsArray() {
			return true
		}
		parts.ForEach(func(_, part gjson.Result) bool {
			if !part.IsObject() {
				return true
			}
			fc := part.Get("functionCall")
			if !fc.Exists() {
				fc = part.Get("function_call")
			}
			if fc.Exists() && fc.IsObject() {
				hasFunctionCall = true
			}
			if text := part.Get("text"); text.Exists() && text.Type == gjson.String && text.String() != "" {
				hasVisibleOutput = true
			}
			if inline := part.Get("inlineData"); inline.Exists() && inline.IsObject() {
				hasVisibleOutput = true
			}
			if inline := part.Get("inline_data"); inline.Exists() && inline.IsObject() {
				hasVisibleOutput = true
			}
			if code := part.Get("executableCode"); code.Exists() && code.IsObject() {
				hasVisibleOutput = true
			}
			if code := part.Get("executable_code"); code.Exists() && code.IsObject() {
				hasVisibleOutput = true
			}
			if execRes := part.Get("codeExecutionResult"); execRes.Exists() && execRes.IsObject() {
				hasVisibleOutput = true
			}
			if execRes := part.Get("code_execution_result"); execRes.Exists() && execRes.IsObject() {
				hasVisibleOutput = true
			}
			return !(hasFunctionCall && hasVisibleOutput)
		})
		return !(hasFunctionCall && hasVisibleOutput)
	})
	return hasFunctionCall, hasVisibleOutput
}

// mergeGeminiUsage 将新分片解析出的累计 usageMetadata 合并到 dst 中。
// 防止末尾分片携带空或全零 usageMetadata 时将前面已观测到的非零用量覆盖归零。
func mergeGeminiUsage(dst *ClaudeUsage, src *ClaudeUsage) {
	if dst == nil || src == nil {
		return
	}
	if dst.hasObservedTokens() && !src.hasObservedTokens() {
		return
	}
	*dst = *src
}

func isBillableGeminiForwardResult(usage *ClaudeUsage, imageCount, searchCount int, audio *AudioUsage, cacheStorage float64) bool {
	return usage.hasObservedTokens() ||
		imageCount > 0 ||
		searchCount > 0 ||
		audio != nil ||
		cacheStorage > 0
}

// shouldSkipGeminiUsageRecord 决定一次 Gemini 转发是否跳过 usage_logs 入库与计费：
//  1. 任何观测到可计费产出（token / 图片 / 搜索 / 语音 / 缓存存储）的请求绝不跳过；
//  2. countTokens 仅估算 token，不是模型生成请求，跳过入库；
//  3. 带内错误信封（geminiSignalError）或空流/空响应（geminiSignalAbnormalStop）且无任何计费产出时，
//     错误已通过 ops_error_logs 记录，跳过 0/0 usage_logs 入库；
//  4. 零 token 本地工具续传 drain：
//     - 显式携带上游头 x-vm2api-local-tool-drain: 1（vm2api / 多级 sub2api 透传），直接跳过；
//     - 兜底兼容剥离了自定义头的中间中转：请求末尾携带工具结果且响应只返回了 functionCall（无文本/思考/媒体）且零 token。
func shouldSkipGeminiUsageRecord(
	headers http.Header,
	requestBody []byte,
	action string,
	sawFunctionCall bool,
	sawVisibleOutput bool,
	clientDisconnect bool,
	signalKind geminiResponseSignalKind,
	billable bool,
) bool {
	if billable {
		return false
	}
	if action == "countTokens" {
		return true
	}
	if signalKind == geminiSignalError || signalKind == geminiSignalAbnormalStop {
		return true
	}
	if clientDisconnect || signalKind != geminiSignalNone {
		return false
	}
	if hasExplicitGeminiLocalToolDrainHeader(headers) {
		return true
	}
	return geminiRequestHasTrailingToolResults(requestBody) && sawFunctionCall && !sawVisibleOutput
}
