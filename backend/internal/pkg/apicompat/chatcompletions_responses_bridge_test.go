package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesInputToChatMessages_DeveloperRoleMapsToSystem(t *testing.T) {
	messages, err := responsesInputToChatMessages("", json.RawMessage(`[{"role":"developer","content":"follow project instructions"}]`))
	require.NoError(t, err)
	require.Len(t, messages, 1)

	assert.Equal(t, "system", messages[0].Role)
	assert.JSONEq(t, `"follow project instructions"`, string(messages[0].Content))
}

func TestResponsesInputToChatMessages_SkipsInvalidHistoricalFunctionCall(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"function_call","call_id":"call_bad","name":"exec_command","arguments":"{\"cmd\": \"ssh root@HOST"},
		{"type":"function_call_output","call_id":"call_bad","output":"failed to parse function arguments"},
		{"type":"function_call","call_id":"call_ok","name":"exec_command","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_ok","output":"ok"},
		{"role":"user","content":"continue"}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 3)
	require.Equal(t, "assistant", messages[0].Role)
	require.Len(t, messages[0].ToolCalls, 1)
	require.Equal(t, "call_ok", messages[0].ToolCalls[0].ID)
	require.Equal(t, "tool", messages[1].Role)
	require.Equal(t, "call_ok", messages[1].ToolCallID)
	require.Equal(t, "user", messages[2].Role)
}

func TestResponsesInputToChatMessages_SkipsInvalidEmptyCallIDOutput(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"function_call","call_id":"","name":"exec_command","arguments":"{\"cmd\": \"ssh root@HOST"},
		{"type":"function_call_output","call_id":"","output":"failed to parse function arguments"},
		{"role":"user","content":"continue"}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "user", messages[0].Role)
}

func TestChatCompletionsResponseToResponses_SkipsInvalidFunctionArguments(t *testing.T) {
	resp := &ChatCompletionsResponse{
		Model: "deepseek-v4-flash",
		Choices: []ChatChoice{{
			Message: ChatMessage{
				Role: "assistant",
				ToolCalls: []ChatToolCall{
					{ID: "call_bad", Type: "function", Function: ChatFunctionCall{Name: "exec_command", Arguments: `{"cmd": "ssh root@HOST`}},
					{ID: "call_ok", Type: "function", Function: ChatFunctionCall{Name: "exec_command", Arguments: `{}`}},
				},
			},
			FinishReason: "length",
		}},
	}

	out := ChatCompletionsResponseToResponses(resp, "deepseek-v4-flash", nil, nil, false, nil)
	require.Equal(t, "incomplete", out.Status)
	require.Len(t, out.Output, 1)
	require.Equal(t, "function_call", out.Output[0].Type)
	require.Equal(t, "call_ok", out.Output[0].CallID)
	require.Equal(t, `{}`, out.Output[0].Arguments)
}

