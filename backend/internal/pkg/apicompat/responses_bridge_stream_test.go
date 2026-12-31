package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBufferedResponseAccumulator_PrefersCallIDOverPosition(t *testing.T) {
	for _, kind := range []string{"custom_tool_call", "function_call"} {
		t.Run(kind, func(t *testing.T) {
			acc := NewBufferedResponseAccumulator()
			delta := "response.function_call_arguments.delta"
			if kind == "custom_tool_call" {
				delta = "response.custom_tool_call_input.delta"
			}
			for i, id := range []string{"a", "b"} {
				acc.ProcessEvent(&ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: i, Item: &ResponsesOutput{Type: kind, CallID: id}})
				acc.ProcessEvent(&ResponsesStreamEvent{Type: delta, OutputIndex: i, Delta: id + "-data"})
			}
			for _, tc := range []struct{ id, want string }{{"b", "b-data"}, {"unknown", ""}, {"", "a-data"}} {
				resp := &ResponsesResponse{Output: []ResponsesOutput{{Type: kind, CallID: tc.id}}}
				acc.SupplementResponseOutput(resp)
				if kind == "custom_tool_call" {
					require.Equal(t, tc.want, resp.Output[0].Input)
				} else {
					require.Equal(t, tc.want, resp.Output[0].Arguments)
				}
			}
		})
	}
}

func TestChatCompletionsStream_InterleavedToolIDsWithoutIndex(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"id":"b","type":"function","function":{"name":"g","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"id":"a","type":"function","function":{"arguments":"1"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	}
	want := []assembledToolUse{{ID: "a", Name: "f", Input: `{"x":1}`}, {ID: "b", Name: "g", Input: "{}"}}
	t.Run("responses", func(t *testing.T) {
		var got []assembledToolUse
		args := map[int]string{}
		for _, e := range collectStreamEvents(t, chunks) {
			switch e.Type {
			case "response.function_call_arguments.delta":
				args[e.OutputIndex] += e.Delta
			case "response.output_item.done":
				require.Equal(t, args[e.OutputIndex], e.Item.Arguments)
				got = append(got, assembledToolUse{ID: e.Item.CallID, Name: e.Item.Name, Input: e.Item.Arguments})
			}
		}
		require.Equal(t, want, got)
	})
	t.Run("anthropic", func(t *testing.T) {
		events := collectAnthropicStreamEvents(t, chunks)
		open := -1
		for _, e := range events {
			switch e.Type {
			case "content_block_start":
				require.Equal(t, -1, open)
				open = *e.Index
			case "content_block_delta":
				require.Equal(t, open, *e.Index)
			case "content_block_stop":
				require.Equal(t, open, *e.Index)
				open = -1
			}
		}
		require.Equal(t, -1, open)
		require.Equal(t, want, assembleToolUseBlocks(events))
	})
}

func TestChatCompletionsStream_TerminalOutputReusesDoneItemsByOutputIndex(t *testing.T) {
	events := collectStreamEvents(t, []string{
		`{"choices":[{"delta":{"reasoning_content":"plan"}}]}`,
		`{"choices":[{"delta":{"content":"ok"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":7,"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":2,"id":"b","type":"function","function":{"name":"g","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	})
	var done []ResponsesOutput
	var terminal *ResponsesResponse
	for _, e := range events {
		switch e.Type {
		case "response.output_item.done":
			require.Equal(t, len(done), e.OutputIndex)
			done = append(done, *e.Item)
		case "response.completed":
			require.Nil(t, terminal)
			terminal = e.Response
		}
	}
	require.Len(t, done, 4)
	require.NotNil(t, terminal)
	require.Equal(t, done, terminal.Output)
}

func TestBufferedResponseAccumulator_RefusalAndCustomItemSnapshots(t *testing.T) {
	acc := NewBufferedResponseAccumulator()
	for i, s := range []string{"cannot", " comply"} {
		if i == 0 {
			acc.ProcessEvent(&ResponsesStreamEvent{Type: "response.refusal.delta", Delta: s})
		}
		acc.ProcessEvent(&ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: i, Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "refusal", Refusal: s}}}})
	}
	acc.ProcessEvent(&ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 2, Item: &ResponsesOutput{Type: "custom_tool_call", CallID: "c", Name: "edit", Input: "patch"}})
	resp := &ResponsesResponse{}
	acc.SupplementResponseOutput(resp)
	require.Len(t, resp.Output, 2)
	require.Equal(t, "cannot comply", resp.Output[0].Content[0].Refusal)
	require.Equal(t, "patch", resp.Output[1].Input)
}

func TestResponsesEventToChatChunks_CitationOffsetsIncludePreviousParts(t *testing.T) {
	state := NewResponsesEventToChatState()
	for _, evt := range []ResponsesStreamEvent{
		{Type: "response.output_text.delta", Delta: "你好"},
		{Type: "response.output_text.delta", ContentIndex: 1, Delta: "链"},
		{Type: "response.output_text.delta", ContentIndex: 1, Delta: "接"},
		{Type: "response.output_text.delta", OutputIndex: 1, Delta: "ab"},
	} {
		ResponsesEventToChatChunks(&evt, state)
	}
	for _, tc := range []struct{ output, part, start int }{{0, 1, 2}, {1, 0, 4}, {0, 0, 0}} {
		evt := &ResponsesStreamEvent{Type: "response.output_text.annotation.added", OutputIndex: tc.output, ContentIndex: tc.part, Annotation: &ResponsesAnnotation{Type: "url_citation", URL: "https://example.com", EndIndex: 2}}
		chunks := ResponsesEventToChatChunks(evt, state)
		require.Len(t, chunks, 1)
		citation := chunks[0].Choices[0].Delta.Annotations[0].URLCitation
		require.Equal(t, tc.start, citation.StartIndex)
		require.Equal(t, tc.start+2, citation.EndIndex)
	}
}
