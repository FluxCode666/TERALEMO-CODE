package service

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func hasBlankOrMissingCallIDResult(item gjson.Result) bool {
	callID := item.Get("call_id")
	switch callID.Type {
	case gjson.Null:
		return true
	case gjson.String:
		return strings.TrimSpace(callID.Str) == ""
	default:
		return false
	}
}

func hasBlankOrMissingCallIDMap(item map[string]any) bool {
	if raw, exists := item["call_id"]; exists && raw != nil {
		callID, ok := raw.(string)
		if !ok || strings.TrimSpace(callID) != "" {
			return false
		}
	}
	return true
}

// isStandaloneFunctionCallOutputItem 是 apicompat.IsStandaloneFunctionCallOutput 的
// 已解码版本，两者语义必须一致。
func isStandaloneFunctionCallOutputItem(item map[string]any) bool {
	itemType, _ := item["type"].(string)
	if strings.TrimSpace(itemType) != "function_call_output" {
		return false
	}
	if !hasBlankOrMissingCallIDMap(item) {
		return false
	}
	return hasNonEmptyString(item["name"])
}

// isServerToolSearchCall / isServerToolSearchOutput 识别 OpenAI 服务端执行的
// tool_search 历史项（execution=="server" 且无 call_id）。它们不对应客户端工具调用。
func isServerToolSearchItemResult(item gjson.Result, wantType string) bool {
	if !item.IsObject() || strings.TrimSpace(item.Get("type").String()) != wantType {
		return false
	}
	exec := item.Get("execution")
	if exec.Type != gjson.String || !strings.EqualFold(strings.TrimSpace(exec.Str), "server") {
		return false
	}
	return hasBlankOrMissingCallIDResult(item)
}

func isServerToolSearchItemMap(item map[string]any, wantType string) bool {
	if item == nil {
		return false
	}
	itemType, _ := item["type"].(string)
	if strings.TrimSpace(itemType) != wantType {
		return false
	}
	exec, ok := item["execution"].(string)
	if !ok || !strings.EqualFold(strings.TrimSpace(exec), "server") {
		return false
	}
	return hasBlankOrMissingCallIDMap(item)
}

func isServerToolSearchCall(item gjson.Result) bool {
	return isServerToolSearchItemResult(item, "tool_search_call")
}

func isServerToolSearchOutput(item gjson.Result) bool {
	return isServerToolSearchItemResult(item, "tool_search_output")
}

func isServerToolSearchCallItem(item map[string]any) bool {
	return isServerToolSearchItemMap(item, "tool_search_call")
}

func isServerToolSearchOutputItem(item map[string]any) bool {
	return isServerToolSearchItemMap(item, "tool_search_output")
}

func isUnpairedServerToolSearchItem(item map[string]any) bool {
	return isServerToolSearchCallItem(item) || isServerToolSearchOutputItem(item)
}

// isPairedToolCallOutputItem 判断 input item 是否为需要与工具调用配对的输出。
// Codex 注入的独立上下文（见 apicompat.IsStandaloneFunctionCallOutput）以及
// 服务端 tool_search_output（无 call_id）不对应客户端调用，不能参与续链判定。
func isPairedToolCallOutputItem(item gjson.Result) bool {
	return isCodexToolCallOutputItemType(item.Get("type").String()) &&
		!apicompat.IsStandaloneFunctionCallOutput(item) &&
		!isServerToolSearchOutput(item)
}

// ResponsesInputHasStandaloneFunctionCallOutput 只读扫描 input，供请求热路径在完整
// 解码前快速判断是否需要改写。
func ResponsesInputHasStandaloneFunctionCallOutput(body []byte) bool {
	if !bytes.Contains(body, []byte("function_call_output")) {
		return false
	}
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return false
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		found = apicompat.IsStandaloneFunctionCallOutput(item)
		return !found
	})
	return found
}

// LowerOpenAIResponsesStandaloneOutputs 把请求体 input 中的独立上下文输出改写为 user
// 消息，用于 HTTP Responses 出口。带 encrypted_content 的条目无法等价改写，原样保留。
func LowerOpenAIResponsesStandaloneOutputs(body []byte) ([]byte, bool) {
	if !ResponsesInputHasStandaloneFunctionCallOutput(body) {
		return body, false
	}
	input := json.RawMessage(gjson.GetBytes(body, "input").Raw)
	lowered, changed := apicompat.LowerStandaloneFunctionCallOutputs(input, apicompat.StandaloneOutputOptions{})
	if !changed {
		return body, false
	}
	rebuilt, err := sjson.SetRawBytes(body, "input", lowered)
	if err != nil {
		return body, false
	}
	return rebuilt, true
}
