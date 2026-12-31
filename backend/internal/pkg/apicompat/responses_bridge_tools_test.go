package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesAllowedTools_MatchDeclarationBeforeFlattening(t *testing.T) {
	for _, namespace := range []string{"docs", strings.Repeat("long_name", 9)} {
		for _, kind := range []string{"function", "custom"} {
			t.Run(kind+"/"+namespace, func(t *testing.T) {
				flat := flattenNamespaceToolName(namespace, "read")
				req := &ResponsesRequest{
					Model: "claude-sonnet-4-6", Input: json.RawMessage(`"hi"`),
					Tools: []ResponsesTool{
						{Type: "namespace", Name: namespace, Tools: []ResponsesTool{{Type: kind, Name: "read"}}},
						{Type: "function", Name: "read"},
					},
					ToolChoice: json.RawMessage(`{"type":"allowed_tools","mode":"required","tools":[{"type":"` + kind + `","namespace":"` + namespace + `","name":"read"}]}`),
				}
				chat, err := ResponsesToChatCompletionsRequest(req)
				require.NoError(t, err)
				require.Len(t, chat.Tools, 1)
				require.Equal(t, flat, chat.Tools[0].Function.Name)
				require.JSONEq(t, `"required"`, string(chat.ToolChoice))
				official, err := ResponsesToChatCompletionsRequestWithOptions(req, &ResponsesToChatOptions{ForwardOpenAIExtensions: true})
				require.NoError(t, err)
				require.Len(t, official.Tools, 2)
				require.Equal(t, flat, gjson.GetBytes(official.ToolChoice, "allowed_tools.tools.0.function.name").String())
				claude, err := ResponsesToAnthropicRequest(req)
				require.NoError(t, err)
				require.Len(t, claude.Tools, 1)
				require.Equal(t, flat, claude.Tools[0].Name)
				require.JSONEq(t, `{"type":"any"}`, string(claude.ToolChoice))
			})
		}
	}
}

func TestResponsesAllowedTools_EmptyIntersectionDropsChoiceAndTools(t *testing.T) {
	for _, entry := range []string{
		`{"type":"image_generation"}`,
		`{"type":"custom","name":"send_email"}`,
		`{"type":"function","namespace":"missing","name":"send_email"}`,
		`{"type":"function","namespace":"docs","name":"write"}`,
	} {
		t.Run(entry, func(t *testing.T) {
			parallel := false
			req := &ResponsesRequest{
				Model: "claude-sonnet-4-6", Input: json.RawMessage(`"hi"`), ParallelToolCalls: &parallel,
				Tools:      []ResponsesTool{{Type: "function", Name: "send_email"}, {Type: "function", Name: "docs__write"}, {Type: "image_generation"}},
				ToolChoice: json.RawMessage(`{"type":"allowed_tools","mode":"auto","tools":[` + entry + `]}`),
			}
			for _, official := range []bool{false, true} {
				chat, err := ResponsesToChatCompletionsRequestWithOptions(req, &ResponsesToChatOptions{ForwardOpenAIExtensions: official})
				require.NoError(t, err)
				require.Empty(t, chat.Tools)
				require.Empty(t, chat.ToolChoice)
			}
			claude, err := ResponsesToAnthropicRequest(req)
			require.NoError(t, err)
			require.Empty(t, claude.Tools)
			require.Empty(t, claude.ToolChoice)
		})
	}
}

