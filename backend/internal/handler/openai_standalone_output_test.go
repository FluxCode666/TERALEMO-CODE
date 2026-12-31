//go:build unit

package handler

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type openAIStandaloneOutputUpstream struct {
	service.HTTPUpstream
	bodies [][]byte
}

func (u *openAIStandaloneOutputUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, body)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(bytes.NewBufferString(`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","model":"gpt-5.1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}

data: [DONE]

`)),
	}, nil
}

func TestOpenAIResponsesAcceptsCodexStandaloneOutputs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		goal       = `{"type":"function_call_output","id":"fco_goal","namespace":"agent","name":"goal_objective","output":"ship it"}`
		goalText   = `<external_goal_objective>ship it</external_goal_objective>`
		history    = `{"type":"function_call","call_id":"call_1","name":"exec","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"done"},{"type":"web_search_call","id":"ws_1","status":"completed"},`
		delegation = `{"type":"function_call_output","id":"fco_task","namespace":"codex_app","name":"send_message_to_thread","output":"` + delegationEnvelope + `"}`
	)
	tests := []struct {
		name      string
		input     string
		wantTexts []string
	}{
		{"first turn", goal, []string{goalText}},
		{"after paired tool history", history + goal, []string{goalText}},
		{"next to a delegated task", history + goal + "," + delegation, []string{goalText, delegationEnvelope}},
		{"unknown namespace", `{"type":"function_call_output","namespace":"acme","name":"hook_note","output":"n"}`, []string{`<external_hook_note>n</external_hook_note>`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &openAIStandaloneOutputUpstream{}
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
			c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
			c.Request.Body = io.NopCloser(bytes.NewBufferString(`{"model":"gpt-5.1","stream":false,"input":[` + tt.input + `]}`))

			handler.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, upstream.bodies, 1)
			var texts []string
			gjson.GetBytes(upstream.bodies[0], "input").ForEach(func(_, item gjson.Result) bool {
				switch item.Get("type").String() {
				case "message":
					if item.Get("role").String() == "user" {
						texts = append(texts, item.Get("content.0.text").String())
					}
				case "function_call_output":
					require.NotEmpty(t, item.Get("call_id").String())
					require.NotContains(t, item.Get("call_id").String(), "goal", "不能用 item id 伪造 call_id")
				}
				return true
			})
			require.Equal(t, tt.wantTexts, texts)
		})
	}
}

func TestOpenAIResponsesKeepsEncryptedStandaloneOutputNative(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &openAIStandaloneOutputUpstream{}
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
	c.Request.Body = io.NopCloser(bytes.NewBufferString(`{"model":"gpt-5.1","stream":false,"input":[{"type":"function_call_output","id":"fco_1","namespace":"guardian","name":"subagent_reply","output":[{"type":"encrypted_content","encrypted_content":"gAAA"}]}]}`))

	handler.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, upstream.bodies, 1)
	item := gjson.GetBytes(upstream.bodies[0], "input.0")
	require.Equal(t, "function_call_output", item.Get("type").String())
	require.Equal(t, "guardian", item.Get("namespace").String())
	require.Equal(t, "subagent_reply", item.Get("name").String())
	require.False(t, item.Get("call_id").Exists())
	require.Equal(t, "gAAA", item.Get("output.0.encrypted_content").String())
}

func TestOpenAIResponsesStillRejectsUnidentifiableToolOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, input := range []string{
		`{"type":"function_call_output","output":"orphan"}`,
		`{"type":"function_call_output","call_id":"call_unknown","name":"exec","output":"orphan"}`,
	} {
		upstream := &openAIStandaloneOutputUpstream{}
		handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
		c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
		c.Request.Body = io.NopCloser(bytes.NewBufferString(`{"model":"gpt-5.1","stream":false,"input":[` + input + `]}`))

		handler.Responses(c)

		require.Equal(t, http.StatusBadRequest, rec.Code, input)
		require.Empty(t, upstream.bodies)
	}
}

func TestOpenAIResponsesAcceptsServerToolSearchOutputWithoutCallID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		input string
	}{
		{
			name:  "standalone_server_tool_search_output",
			input: `{"type":"tool_search_call","id":"tsc_1","execution":"server","arguments":{"paths":["weather"]}},{"type":"tool_search_output","id":"tso_1","execution":"server","status":"completed","tools":[{"type":"function","name":"get_weather"}]}`,
		},
		{
			name:  "mixed_with_item_reference_and_paired_output",
			input: `{"type":"item_reference","id":"call_1"},{"type":"function_call_output","call_id":"call_1","output":"ok"},{"type":"tool_search_output","id":"tso_1","execution":"server","status":"completed","tools":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIStandaloneOutputUpstream{}
			handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
			c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
			c.Request.Body = io.NopCloser(bytes.NewBufferString(`{"model":"gpt-5.1","stream":false,"input":[` + tc.input + `]}`))

			handler.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, upstream.bodies, 1)
		})
	}
}