func TestResponsesInputToChatMessages_KeepsChatCompletionRoles(t *testing.T) {
	input := json.RawMessage(`[
		{"role":"system","content":"system message"},
		{"role":"user","content":"user message"},
		{"role":"assistant","content":"assistant message"},
		{"role":"tool","content":"tool message"}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 4)

	assert.Equal(t, []string{"system", "user", "assistant", "tool"}, chatMessageRoles(messages))
}

func TestResponsesInputToChatMessages_EmptyRoleFallsBackToUser(t *testing.T) {
	messages, err := responsesInputToChatMessages("", json.RawMessage(`[{"role":"","content":"hello"}]`))
	require.NoError(t, err)
	require.Len(t, messages, 1)

	assert.Equal(t, "user", messages[0].Role)
}

func TestResponsesInputToChatMessages_LeadingDeveloperRolesMergeIntoOneSystem(t *testing.T) {
	input := json.RawMessage(`[
		{"role":" Developer ","content":"one"},
		{"role":"\tDEVELOPER\n","content":"two"}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 1)

	assert.Equal(t, []string{"system"}, chatMessageRoles(messages))
	assert.JSONEq(t, `"one\n\ntwo"`, string(messages[0].Content))
}

func TestResponsesToChatCompletionsRequest_InstructionsAndInputDeveloperRole(t *testing.T) {
	req := &ResponsesRequest{
		Model:        "gpt-4o",
		Instructions: "Use concise answers.",
		Input: json.RawMessage(`[
			{"role":"developer","content":[{"type":"input_text","text":"Prefer JSON."}]},
			{"role":"user","content":"Hello"}
		]`),
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Messages, 2)

	assert.Equal(t, []string{"system", "user"}, chatMessageRoles(out.Messages))
	assert.JSONEq(t, `"Use concise answers.\n\nPrefer JSON."`, string(out.Messages[0].Content))
	assert.JSONEq(t, `"Hello"`, string(out.Messages[1].Content))
}

func TestResponsesInputToChatMessages_MidConversationDeveloperBecomesUser(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]},
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"<model_switch> switched model"}]},
		{"type":"message","role":"system","content":[{"type":"input_text","text":"be terse"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 5)

	assert.Equal(t, []string{"user", "assistant", "user", "user", "user"}, chatMessageRoles(messages))
	assert.JSONEq(t, `"<model_switch> switched model"`, string(messages[2].Content))
	assert.JSONEq(t, `"be terse"`, string(messages[3].Content))
}

func TestResponsesToChatCompletionsRequest_TextFormatJsonObject(t *testing.T) {
	req := &ResponsesRequest{
		Model: "gpt-4o",
		Input: json.RawMessage(`[
			{"role":"user","content":"Return JSON"}
		]`),
		Text: &ResponsesText{
			Format: json.RawMessage(`{"type":"json_object"}`),
		},
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"json_object"}`, string(out.ResponseFormat))
}

func TestResponsesToChatCompletionsRequest_TextFormatJsonSchema(t *testing.T) {
	req := &ResponsesRequest{
		Model: "gpt-4o",
		Input: json.RawMessage(`[
			{"role":"user","content":"Return structured JSON"}
		]`),
		Text: &ResponsesText{
			Format: json.RawMessage(`{
				"type":"json_schema",
				"name":"answer",
				"schema":{
					"type":"object",
					"properties":{"ok":{"type":"boolean"}},
					"required":["ok"],
					"additionalProperties":false
				},
				"strict":true
			}`),
		},
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"type":"json_schema",
		"json_schema":{
			"name":"answer",
			"schema":{
				"type":"object",
				"properties":{"ok":{"type":"boolean"}},
				"required":["ok"],
				"additionalProperties":false
			},
			"strict":true
		}
	}`, string(out.ResponseFormat))
}

func TestResponsesToChatCompletionsRequest_ParallelToolCalls(t *testing.T) {
	parallel := false
	req := &ResponsesRequest{
		Model: "gpt-4o",
		Input: json.RawMessage(`[
			{"role":"user","content":"Use tools"}
		]`),
		ParallelToolCalls: &parallel,
	}

	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.NotNil(t, out.ParallelToolCalls)
	assert.False(t, *out.ParallelToolCalls)

	payload, err := json.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, string(payload), `"parallel_tool_calls":false`)
}

func chatMessageRoles(messages []ChatMessage) []string {
	roles := make([]string, 0, len(messages))
	for _, message := range messages {
		roles = append(roles, message.Role)
	}
	return roles
}