func TestResponsesBridge_NamespacedCustomToolRoundTrip(t *testing.T) {
	req := &ResponsesRequest{Model: "claude-sonnet-4-6", Tools: []ResponsesTool{{Type: "namespace", Name: "docs", Tools: []ResponsesTool{{Type: "custom", Name: "edit"}}}},
		Input: json.RawMessage(`[{"role":"user","content":"edit"},{"type":"custom_tool_call","namespace":"docs","name":"edit","call_id":"c1","input":"patch"},{"type":"custom_tool_call_output","call_id":"c1","output":"ok"}]`),
	}
	chat, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, chat.Tools, 1)
	require.Equal(t, "docs__edit", chat.Tools[0].Function.Name)
	require.JSONEq(t, customToolInputSchema, string(chat.Tools[0].Function.Parameters))
	require.Equal(t, "docs__edit", chat.Messages[1].ToolCalls[0].Function.Name)
	require.JSONEq(t, `{"input":"patch"}`, chat.Messages[1].ToolCalls[0].Function.Arguments)
	claude, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.Len(t, claude.Tools, 1)
	require.Equal(t, "docs__edit", claude.Tools[0].Name)
	require.Equal(t, "docs__edit", gjson.GetBytes(claude.Messages[1].Content, "0.name").String())

	calls := []ChatToolCall{{ID: "c2", Type: "function", Function: ChatFunctionCall{Name: "docs__edit", Arguments: `{"input":"patch"}`}}}
	response := &ChatCompletionsResponse{Choices: []ChatChoice{{Message: ChatMessage{ToolCalls: calls}}}}
	names := NamespaceToolNames(req.Tools)
	out := ChatCompletionsResponseToResponses(response, req.Model, CustomToolNames(req.Tools), FunctionToolNames(req.Tools), false, names)
	check := func(items []ResponsesOutput) {
		require.Len(t, items, 1)
		require.Equal(t, "custom_tool_call", items[0].Type)
		require.Equal(t, "edit", items[0].Name)
		require.Equal(t, "docs", items[0].Namespace)
		require.Equal(t, "patch", items[0].Input)
	}
	check(out.Output)
	state := NewChatCompletionsToResponsesStreamState(req.Model)
	state.NamespaceTools = names
	state.CustomTools = CustomToolNames(req.Tools)
	chunk := &ChatCompletionsChunk{Choices: []ChatChunkChoice{{Delta: ChatDelta{ToolCalls: calls}}}}
	events := ChatCompletionsChunkToResponsesEvents(chunk, state)
	events = append(events, FinalizeChatCompletionsResponsesStream(state)...)
	var lifecycle []string
	for _, event := range events {
		if event.Item != nil {
			wire, err := ResponsesEventToSSE(event)
			require.NoError(t, err)
			require.Contains(t, wire, `"namespace":"docs"`)
			require.Equal(t, "custom_tool_call", event.Item.Type)
			require.Equal(t, "edit", event.Item.Name)
			lifecycle = append(lifecycle, event.Type)
		}
		if event.Type == "response.completed" {
			check(event.Response.Output)
		}
	}
	require.Equal(t, []string{"response.output_item.added", "response.output_item.done"}, lifecycle)
}

func TestResponsesClientTools_NamespacedCustomHistoryAndResponse(t *testing.T) {
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"tools":[{"type":"namespace","name":"docs","tools":[{"type":"custom","name":"edit"}]}],"input":[{"type":"custom_tool_call","namespace":"docs","name":"edit","call_id":"c1","input":"patch"}]}`), &req))
	mapping, changed, err := AdaptResponsesClientTools(req)
	require.NoError(t, err)
	require.True(t, changed)
	wire, err := json.Marshal(req)
	require.NoError(t, err)
	require.Equal(t, "docs__edit", gjson.GetBytes(wire, "tools.0.name").String())
	require.Equal(t, "docs__edit", gjson.GetBytes(wire, "input.0.name").String())
	require.True(t, mapping.CustomTools["docs__edit"])
	payload := []byte(`{"output":[{"type":"function_call","name":"docs__edit","call_id":"c2","arguments":"{\"input\":\"patch\"}"}]}`)
	out, changed, err := RestoreResponsesClientToolPayload(payload, mapping)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"output":[{"type":"custom_tool_call","name":"edit","namespace":"docs","call_id":"c2","input":"patch"}]}`, string(out))
	restorer := NewResponsesClientToolStreamRestorer(mapping)
	item := ResponsesOutput{Type: "function_call", Name: "docs__edit", CallID: "c2", ID: "fc_2", Arguments: `{"input":"patch"}`}
	for _, typ := range []string{"response.output_item.added", "response.output_item.done"} {
		snapshot := item
		events := restorer.Restore(ResponsesStreamEvent{Type: typ, Item: &snapshot})
		require.NotEmpty(t, events)
		got := events[len(events)-1].Item
		require.NotNil(t, got)
		require.Equal(t, "custom_tool_call", got.Type)
		require.Equal(t, "docs", got.Namespace)
		require.Equal(t, "edit", got.Name)
	}
}

