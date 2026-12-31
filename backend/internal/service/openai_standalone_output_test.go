package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const standaloneGoalItem = `{"type":"function_call_output","id":"fco_1","namespace":"agent","name":"goal_objective","output":"ship it"}`

func TestStandaloneOutputPredicatesAgree(t *testing.T) {
	for _, raw := range []string{
		standaloneGoalItem,
		`{"type":"function_call_output","call_id":null,"name":"a","output":"x"}`,
		`{"type":"function_call_output","call_id":" ","name":"a","output":"x"}`,
		`{"type":"function_call_output","call_id":3,"name":"a","output":"x"}`,
		`{"type":"function_call_output","call_id":"call_1","name":"a","output":"x"}`,
		`{"type":"function_call_output","output":"x"}`,
		`{"type":"function_call_output","name":7,"output":"x"}`,
		`{"type":"custom_tool_call_output","name":"a","output":"x"}`,
		`{"type":"message","role":"user"}`,
	} {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
		require.Equal(t, apicompat.IsStandaloneFunctionCallOutput(gjson.Parse(raw)), isStandaloneFunctionCallOutputItem(decoded), raw)
	}
}

func TestStandaloneOutputIsNotAContinuationSignal(t *testing.T) {
	onlyStandalone := []byte(`{"input":[` + standaloneGoalItem + `]}`)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(onlyStandalone, &decoded))

	require.False(t, HasFunctionCallOutput(decoded))
	require.False(t, HasFunctionCallOutputMissingCallID(decoded))
	require.Equal(t, FunctionCallOutputValidation{}, ValidateFunctionCallOutputContextBytes(onlyStandalone))
	require.Equal(t, FunctionCallOutputValidation{}, ValidateFunctionCallOutputContext(decoded))
	require.False(t, openAIWSRawPayloadHasToolCallOutput(onlyStandalone))
	require.False(t, openAIWSRawItemsHasFunctionCallOutput([]json.RawMessage{json.RawMessage(standaloneGoalItem)}))

	// 同一帧里真正的工具输出仍须按 call_id 判定，独立上下文不能让它变成“不可关联”。
	mixed := []byte(`{"input":[` + standaloneGoalItem + `,{"type":"function_call","call_id":"call_1","name":"exec","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	coverage := AnalyzeToolCallOutputContextCoverageBytes(mixed)
	require.True(t, coverage.HasFunctionCallOutput)
	require.True(t, coverage.ContextCoversAllCallIDs)

	delta := []byte(`{"input":[` + standaloneGoalItem + `,{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	decoded = nil
	require.NoError(t, json.Unmarshal(delta, &decoded))
	signals := AnalyzeToolContinuationSignals(decoded)
	require.True(t, shouldInferIngressFunctionCallOutputPreviousResponseID(true, 2, signals, "", "resp_prev"),
		"WS 增量轮混入 goal 上下文时仍要为真实工具输出补上续链锚点")
}

func TestFilterCodexInputDoesNotInventCallIDForStandaloneOutput(t *testing.T) {
	var standalone, legacy map[string]any
	require.NoError(t, json.Unmarshal([]byte(standaloneGoalItem), &standalone))
	require.NoError(t, json.Unmarshal([]byte(`{"type":"function_call_output","id":"call_legacy","output":"ok"}`), &legacy))

	for _, preserve := range []bool{true, false} {
		filtered := filterCodexInput([]any{standalone, legacy}, preserve)
		require.Len(t, filtered, 2)
		item, ok := filtered[0].(map[string]any)
		require.True(t, ok)
		require.NotContains(t, item, "call_id")
		require.Equal(t, "goal_objective", item["name"])
		paired, ok := filtered[1].(map[string]any)
		require.True(t, ok)
		require.NotEmpty(t, paired["call_id"], "未命名的旧格式输出仍从 id 恢复 call_id")
	}
}

func TestStripInputNamespacesKeepsStandaloneOutput(t *testing.T) {
	body := []byte(`{"input":[` + standaloneGoalItem + `,{"type":"message","role":"user","namespace":"leftover","content":"x"}]}`)

	kept, err := stripOpenAIResponsesInputNamespaces(body, true)
	require.NoError(t, err)
	require.Equal(t, "agent", gjson.GetBytes(kept, "input.0.namespace").String())
	require.False(t, gjson.GetBytes(kept, "input.1.namespace").Exists())

	compact, err := stripOpenAIResponsesInputNamespaces(body, false)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(compact, "input.0.namespace").Exists())
}

func TestPrepareOpenAIWSHTTPBridgeBodyLowersStandaloneOutput(t *testing.T) {
	body, err := prepareOpenAIWSHTTPBridgeBody(nil, []byte(`{"type":"response.create","model":"gpt-5","input":[`+standaloneGoalItem+`]}`))
	require.NoError(t, err)
	require.Equal(t, "message", gjson.GetBytes(body, "input.0.type").String())
	require.Equal(t, "<external_goal_objective>ship it</external_goal_objective>", gjson.GetBytes(body, "input.0.content.0.text").String())
}

const (
	serverToolSearchCallItem   = `{"type":"tool_search_call","id":"tsc_1","execution":"server","arguments":{"paths":["weather"]}}`
	serverToolSearchOutputItem = `{"type":"tool_search_output","id":"tso_1","execution":"server","status":"completed","tools":[{"type":"function","name":"get_weather"}]}`
)

func TestServerToolSearchPredicatesAgree(t *testing.T) {
	for _, raw := range []string{
		serverToolSearchCallItem,
		serverToolSearchOutputItem,
		`{"type":"tool_search_output","call_id":null,"execution":"server","tools":[]}`,
		`{"type":"tool_search_output","call_id":" ","execution":"SERVER","tools":[]}`,
		`{"type":"tool_search_output","call_id":7,"execution":"server","tools":[]}`,
		`{"type":"tool_search_output","call_id":"call_1","execution":"server","tools":[]}`,
		`{"type":"tool_search_output","execution":"client","tools":[]}`,
		`{"type":"tool_search_output","tools":[]}`,
		`{"type":"tool_search_call","call_id":"call_1","execution":"server"}`,
		`{"type":"tool_search_call","execution":"client"}`,
	} {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
		require.Equal(t, isServerToolSearchCall(gjson.Parse(raw)), isServerToolSearchCallItem(decoded), raw)
		require.Equal(t, isServerToolSearchOutput(gjson.Parse(raw)), isServerToolSearchOutputItem(decoded), raw)
	}
}

func TestServerToolSearchWithoutCallIDIsNotPairedContinuation(t *testing.T) {
	onlyServerSearch := []byte(`{"input":[` + serverToolSearchCallItem + `,` + serverToolSearchOutputItem + `]}`)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(onlyServerSearch, &decoded))

	require.False(t, NeedsToolContinuation(decoded))
	require.False(t, HasFunctionCallOutput(decoded))
	require.False(t, HasFunctionCallOutputMissingCallID(decoded))
	require.Equal(t, FunctionCallOutputValidation{}, ValidateFunctionCallOutputContextBytes(onlyServerSearch))
	require.Equal(t, FunctionCallOutputValidation{}, ValidateFunctionCallOutputContext(decoded))
	require.False(t, openAIWSRawPayloadHasToolCallOutput(onlyServerSearch))
	require.False(t, openAIWSRawItemsHasFunctionCallOutput([]json.RawMessage{json.RawMessage(serverToolSearchOutputItem)}))

	mixed := []byte(`{"input":[` + serverToolSearchCallItem + `,` + serverToolSearchOutputItem + `,{"type":"function_call","call_id":"call_1","name":"foo","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
	cov := AnalyzeToolCallOutputContextCoverageBytes(mixed)
	require.True(t, cov.HasFunctionCallOutput)
	require.True(t, cov.ContextCoversAllCallIDs)

	// Historical WS replay keeps server tool_search_call even though it has no call_id.
	replay := sanitizeOpenAIWSHistoricalReplayToolCalls(
		[]json.RawMessage{json.RawMessage(serverToolSearchCallItem), json.RawMessage(serverToolSearchOutputItem)},
		nil,
	)
	require.Len(t, replay, 2)
}

func TestServerToolSearchWithoutCallIDPreservedInCodexTransformAndOrphanSanitizer(t *testing.T) {
	var callItem, outItem map[string]any
	require.NoError(t, json.Unmarshal([]byte(serverToolSearchCallItem), &callItem))
	require.NoError(t, json.Unmarshal([]byte(serverToolSearchOutputItem), &outItem))

	filtered := filterCodexInputWithOptions([]any{callItem, outItem}, codexInputFilterOptions{PreserveReferences: true})
	require.Len(t, filtered, 2)
	wantIDs := []string{"tsc_1", "tso_1"}
	for i, raw := range filtered {
		m, ok := raw.(map[string]any)
		require.True(t, ok)
		require.NotContains(t, m, "call_id", "item %d must not fabricate call_id", i)
		require.Equal(t, wantIDs[i], m["id"])
	}

	input := []any{
		map[string]any{"type": "message", "role": "user", "content": "hi"},
		callItem,
		outItem,
	}
	reqBody := map[string]any{"input": input}
	changed := sanitizeOpenAIResponsesOrphanToolOutputs(reqBody, input, false)
	require.False(t, changed)
	require.Len(t, reqBody["input"], 3)
}
