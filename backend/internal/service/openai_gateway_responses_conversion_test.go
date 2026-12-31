//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardChatConversion(t *testing.T, account *Account, path, body string) ([]byte, *OpenAIForwardResult) {
	t.Helper()
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"chatcmpl_1","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	var result *OpenAIForwardResult
	var err error
	if path == "/v1/messages" {
		result, err = svc.ForwardAsAnthropic(context.Background(), c, account, []byte(body), "", "")
	} else {
		result, err = svc.Forward(context.Background(), c, account, []byte(body))
	}
	require.NoError(t, err)
	require.NotNil(t, result)
	return upstream.lastBody, result
}

func TestForwardResponses_ChatFallbackUsesLastValidConfigurationEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		model, update, want string
		official            bool
	}{
		{"gpt-5.4", "high", "high", false},
		{"gpt-5.4", "none", "", false},
		{"gpt-5.4-high", "none", "", false},
		{"gpt-6-luna", "none", "none", true},
		{"deepseek-v4-pro", "max", "max", false},
	} {
		t.Run(tc.model+"/"+tc.update, func(t *testing.T) {
			account := forceChatResponsesFallbackAccount()
			if tc.official {
				account.Credentials["base_url"] = "https://api.openai.com/v1"
			}
			body := `{"model":"` + tc.model + `","reasoning":{"effort":"low"},"input":[
				{"type":"configuration_update","reasoning":{"effort":"medium"}},
				{"type":"configuration_update","reasoning":{"effort":"` + tc.update + `"}},
				{"type":"configuration_update","reasoning":{"effort":null}},
				{"role":"user","content":"hi"}]}`
			out, result := forwardChatConversion(t, account, "/v1/responses", body)
			require.Equal(t, tc.want, gjson.GetBytes(out, "reasoning_effort").String())
			require.Equal(t, tc.want, optionalStringValue(result.ReasoningEffort))
			require.Equal(t, tc.update, optionalStringValue(CanonicalRequestedReasoningEffort([]byte(body), tc.model)))
		})
	}
}

func TestForwardResponses_ChatFallbackDoesNotReuseOverriddenEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, model, pin, last, want string }{
		{"unknown value keeps the pinned effort", "gpt-5.4", "low", `{"effort":"unknown"}`, "low"},
		{"disabled drops the pinned effort", "gpt-5.4", "high", `{"effort":"disabled"}`, ""},
		{"persistent drops the pinned effort", "gpt-5.4", "high", `{"experimental":{"persistent":{"deadline":"24h"}}}`, ""},
		{"disabled is not inferred from a model suffix", "gpt-5.4-high", "disabled", `{"effort":"disabled"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"` + tc.model + `","reasoning":{"effort":"` + tc.pin + `"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"configuration_update","reasoning":` + tc.last + `},{"role":"user","content":"hi"}]}`
			out, result := forwardChatConversion(t, forceChatResponsesFallbackAccount(), "/v1/responses", body)
			require.Equal(t, tc.want, gjson.GetBytes(out, "reasoning_effort").String())
			require.Equal(t, tc.want, optionalStringValue(result.ReasoningEffort))
		})
	}
}

func TestGatewayForwardAsResponses_PersistentDropsPinnedEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{newJSONBodyWithSSEContentTypeResponse(namespaceToolAnthropicStream())}}
	svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, tlsFPProfileService: &TLSFingerprintProfileService{}}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key"}}
	body := `{"model":"claude-opus-4-6","reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}},{"role":"user","content":"hi"}]}`
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	result, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)
	require.False(t, gjson.GetBytes(upstream.requestBodies[0], "output_config").Exists())
	require.False(t, gjson.GetBytes(upstream.requestBodies[0], "thinking").Exists())
	require.Nil(t, result.ReasoningEffort)
}

func TestForwardAsAnthropic_ChatFallbackSamplingFollowsMappedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		model, mapped string
		want          bool
	}{{"alias", "gpt-6-luna", false}, {"gpt-6-luna", "gpt-4o", true}} {
		t.Run(tc.mapped, func(t *testing.T) {
			account := forceChatMessagesFallbackAccount()
			account.Credentials["model_mapping"] = map[string]any{tc.model: tc.mapped}
			account.Credentials["base_url"] = "https://api.openai.com/v1"
			body := `{"model":"` + tc.model + `","max_tokens":200,"messages":[{"role":"user","content":"hi"}],"temperature":0.3,"top_p":0.5,"stop_sequences":["END"]}`
			out, _ := forwardChatConversion(t, account, "/v1/messages", body)
			require.Equal(t, tc.mapped, gjson.GetBytes(out, "model").String())
			for _, field := range []string{"temperature", "top_p", "stop"} {
				require.Equal(t, tc.want, gjson.GetBytes(out, field).Exists(), field)
			}
		})
	}
}

