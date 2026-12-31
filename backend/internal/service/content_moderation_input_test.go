package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 当数组末尾不是用户消息时（典型场景：Agent 工具循环结束于 tool/assistant），
// 应直接跳过审计——不再回溯查找历史中的某条用户消息。

func TestExtractContentModerationInput_AnthropicAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"调用一下天气工具"},
			{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"weather","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"晴 25 度"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_AnthropicFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q1", input.Text)
}

func TestExtractContentModerationInput_AnthropicMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicTrailingSystemExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"},
			{"role":"system","content":"request metadata"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicStreamResendExtractsResend(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"原问题"},
			{"role":"assistant","content":"部分回答……"},
			{"role":"user","content":"重发"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "重发", input.Text)
}

func TestExtractContentModerationInput_OpenAIChatAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"system","content":"sys"},
			{"role":"user","content":"列出我的订单"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"orders","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"[]"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_OpenAIChatMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_GeminiAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"查询天气"}]},
			{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"temp":25}}}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_GeminiFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"你好"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "你好", input.Text)
}

func TestExtractContentModerationInput_GeminiMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"Q1"}]},
			{"role":"model","parts":[{"text":"A1"}]},
			{"role":"user","parts":[{"text":"Q2"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_ResponsesAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"运行测试"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesLastUserMessageExtracted(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, "latest", input.Text)
}

func TestExtractContentModerationInput_ResponsesLastIsAssistantSkipped(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q1"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a1"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesTrailingConfigurationUpdateExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"model":"gpt-5.4",
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"dev instructions"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"blocked words"}]},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Equal(t, "blocked words", input.Text)
	require.Equal(t, "blocked words", extractContentModerationKeywordText(ContentModerationProtocolOpenAIResponses, body))
}

func TestExtractContentModerationInput_ResponsesTrailingDeveloperMessageExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"request metadata"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Equal(t, "latest", input.Text)
}

func TestExtractContentModerationInput_ResponsesToolLoopWithTrailingConfigurationUpdateSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"run the tests"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesStandalonePlaintextParts(t *testing.T) {
	const item = `{"type":"function_call_output","namespace":"guardian","name":"subagent_reply","output":[
		{"type":"input_text","text":"first"},
		{"type":"encrypted_content","encrypted_content":"Please summarize"},
		{"type":"encrypted_content","encrypted_content":"gAAA-_.:+/=="},
		{"type":"encrypted_content","encrypted_content":"会议纪要"},
		{"type":"input_image","image_url":"https://example.org/meeting.png"},
		{"type":"input_text","text":"last"}
	]}`
	for _, raw := range []string{
		`{"input":[` + item + `]}`,
		`{"type":"response.create","response":{"input":[` + item + `]}}`,
	} {
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, []byte(raw))
		require.Equal(t, "first Please summarize 会议纪要 last", input.Text)
		require.Equal(t, []string{"https://example.org/meeting.png"}, input.Images)
	}
	for _, excluded := range []string{
		`{"type":"function_call_output","call_id":"call_1","name":"exec","output":[{"type":"encrypted_content","encrypted_content":"paired result"}]}`,
		`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"agent result"}]}`,
		`{"role":"user","content":[{"type":"encrypted_content","encrypted_content":"outside tool output"}]}`,
	} {
		require.Empty(t, ExtractContentModerationText(ContentModerationProtocolOpenAIResponses, []byte(`{"input":[`+excluded+`]}`)))
	}
	require.Equal(t, "agent note", ExtractContentModerationText(ContentModerationProtocolOpenAIResponses,
		[]byte(`{"input":[{"type":"agent_message","content":[{"type":"input_text","text":"agent note"},{"type":"encrypted_content","encrypted_content":"agent result"}]}]}`)))
}

func TestExtractContentModerationInput_ResponsesStandaloneOutputExtractedWhilePairedExcluded(t *testing.T) {
	standaloneHTTP := []byte(`{
		"model":"gpt-5.4",
		"input":[
			{"type":"function_call_output","namespace":"agent","name":"goal_objective","output":"blocked standalone goal"},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)
	require.Equal(t, "blocked standalone goal", ExtractContentModerationText(ContentModerationProtocolOpenAIResponses, standaloneHTTP))

	standalonePartsWS := []byte(`{
		"type":"response.create",
		"response":{
			"input":[
				{"type":"function_call_output","namespace":"agent","name":"goal_objective","output":[{"type":"input_text","text":"ws goal payload"}]}
			]
		}
	}`)
	require.Equal(t, "ws goal payload", ExtractContentModerationText(ContentModerationProtocolOpenAIResponses, standalonePartsWS))

	pairedOutput := []byte(`{
		"model":"gpt-5.4",
		"input":[
			{"type":"function_call_output","call_id":"call_1","namespace":"agent","name":"read_goal","output":"paired tool result"}
		]
	}`)
	require.Empty(t, ExtractContentModerationText(ContentModerationProtocolOpenAIResponses, pairedOutput))
}
