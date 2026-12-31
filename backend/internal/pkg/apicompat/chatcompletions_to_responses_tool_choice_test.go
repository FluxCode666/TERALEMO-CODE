package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Chat Completions nests a named choice under "function"; the Responses API
// expects the name at the top level and rejects the nested shape.
func TestChatCompletionsToResponses_ToolChoiceShape(t *testing.T) {
	tests := []struct {
		name   string
		choice string
		want   string
	}{
		{name: "named chat function is flattened", choice: `{"type":"function","function":{"name":"get_weather"}}`, want: `{"type":"function","name":"get_weather"}`},
		{name: "flat responses function is kept", choice: `{"type":"function","name":"get_weather"}`, want: `{"type":"function","name":"get_weather"}`},
		{name: "auto string is kept", choice: `"auto"`, want: `"auto"`},
		{name: "required string is kept", choice: `"required"`, want: `"required"`},
		{name: "none string is kept", choice: `"none"`, want: `"none"`},
		{name: "allowed_tools policy is kept", choice: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"get_weather"}]}`, want: `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"get_weather"}]}`},
		{name: "function without name is kept", choice: `{"type":"function","function":{}}`, want: `{"type":"function","function":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &ChatCompletionsRequest{
				Model:    "gpt-4o",
				Messages: []ChatMessage{{Role: "user", Content: json.RawMessage(`"weather?"`)}},
				Tools: []ChatTool{{
					Type:     "function",
					Function: &ChatFunction{Name: "get_weather", Parameters: json.RawMessage(`{"type":"object"}`)},
				}},
				ToolChoice: json.RawMessage(tt.choice),
			}

			resp, err := ChatCompletionsToResponses(req)
			require.NoError(t, err)
			require.JSONEq(t, tt.want, string(resp.ToolChoice))
		})
	}
}

