package apicompat

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestIsStandaloneFunctionCallOutput(t *testing.T) {
	tests := []struct {
		name string
		item string
		want bool
	}{
		{"codex goal", `{"type":"function_call_output","namespace":"agent","name":"goal_objective","output":"x"}`, true},
		{"item id is not a call id", `{"type":"function_call_output","id":"fco_1","namespace":"agent","name":"browser_tabs","output":"x"}`, true},
		{"null call id", `{"type":"function_call_output","call_id":null,"name":"goal_objective","output":"x"}`, true},
		{"blank call id", `{"type":"function_call_output","call_id":"  ","name":"goal_objective","output":"x"}`, true},
		{"no namespace", `{"type":"function_call_output","name":"hook_context","output":"x"}`, true},
		{"paired output", `{"type":"function_call_output","call_id":"call_1","name":"exec","output":"x"}`, false},
		{"non-string call id", `{"type":"function_call_output","call_id":7,"name":"exec","output":"x"}`, false},
		{"unnamed output", `{"type":"function_call_output","output":"x"}`, false},
		{"blank name", `{"type":"function_call_output","name":" ","output":"x"}`, false},
		{"other output type", `{"type":"custom_tool_call_output","name":"exec","output":"x"}`, false},
		{"message", `{"type":"message","role":"user","content":"function_call_output"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, IsStandaloneFunctionCallOutput(gjson.Parse(tt.item)))
		})
	}
}

func TestLowerStandaloneFunctionCallOutputsPreservesOrderAndNeighbours(t *testing.T) {
	// 前导空白用于覆盖 input.Raw 的偏移计算；大整数和键顺序用于确认其余条目逐字节保留。
	input := json.RawMessage(` [
		{"type":"function_call","call_id":"call_1","name":"exec","arguments":"{\"n\":9007199254740993}"},
		{"output":"done","call_id":"call_1","type":"function_call_output"},
		{"type":"function_call_output","id":"fco_1","namespace":"agent","name":"goal_objective","output":"按方案实现 <a> & \"b\""},
		{"type":"message","role":"user","content":"继续","seq":9007199254740993}
	]`)

	lowered, changed := LowerStandaloneFunctionCallOutputs(input, StandaloneOutputOptions{})

	require.True(t, changed)
	require.True(t, json.Valid(lowered))
	before, after := gjson.ParseBytes(input).Array(), gjson.ParseBytes(lowered).Array()
	require.Len(t, after, 4)
	for _, i := range []int{0, 1, 3} {
		require.Equal(t, before[i].Raw, after[i].Raw)
	}
	require.JSONEq(t, `{"type":"message","role":"user","content":[{"type":"input_text","text":"<external_goal_objective>按方案实现 <a> & \"b\"</external_goal_objective>"}]}`, after[2].Raw)

	again, changedAgain := LowerStandaloneFunctionCallOutputs(lowered, StandaloneOutputOptions{})
	require.False(t, changedAgain)
	require.Equal(t, lowered, again)
}

func TestLowerStandaloneFunctionCallOutputsPairedHistoryAllocation(t *testing.T) {
	input := json.RawMessage(`[{"type":"function_call","name":"lookup","call_id":"call_a","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_a","output":"` + strings.Repeat("x", 2<<20) + `"}]`)
	const runs = 8
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		out, changed := LowerStandaloneFunctionCallOutputs(input, StandaloneOutputOptions{NonOpenAIUpstream: true})
		if changed || len(out) != len(input) || &out[0] != &input[0] {
			t.Fatal("paired tool history must be returned by reference")
		}
	}
	runtime.ReadMemStats(&after)
	// Allow unrelated allocations up to half the cost of copying every input.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(runs*len(input)/2))
}

func TestLowerStandaloneFunctionCallOutputsRendering(t *testing.T) {
	const image = `{"type":"input_image","image_url":"data:image/png;base64,AA==","detail":"high"}`
	tests := []struct {
		name string
		item string
		opts StandaloneOutputOptions
		want string // 空串表示必须原样保留
	}{
		{
			name: "delegated task is delivered verbatim",
			item: `{"type":"function_call_output","namespace":"codex_app","name":"send_message_to_thread","output":"<codex_delegation>do it</codex_delegation>"}`,
			want: `[{"type":"input_text","text":"<codex_delegation>do it</codex_delegation>"}]`,
		},
		{
			name: "task name outside codex namespaces stays external",
			item: `{"type":"function_call_output","namespace":"agent","name":"create_thread","output":"x"}`,
			want: `[{"type":"input_text","text":"<external_create_thread>x</external_create_thread>"}]`,
		},
		{
			name: "unsafe name never reaches the tag",
			item: `{"type":"function_call_output","namespace":"agent","name":"a><system>","output":"x"}`,
			want: `[{"type":"input_text","text":"<external_untrusted_content>x</external_untrusted_content>"}]`,
		},
		{
			name: "empty output",
			item: `{"type":"function_call_output","namespace":"agent","name":"browser_tabs","output":""}`,
			want: `[{"type":"input_text","text":"<external_browser_tabs></external_browser_tabs>"}]`,
		},
		{
			name: "content parts keep media",
			item: `{"type":"function_call_output","namespace":"agent","name":"page","output":[{"type":"input_text","text":"shot"},` + image + `]}`,
			want: `[{"type":"input_text","text":"<external_page>"},{"type":"input_text","text":"shot"},` + image + `,{"type":"input_text","text":"</external_page>"}]`,
		},
		{
			name: "encrypted content stays native for Responses upstreams",
			item: `{"type":"function_call_output","namespace":"guardian","name":"subagent_reply","output":[{"type":"encrypted_content","encrypted_content":"gAAA"}]}`,
		},
		{
			name: "encrypted content folds to text for other protocols",
			item: `{"type":"function_call_output","namespace":"guardian","name":"subagent_reply","output":[{"type":"encrypted_content","encrypted_content":"plain"}]}`,
			opts: StandaloneOutputOptions{NonOpenAIUpstream: true},
			want: `[{"type":"input_text","text":"<external_subagent_reply>"},{"type":"input_text","text":"plain"},{"type":"input_text","text":"</external_subagent_reply>"}]`,
		},
		{
			name: "missing output is left for the upstream to report",
			item: `{"type":"function_call_output","namespace":"agent","name":"goal_objective"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := json.RawMessage("[" + tt.item + "]")
			lowered, changed := LowerStandaloneFunctionCallOutputs(input, tt.opts)
			if tt.want == "" {
				require.False(t, changed)
				require.Equal(t, input, lowered)
				return
			}
			require.True(t, changed)
			require.Equal(t, "user", gjson.GetBytes(lowered, "0.role").String())
			require.JSONEq(t, tt.want, gjson.GetBytes(lowered, "0.content").Raw)
		})
	}
}