func TestResponsesInputToChatMessages_ServerToolSearchAndEmptyCallIDOutputs(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"message","role":"user","content":"find weather tools"},
		{"type":"tool_search_call","id":"tsc_1","execution":"server","arguments":{"paths":["weather"]}},
		{"type":"tool_search_output","id":"tso_1","execution":"server","status":"completed","tools":[{"type":"function","name":"get_weather"}]},
		{"type":"tool_search_output","id":"tso_2","execution":"server","output":"loaded weather helpers"},
		{"type":"custom_tool_call_output","output":"standalone custom note"},
		{"type":"custom_tool_call_output","output":""},
		{"type":"function_call_output","output":"unrecognized standalone output"},
		{"type":"function_call_output","output":""}
	]`)

	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	for _, m := range messages {
		require.NotEqual(t, "tool", m.Role, "server tool_search_output and empty-call_id outputs must never produce role=tool")
	}
	require.Equal(t, []string{"user", "user", "user", "user"}, chatMessageRoles(messages))
	assert.JSONEq(t, `"find weather tools"`, string(messages[0].Content))
	assert.JSONEq(t, `"loaded weather helpers"`, string(messages[1].Content))
	assert.JSONEq(t, `"standalone custom note"`, string(messages[2].Content))
	assert.JSONEq(t, `"unrecognized standalone output"`, string(messages[3].Content))
}

func TestResponsesToChatCompletionsRequest_TextFormatJsonSchemaDefaultsStrictTrue(t *testing.T) {
	for _, tc := range []struct {
		name      string
		format    string
		wantValue string
	}{
		{
			name:      "omitted strict defaults true",
			format:    `{"type":"json_schema","name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}`,
			wantValue: "true",
		},
		{
			name:      "null strict defaults true",
			format:    `{"type":"json_schema","name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}},"strict":null}`,
			wantValue: "true",
		},
		{
			name:      "explicit strict false preserved",
			format:    `{"type":"json_schema","name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}},"strict":false}`,
			wantValue: "false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &ResponsesRequest{
				Model: "gpt-4o",
				Input: json.RawMessage(`[{"role":"user","content":"Return JSON"}]`),
				Text:  &ResponsesText{Format: json.RawMessage(tc.format)},
			}
			out, err := ResponsesToChatCompletionsRequest(req)
			require.NoError(t, err)
			assert.JSONEq(t, `{
				"type":"json_schema",
				"json_schema":{
					"name":"answer",
					"schema":{"type":"object","properties":{"ok":{"type":"boolean"}}},
					"strict":`+tc.wantValue+`
				}
			}`, string(out.ResponseFormat))
		})
	}
}

func TestChatToResponsesPreservesRefusal(t *testing.T) {
	const refusal = "The request was declined."

	result := ChatCompletionsResponseToResponses(&ChatCompletionsResponse{
		Choices: []ChatChoice{{
			Message:      ChatMessage{Role: "assistant", Refusal: refusal},
			FinishReason: "content_filter",
		}},
	}, "example-model", nil, nil, false, nil)
	require.Equal(t, "incomplete", result.Status)
	require.NotNil(t, result.IncompleteDetails)
	require.Equal(t, "content_filter", result.IncompleteDetails.Reason)
	require.Len(t, result.Output, 1)
	require.Equal(t, []ResponsesContentPart{{Type: "refusal", Refusal: refusal}}, result.Output[0].Content)
}

func TestChatToResponsesStreamsRefusal(t *testing.T) {
	state := NewChatCompletionsToResponsesStreamState("example-model")
	first, rest, stop := "The request ", "was declined.", "content_filter"
	events := ChatCompletionsChunkToResponsesEvents(&ChatCompletionsChunk{
		Choices: []ChatChunkChoice{{Delta: ChatDelta{Refusal: &first}}},
	}, state)
	events = append(events, ChatCompletionsChunkToResponsesEvents(&ChatCompletionsChunk{
		Choices: []ChatChunkChoice{{Delta: ChatDelta{Refusal: &rest}, FinishReason: &stop}},
	}, state)...)
	events = append(events, FinalizeChatCompletionsResponsesStream(state)...)

	var deltas []string
	for _, event := range events {
		if event.Type == "response.refusal.delta" {
			deltas = append(deltas, event.Delta)
			wire, err := json.Marshal(event)
			require.NoError(t, err)
			require.Contains(t, string(wire), `"content_index":0`)
			require.Contains(t, string(wire), `"output_index":0`)
		}
	}
	require.Equal(t, []string{first, rest}, deltas)
	terminal := events[len(events)-1]
	require.Equal(t, "response.incomplete", terminal.Type)
	require.NotNil(t, terminal.Response.IncompleteDetails)
	require.Equal(t, "content_filter", terminal.Response.IncompleteDetails.Reason)
	require.Equal(t, []ResponsesContentPart{{Type: "refusal", Refusal: first + rest}}, terminal.Response.Output[0].Content)
}