func TestResponsesToAnthropicRequest_ComputerUseAlias(t *testing.T) {
	req := &ResponsesRequest{Model: "claude-sonnet-4-6", Input: json.RawMessage(`"hi"`), Tools: []ResponsesTool{{Type: "computer_use"}, {Type: "function", Name: "read"}}, ToolChoice: json.RawMessage(`{"type":"computer_use"}`)}
	out, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Tools, 1)
	require.Equal(t, "read", out.Tools[0].Name)
	require.JSONEq(t, `{"type":"auto"}`, string(out.ToolChoice))
	req.Tools = nil
	out, err = ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.Empty(t, out.ToolChoice)
}

func TestResponsesCustomToolCall_EmptyInputIsRequired(t *testing.T) {
	for _, kind := range []string{"custom_tool_call", "function_call"} {
		for _, item := range []any{ResponsesInputItem{Type: kind, CallID: "c"}, ResponsesOutput{Type: kind, CallID: "c"}} {
			wire, err := json.Marshal(item)
			require.NoError(t, err)
			if kind == "custom_tool_call" {
				require.Equal(t, `""`, gjson.GetBytes(wire, "input").Raw)
			} else {
				require.False(t, gjson.GetBytes(wire, "input").Exists())
			}
		}
	}
}

func TestResponsesToChatCompletionsRequest_SkipsUnsupportedAudioContainers(t *testing.T) {
	req := &ResponsesRequest{Model: "gpt-audio", Input: json.RawMessage(`[{"role":"user","content":[
		{"type":"input_text","text":"transcribe"},
		{"type":"input_audio","audio_url":"data:audio/ogg;base64,T2dnUw=="},
		{"type":"input_audio","input_audio":{"format":"flac","data":"YQ=="}},
		{"type":"input_audio","audio_url":"data:audio/mpeg;base64,SUQzAw=="},
		{"type":"input_audio","input_audio":{"format":"wav","data":"YQ=="}}
	]}]`)}
	chat, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	parts := gjson.ParseBytes(chat.Messages[0].Content).Array()
	require.Len(t, parts, 3)
	require.Equal(t, "transcribe", parts[0].Get("text").String())
	require.Equal(t, "mp3", parts[1].Get("input_audio.format").String())
	require.Equal(t, "wav", parts[2].Get("input_audio.format").String())
}