func TestChatCompletionsToResponses_CustomToolsAndChoices(t *testing.T) {
	var req ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(`{
		"model": "gpt-5.4",
		"messages": [
			{"role":"user","content":"run sql"},
			{
				"role":"assistant",
				"tool_calls":[
					{"id":"call_custom_1","type":"custom","custom":{"name":"sql_exec","input":"SELECT 1;"}},
					{"id":"call_fn_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"SF\"}"}}
				]
			},
			{"role":"tool","tool_call_id":"call_custom_1","content":"1"},
			{"role":"tool","tool_call_id":"call_fn_1","content":"sunny"}
		],
		"tools": [
			{
				"type":"custom",
				"custom":{
					"name":"sql_exec",
					"description":"Execute SQL",
					"format":{"type":"grammar","grammar":{"syntax":"lark","definition":"start: \"SELECT 1;\""}}
				}
			},
			{
				"type":"function",
				"function":{"name":"get_weather","parameters":{"type":"object","properties":{}}}
			}
		],
		"tool_choice":{
			"type":"allowed_tools",
			"allowed_tools":{
				"mode":"required",
				"tools":[
					{"type":"custom","custom":{"name":"sql_exec"}},
					{"type":"function","function":{"name":"get_weather"}}
				]
			}
		}
	}`), &req))

	resp, err := ChatCompletionsToResponses(&req)
	require.NoError(t, err)
	require.Len(t, resp.Tools, 2)
	require.Equal(t, "custom", resp.Tools[0].Type)
	require.Equal(t, "sql_exec", resp.Tools[0].Name)
	require.Equal(t, "Execute SQL", resp.Tools[0].Description)
	require.JSONEq(t, `{"type":"grammar","syntax":"lark","definition":"start: \"SELECT 1;\""}`, string(resp.Tools[0].Format))

	require.JSONEq(t, `{
		"type":"allowed_tools",
		"mode":"required",
		"tools":[
			{"type":"custom","name":"sql_exec"},
			{"type":"function","name":"get_weather"}
		]
	}`, string(resp.ToolChoice))

	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Len(t, items, 5)
	require.Equal(t, "custom_tool_call", items[1].Type)
	require.Equal(t, "call_custom_1", items[1].CallID)
	require.Equal(t, "sql_exec", items[1].Name)
	require.Equal(t, "SELECT 1;", items[1].Input)
	require.Equal(t, "function_call", items[2].Type)
	require.Equal(t, "custom_tool_call_output", items[3].Type)
	require.Equal(t, "call_custom_1", items[3].CallID)
	require.Equal(t, "1", items[3].Output)
	require.Equal(t, "function_call_output", items[4].Type)
	require.Equal(t, "call_fn_1", items[4].CallID)

	// Named custom tool_choice flattens cleanly as well.
	req.ToolChoice = json.RawMessage(`{"type":"custom","custom":{"name":"sql_exec"}}`)
	respNamed, err := ChatCompletionsToResponses(&req)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"custom","name":"sql_exec"}`, string(respNamed.ToolChoice))
}

func TestResponsesToChatCompletions_CustomToolCallNonStreaming(t *testing.T) {
	resp := &ResponsesResponse{
		ID:     "resp_custom",
		Status: "completed",
		Output: []ResponsesOutput{{
			Type:   "custom_tool_call",
			CallID: "call_sql",
			Name:   "sql_exec",
			Input:  "SELECT 42;",
		}},
	}
	chat := ResponsesToChatCompletions(resp, "gpt-5.4")
	require.Len(t, chat.Choices, 1)
	require.Equal(t, "tool_calls", chat.Choices[0].FinishReason)
	require.Len(t, chat.Choices[0].Message.ToolCalls, 1)
	tc := chat.Choices[0].Message.ToolCalls[0]
	require.Equal(t, "custom", tc.Type)
	require.Equal(t, "call_sql", tc.ID)
	require.NotNil(t, tc.Custom)
	require.Equal(t, "sql_exec", tc.Custom.Name)
	require.Equal(t, "SELECT 42;", tc.Custom.Input)

	wire, err := json.Marshal(tc)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"call_sql","type":"custom","custom":{"name":"sql_exec","input":"SELECT 42;"}}`, string(wire))

	// BufferedResponseAccumulator preserves custom_tool_call on empty terminal output
	// and fills empty input when terminal output omits it.
	acc := NewBufferedResponseAccumulator()
	acc.ProcessEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.added",
		OutputIndex: 0,
		Item:        &ResponsesOutput{Type: "custom_tool_call", CallID: "call_sql", Name: "sql_exec"},
	})
	acc.ProcessEvent(&ResponsesStreamEvent{
		Type:        "response.custom_tool_call_input.delta",
		OutputIndex: 0,
		Delta:       "SELECT ",
	})
	acc.ProcessEvent(&ResponsesStreamEvent{
		Type:        "response.custom_tool_call_input.done",
		OutputIndex: 0,
		Input:       "SELECT 42;",
	})
	emptyFinal := &ResponsesResponse{ID: "resp_custom", Status: "completed"}
	acc.SupplementResponseOutput(emptyFinal)
	require.Len(t, emptyFinal.Output, 1)
	require.Equal(t, "custom_tool_call", emptyFinal.Output[0].Type)
	require.Equal(t, "SELECT 42;", emptyFinal.Output[0].Input)
}

func TestResponsesToAnthropic_AllowedToolsFiltersToolsAndMapsMode(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		wantType string
	}{
		{mode: "auto", wantType: "auto"},
		{mode: "required", wantType: "any"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ccReq := &ChatCompletionsRequest{
				Model:    "claude-sonnet-4-6",
				Messages: []ChatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
				Tools: []ChatTool{
					{Type: "function", Function: &ChatFunction{Name: "tool_a", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}},
					{Type: "function", Function: &ChatFunction{Name: "tool_b", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}},
					{Type: "custom", Custom: &ChatCustomTool{Name: "tool_c"}},
				},
				ToolChoice: json.RawMessage(`{
					"type":"allowed_tools",
					"allowed_tools":{
						"mode":"` + tc.mode + `",
						"tools":[
							{"type":"function","function":{"name":"tool_a"}},
							{"type":"custom","custom":{"name":"tool_c"}}
						]
					}
				}`),
			}

			respReq, err := ChatCompletionsToResponses(ccReq)
			require.NoError(t, err)
			anthReq, err := ResponsesToAnthropicRequest(respReq)
			require.NoError(t, err)
			require.Len(t, anthReq.Tools, 2)
			require.Equal(t, "tool_a", anthReq.Tools[0].Name)
			require.Equal(t, "tool_c", anthReq.Tools[1].Name)
			require.JSONEq(t, `{"type":"`+tc.wantType+`"}`, string(anthReq.ToolChoice))
		})
	}
}