func TestResponsesInputToChatMessages_AssistantRefusalPreserved(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
		{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I cannot do that."}]}
	]`)
	messages, err := responsesInputToChatMessages("", input)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	assert.Equal(t, "assistant", messages[1].Role)
	assert.Equal(t, "I cannot do that.", messages[1].Refusal)
	assert.Empty(t, messages[1].Content)
}

func TestResponsesToChatCompletionsRequest_InputFileAndInputAudio(t *testing.T) {
	req := &ResponsesRequest{
		Model: "gpt-4o",
		Input: json.RawMessage(`[
			{
				"type":"message",
				"role":"user",
				"content":[
					{"type":"input_text","text":"analyze media"},
					{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0="},
					{"type":"input_file","file_id":"file-xyz"},
					{"type":"input_audio","audio_url":"data:audio/mpeg;base64,SUQzAw=="},
					{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}
				]
			}
		]`),
	}
	out, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, out.Messages, 1)

	var parts []ChatContentPart
	require.NoError(t, json.Unmarshal(out.Messages[0].Content, &parts))
	require.Len(t, parts, 5)
	assert.Equal(t, "text", parts[0].Type)
	assert.Equal(t, "file", parts[1].Type)
	require.NotNil(t, parts[1].File)
	assert.Equal(t, "report.pdf", parts[1].File.Filename)
	assert.Equal(t, "data:application/pdf;base64,JVBERi0=", parts[1].File.FileData)
	assert.Equal(t, "file", parts[2].Type)
	require.NotNil(t, parts[2].File)
	assert.Equal(t, "file-xyz", parts[2].File.FileID)
	assert.Equal(t, "input_audio", parts[3].Type)
	require.NotNil(t, parts[3].InputAudio)
	assert.Equal(t, "SUQzAw==", parts[3].InputAudio.Data)
	assert.Equal(t, "mp3", parts[3].InputAudio.Format)
	assert.Equal(t, "input_audio", parts[4].Type)
	require.NotNil(t, parts[4].InputAudio)
	assert.Equal(t, "UklGRg==", parts[4].InputAudio.Data)
	assert.Equal(t, "wav", parts[4].InputAudio.Format)
}

func TestResponsesToChatCompletionsRequest_VerbosityDetailPromptCacheAndAllowedTools(t *testing.T) {
	req := &ResponsesRequest{
		Model:              "gpt-5.4",
		PromptCacheKey:     "explicit-cache-key",
		PromptCacheOptions: json.RawMessage(`{"mode":"explicit","ttl":"30m"}`),
		Text:               &ResponsesText{Verbosity: "high"},
		Tools: []ResponsesTool{
			{Type: "function", Name: "get_weather", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
			{Type: "custom", Name: "sql_exec"},
			{Type: "web_search"},
			{Type: "function", Name: "send_email"},
		},
		ToolChoice: json.RawMessage(`{
			"type":"allowed_tools",
			"mode":"required",
			"tools":[
				{"type":"function","name":"get_weather"},
				{"type":"custom","name":"sql_exec"},
				{"type":"web_search"}
			]
		}`),
		Input: json.RawMessage(`[
			{
				"type":"message",
				"role":"user",
				"content":[
					{"type":"input_text","text":"prefix","prompt_cache_breakpoint":{"mode":"explicit"}},
					{"type":"input_image","image_url":"data:image/png;base64,YQ==","detail":"high"}
				]
			}
		]`),
	}

	// Default / third-party options must omit OpenAI-only prompt cache and verbosity fields.
	thirdParty, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	assert.Empty(t, thirdParty.Verbosity)
	assert.Empty(t, thirdParty.PromptCacheKey)
	assert.Empty(t, thirdParty.PromptCacheOptions)
	assert.JSONEq(t, `"required"`, string(thirdParty.ToolChoice))
	require.Len(t, thirdParty.Tools, 2)
	assert.Equal(t, "get_weather", thirdParty.Tools[0].Function.Name)
	assert.Equal(t, "sql_exec", thirdParty.Tools[1].Function.Name)

	auto := *req
	auto.ToolChoice = json.RawMessage(strings.Replace(string(req.ToolChoice), `"required"`, `"auto"`, 1))
	autoChat, err := ResponsesToChatCompletionsRequest(&auto)
	require.NoError(t, err)
	assert.JSONEq(t, `"auto"`, string(autoChat.ToolChoice))
	assert.Equal(t, thirdParty.Tools, autoChat.Tools)

	var thirdPartyParts []ChatContentPart
	require.NoError(t, json.Unmarshal(thirdParty.Messages[0].Content, &thirdPartyParts))
	require.Len(t, thirdPartyParts, 2)
	assert.Empty(t, thirdPartyParts[0].PromptCacheBreakpoint)
	require.NotNil(t, thirdPartyParts[1].ImageURL)
	assert.Equal(t, "high", thirdPartyParts[1].ImageURL.Detail)

	// Official OpenAI upstreams opt in via ForwardOpenAIExtensions.
	out, err := ResponsesToChatCompletionsRequestWithOptions(req, &ResponsesToChatOptions{
		ForwardOpenAIExtensions: true,
	})
	require.NoError(t, err)
	assert.Equal(t, "high", out.Verbosity)
	assert.Equal(t, "explicit-cache-key", out.PromptCacheKey)
	assert.JSONEq(t, `{"mode":"explicit","ttl":"30m"}`, string(out.PromptCacheOptions))

	require.Len(t, out.Tools, 3)
	assert.Equal(t, "send_email", out.Tools[2].Function.Name)
	assert.JSONEq(t, `{
		"type":"allowed_tools",
		"allowed_tools":{
			"mode":"required",
			"tools":[
				{"type":"function","function":{"name":"get_weather"}},
				{"type":"function","function":{"name":"sql_exec"}}
			]
		}
	}`, string(out.ToolChoice))

	var parts []ChatContentPart
	require.NoError(t, json.Unmarshal(out.Messages[0].Content, &parts))
	require.Len(t, parts, 2)
	assert.JSONEq(t, `{"mode":"explicit"}`, string(parts[0].PromptCacheBreakpoint))
	require.NotNil(t, parts[1].ImageURL)
	assert.Equal(t, "high", parts[1].ImageURL.Detail)

	// Omitted prompt cache fields must stay omitted in marshaled JSON even when extensions are enabled.
	minimal, err := ResponsesToChatCompletionsRequestWithOptions(&ResponsesRequest{
		Model: "gpt-5.4",
		Input: json.RawMessage(`"hello"`),
	}, &ResponsesToChatOptions{ForwardOpenAIExtensions: true})
	require.NoError(t, err)
	wire, err := json.Marshal(minimal)
	require.NoError(t, err)
	assert.NotContains(t, string(wire), "prompt_cache_key")
	assert.NotContains(t, string(wire), "prompt_cache_options")
	assert.NotContains(t, string(wire), "prompt_cache_breakpoint")
	assert.NotContains(t, string(wire), "verbosity")
}

func TestChatCompletionsResponseToResponses_NativeCustomToolCall(t *testing.T) {
	resp := &ChatCompletionsResponse{
		ID:    "chatcmpl-custom",
		Model: "gpt-5.4",
		Choices: []ChatChoice{{
			Message: ChatMessage{
				Role: "assistant",
				ToolCalls: []ChatToolCall{{
					ID:   "call_custom_1",
					Type: "custom",
					Custom: &ChatCustomToolCall{
						Name:  "sql_exec",
						Input: "SELECT 1;",
					},
				}},
			},
			FinishReason: "tool_calls",
		}},
	}
	out := ChatCompletionsResponseToResponses(resp, "gpt-5.4", nil, nil, false, nil)
	require.Len(t, out.Output, 1)
	assert.Equal(t, "custom_tool_call", out.Output[0].Type)
	assert.Equal(t, "call_custom_1", out.Output[0].CallID)
	assert.Equal(t, "sql_exec", out.Output[0].Name)
	assert.Equal(t, "SELECT 1;", out.Output[0].Input)
}