func TestResponsesBridge_CustomNamespaceCollisionsPreserveFunctionAndHistory(t *testing.T) {
	custom := ResponsesTool{Type: "namespace", Name: "a", Tools: []ResponsesTool{{Type: "custom", Name: "b__c"}}}
	for _, tc := range []struct {
		name               string
		winner             ResponsesTool
		namespace, nameOut string
	}{
		{"top", ResponsesTool{Type: "function", Name: "a__b__c"}, "", "a__b__c"},
		{"other_namespace", ResponsesTool{Type: "namespace", Name: "a__b", Tools: []ResponsesTool{{Type: "function", Name: "c"}}}, "a__b", "c"},
		{"same_namespace", ResponsesTool{Type: "namespace", Name: "a", Tools: []ResponsesTool{{Type: "function", Name: "b__c"}}}, "a", "b__c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tools := range [][]ResponsesTool{{custom, tc.winner}, {tc.winner, custom}} {
				req := &ResponsesRequest{Model: "claude-sonnet-4-6", Tools: tools, Input: json.RawMessage(`[{"role":"user","content":"hi"},{"type":"custom_tool_call","namespace":"a","name":"b__c","call_id":"c1","input":"old"},{"type":"custom_tool_call_output","call_id":"c1","output":"ok"}]`)}
				chat, err := ResponsesToChatCompletionsRequest(req)
				require.NoError(t, err)
				require.Len(t, chat.Tools, 1)
				require.Equal(t, "a__b__c", chat.Tools[0].Function.Name)
				require.Empty(t, chat.Tools[0].Function.Parameters)
				history := chat.Messages[1].ToolCalls[0]
				require.NotEmpty(t, history.Function.Name)
				require.NotEqual(t, "a__b__c", history.Function.Name)
				require.JSONEq(t, `{"input":"old"}`, history.Function.Arguments)
				require.Equal(t, "c1", history.ID)
				require.Equal(t, history.ID, chat.Messages[2].ToolCallID)
				checkClaude := func(r *ResponsesRequest) {
					claude, err := ResponsesToAnthropicRequest(r)
					require.NoError(t, err)
					require.Len(t, claude.Tools, 1)
					require.Equal(t, "a__b__c", claude.Tools[0].Name)
					require.Equal(t, history.Function.Name, gjson.GetBytes(claude.Messages[1].Content, "0.name").String())
					require.Equal(t, "old", gjson.GetBytes(claude.Messages[1].Content, "0.input.input").String())
					require.Equal(t, gjson.GetBytes(claude.Messages[1].Content, "0.id").String(), gjson.GetBytes(claude.Messages[2].Content, "0.tool_use_id").String())
				}
				checkClaude(req)
				names := NamespaceToolNames(tools)
				response := &ChatCompletionsResponse{Choices: []ChatChoice{{Message: ChatMessage{ToolCalls: []ChatToolCall{{ID: "c2", Function: ChatFunctionCall{Name: "a__b__c", Arguments: "{}"}}}}}}}
				out := ChatCompletionsResponseToResponses(response, req.Model, CustomToolNames(tools), FunctionToolNames(tools), false, names)
				require.Equal(t, "function_call", out.Output[0].Type)
				require.Equal(t, tc.nameOut, out.Output[0].Name)
				require.Equal(t, tc.namespace, out.Output[0].Namespace)
				wire, err := json.Marshal(req)
				require.NoError(t, err)
				var raw map[string]any
				require.NoError(t, json.Unmarshal(wire, &raw))
				mapping, _, err := AdaptResponsesClientTools(raw)
				require.NoError(t, err)
				require.False(t, mapping.CustomTools["a__b__c"])
				wire, err = json.Marshal(raw)
				require.NoError(t, err)
				var lowered ResponsesRequest
				require.NoError(t, json.Unmarshal(wire, &lowered))
				checkClaude(&lowered)
				req.ToolChoice = json.RawMessage(`{"type":"allowed_tools","mode":"auto","tools":[{"type":"custom","namespace":"a","name":"b__c"}]}`)
				chat, err = ResponsesToChatCompletionsRequest(req)
				require.NoError(t, err)
				require.Empty(t, chat.Tools)
				claude, err := ResponsesToAnthropicRequest(req)
				require.NoError(t, err)
				require.Empty(t, claude.Tools)
				wire, err = json.Marshal(req)
				require.NoError(t, err)
				raw = nil
				require.NoError(t, json.Unmarshal(wire, &raw))
				_, _, err = AdaptResponsesClientTools(raw)
				require.NoError(t, err)
				wire, err = json.Marshal(raw)
				require.NoError(t, err)
				var filtered ResponsesRequest
				require.NoError(t, json.Unmarshal(wire, &filtered))
				claude, err = ResponsesToAnthropicRequest(&filtered)
				require.NoError(t, err)
				require.Empty(t, claude.Tools)
				require.Empty(t, claude.ToolChoice)
			}
		})
	}
}