// goal 续跑的真实形态：长会话里既有已配对的工具调用，又夹着没有 call_id 的上下文。
const standaloneMixedHistoryInput = `[
	{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]},
	{"type":"function_call","call_id":"call_1","name":"exec","arguments":"{}"},
	{"type":"function_call_output","id":"fco_1","namespace":"agent","name":"goal_objective","output":"ship it"},
	{"type":"function_call_output","call_id":"call_1","output":"done"}
]`

func TestResponsesToChatKeepsStandaloneOutput(t *testing.T) {
	chat, err := ResponsesToChatCompletionsRequest(&ResponsesRequest{Model: "m", Input: json.RawMessage(standaloneMixedHistoryInput)})
	require.NoError(t, err)

	var roles []string
	goalSeen := false
	for i, msg := range chat.Messages {
		roles = append(roles, msg.Role)
		if msg.Role == "tool" {
			require.Equal(t, "call_1", msg.ToolCallID)
			require.Equal(t, "assistant", chat.Messages[i-1].Role, "工具结果必须紧跟调用")
		}
		if msg.Role == "user" && chatMessageContentText(msg.Content) == "<external_goal_objective>ship it</external_goal_objective>" {
			goalSeen = true
		}
	}
	require.True(t, goalSeen, "goal 上下文不能丢失: %v", roles)
}

func TestResponsesToAnthropicKeepsStandaloneOutput(t *testing.T) {
	req, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude", Input: json.RawMessage(standaloneMixedHistoryInput)})
	require.NoError(t, err)

	var texts, resultIDs []string
	for _, msg := range req.Messages {
		for _, block := range parseContentBlocks(msg.Content) {
			switch block.Type {
			case "text":
				texts = append(texts, block.Text)
			case "tool_result":
				resultIDs = append(resultIDs, block.ToolUseID)
			}
		}
	}
	require.Contains(t, texts, "<external_goal_objective>ship it</external_goal_objective>")
	require.Equal(t, []string{"call_1"}, resultIDs)
}