func TestGatewayForwardAsResponses_ConfigurationEffortAndAllowedNamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, kind := range []string{"function", "custom"} {
		t.Run(kind, func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{newJSONBodyWithSSEContentTypeResponse(namespaceToolAnthropicStream())}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, tlsFPProfileService: &TLSFingerprintProfileService{}}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key"}}
			body := `{"model":"claude-opus-4-6","reasoning":{"effort":"low"},"input":[
				{"type":"configuration_update","reasoning":{"effort":"xhigh"}},
				{"type":"configuration_update","reasoning":{"effort":null}},
				{"role":"user","content":"hi"}],
				"tools":[{"type":"namespace","name":"docs","tools":[{"type":"` + kind + `","name":"read"}]},{"type":"function","name":"read"}],
				"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"` + kind + `","name":"read","namespace":"docs"}]}}`
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			result, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
			require.NoError(t, err)
			require.Len(t, upstream.requestBodies, 1)
			out := upstream.requestBodies[0]
			require.Equal(t, "max", gjson.GetBytes(out, "output_config.effort").String())
			require.Equal(t, "max", optionalStringValue(result.ReasoningEffort))
			require.Equal(t, "xhigh", optionalStringValue(CanonicalRequestedReasoningEffort([]byte(body))))
			require.Len(t, gjson.GetBytes(out, "tools").Array(), 1)
			require.Equal(t, "docs__read", gjson.GetBytes(out, "tools.0.name").String())
		})
	}
}

func TestOpenAINonStreamingSSE_RecoversBothEncryptedContentKinds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, order := range []string{"agent-first", "reasoning-first"} {
		t.Run(order, func(t *testing.T) {
			first := openAIAgentEncryptedFailure()
			second := openAIStreamEncryptedRecoveryResponse("event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}}}` + "\n\n")
			if order == "reasoning-first" {
				first, second = second, first
			}
			svc, upstream := openAIStreamEncryptedRecoveryService(first, second, openAIAgentEncryptedSuccess())
			body := []byte(`{"model":"gpt-5","stream":false,"input":[
				{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"agent-cipher"}]},
				{"type":"reasoning","id":"rs_1","encrypted_content":"reasoning-cipher","summary":[{"type":"summary_text","text":"summary"}]},
				{"type":"compaction","encrypted_content":"compaction-cipher"},
				{"role":"user","content":"continue"}]}`)
			c, rec := openAIStreamEncryptedRecoveryContext()
			result, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), body)
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 3)
			require.Equal(t, order == "reasoning-first", gjson.GetBytes(upstream.bodies[1], "input.0.content.0.encrypted_content").Exists())
			require.Equal(t, order == "agent-first", gjson.GetBytes(upstream.bodies[1], "input.1.encrypted_content").Exists())
			require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[2], "input.0.content.0.text").String())
			require.NotContains(t, string(upstream.bodies[2]), "encrypted_content")
			require.Equal(t, "summary", gjson.GetBytes(upstream.bodies[2], "input.1.summary.0.text").String())
			require.Equal(t, 10, result.Usage.InputTokens)
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, gjson.Valid(rec.Body.String()))
			require.Equal(t, "resp_7708", gjson.Get(rec.Body.String(), "id").String())
			raw, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			require.Len(t, raw, 2)
		})
	}
}

func TestOpenAINonStreamingSSE_EncryptedContentFailurePreservesProtocolError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, body, message string
		attempts            int
	}{
		{"agent", strings.Replace(string(openAIAgentEncryptedTestBody("nonstream-bounded")), `"stream":true`, `"stream":false`, 1), agentEncryptedOutputError, 2},
		{"reasoning", strings.Replace(string(openAIStreamEncryptedRecoveryBody()), `"stream":true`, `"stream":false`, 1), "The encrypted content could not be verified.", 2},
		{"unrecoverable", `{"model":"gpt-5","stream":false,"input":"hello"}`, agentEncryptedOutputError, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := func() *http.Response {
				return openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", tc.message))
			}
			svc, upstream := openAIStreamEncryptedRecoveryService(fail(), fail())
			c, rec := openAIStreamEncryptedRecoveryContext()
			_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), []byte(tc.body))
			require.Error(t, err)
			require.Len(t, upstream.bodies, tc.attempts)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.JSONEq(t, `{"error":{"type":"upstream_error","message":"`+tc.message+`"}}`, rec.Body.String())
		})
	}
}

func TestOpenAINonStreamingSSE_EmptyOutputKeepsRefusalAndCustomInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, pass := range []bool{false, true} {
		resp := openAIStreamEncryptedRecoveryResponse(
			"data: "+`{"type":"response.refusal.delta","output_index":0,"delta":"cannot"}`+"\n\n",
			"data: "+`{"type":"response.refusal.done","output_index":0,"refusal":"cannot comply"}`+"\n\n",
			"data: "+`{"type":"response.output_item.added","output_index":1,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"c","name":"exec","input":""}}`+"\n\n",
			"data: "+`{"type":"response.custom_tool_call_input.delta","output_index":1,"delta":"pw"}`+"\n\n",
			"data: "+`{"type":"response.custom_tool_call_input.done","output_index":1,"input":"pwd"}`+"\n\n",
			"data: "+`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`+"\n\n",
		)
		svc, _ := openAIStreamEncryptedRecoveryService()
		c, rec := openAIStreamEncryptedRecoveryContext()
		account := openAIStreamEncryptedRecoveryAccount()
		var err error
		if pass {
			_, err = svc.handleNonStreamingResponsePassthrough(context.Background(), resp, c, account, "gpt-5", "gpt-5")
		} else {
			_, err = svc.handleNonStreamingResponse(context.Background(), resp, c, account, "gpt-5", "gpt-5")
		}
		require.NoError(t, err)
		require.Equal(t, "cannot comply", gjson.Get(rec.Body.String(), "output.0.content.0.refusal").String())
		require.Equal(t, "pwd", gjson.Get(rec.Body.String(), "output.1.input").String())
	}
}

func TestForwardResponses_NativeAnthropicUsesConfigurationEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"kimi-k2","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"user","content":"hi"}]}`)
	upstream := &httpUpstreamRecorder{resp: nativeAnthropicStreamResponse()}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	result, err := svc.Forward(context.Background(), adaptiveProtocolTestContext("/v1/responses", body), nativeAnthropicTestAccount(), body)
	require.NoError(t, err)
	require.Equal(t, "high", gjson.GetBytes(upstream.lastBody, "output_config.effort").String())
	require.Equal(t, "high", optionalStringValue(result.ReasoningEffort))
}

func TestAntigravityCompat_ResponsesNamespacedCustomToolAndEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []string{"true", "false"} {
		t.Run(stream, func(t *testing.T) {
			resp := openAIStreamEncryptedRecoveryResponse("data: " + `{"response":{"responseId":"resp_3757","candidates":[{"content":{"parts":[{"functionCall":{"id":"call_3757","name":"docs__edit","args":{"input":"patch"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n")
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{resp}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			body := []byte(`{"model":"claude-sonnet-4-6","reasoning":{"effort":"high"},"stream":` + stream + `,"input":[{"type":"configuration_update","reasoning":{"effort":"minimal"}},{"role":"user","content":"hi"}],"tools":[{"type":"namespace","name":"docs","tools":[{"type":"custom","name":"edit"}]}]}`)
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
			result, err := svc.ForwardAsResponses(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
			require.NoError(t, err)
			require.Equal(t, "low", optionalStringValue(result.ReasoningEffort))
			require.Equal(t, "docs__edit", gjson.GetBytes(upstream.requestBodies[0], "request.tools.0.functionDeclarations.0.name").String())
			item := gjson.Get(rec.Body.String(), "output.0")
			if stream == "true" {
				forEachOpenAISSEFrame(rec.Body.String(), func(typ string, data []byte) {
					if typ == "response.output_item.done" {
						item = gjson.GetBytes(data, "item")
					}
				})
			}
			require.Equal(t, "custom_tool_call", item.Get("type").String(), rec.Body.String())
			require.Equal(t, "docs", item.Get("namespace").String())
			require.Equal(t, "edit", item.Get("name").String())
			require.Equal(t, "patch", item.Get("input").String())
		})
	}
}

func TestOpenAINonStreamingSSE_CombinesDoneAndPartialOutput(t *testing.T) {
	response := strings.Join([]string{
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs1","encrypted_content":"opaque","extra":"keep"}}`,
		`data: {"type":"response.refusal.delta","item_id":"msg1","output_index":1,"delta":"cannot"}`,
		`data: {"type":"response.refusal.delta","item_id":"msg2","output_index":3,"delta":"declined"}`,
		`data: {"type":"response.refusal.done","item_id":"msg1","output_index":1,"refusal":"cannot comply"}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"c","name":"exec","input":""}}`,
		`data: {"type":"response.custom_tool_call_input.done","item_id":"ctc_1","output_index":2,"input":"pwd"}`,
		`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"c","name":"exec","provider_id":"keep"}}`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
	}, "\n\n")
	output, ok := reconstructResponseOutputFromSSE(response)
	require.True(t, ok)
	items := gjson.ParseBytes(output).Array()
	require.Len(t, items, 4)
	require.Equal(t, "msg2", items[3].Get("id").String())
	require.Equal(t, "declined", items[3].Get("content.0.refusal").String())
	require.Equal(t, "keep", items[0].Get("extra").String())
	require.Equal(t, "opaque", items[0].Get("encrypted_content").String())
	require.Equal(t, "msg1", items[1].Get("id").String())
	require.Equal(t, "cannot comply", items[1].Get("content.0.refusal").String())
	require.Equal(t, "pwd", items[2].Get("input").String())
	require.Equal(t, "keep", items[2].Get("provider_id").String())
}
