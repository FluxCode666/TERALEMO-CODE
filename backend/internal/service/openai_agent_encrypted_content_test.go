package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func openAIAgentEncryptedHTTP400Response(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusBadRequest,
		Header: http.Header{
			"Content-Type": []string{"application/json"},
			"X-Request-Id": []string{"rid-agent-400"},
		},
		Body: io.NopCloser(strings.NewReader(body)),
	}
}

func openAIAgentEncryptedTestBody(promptKey string) []byte {
	return []byte(`{"model":"gpt-5","stream":true,"prompt_cache_key":"` + promptKey + `","input":[` +
		`{"type":"agent_message","id":"msg_1","content":[{"type":"encrypted_content","encrypted_content":"cipher_agent_1"}]},` +
		`{"type":"function_call_output","call_id":"call_1","output":[{"type":"encrypted_content","encrypted_content":"cipher_output_2"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}` +
		`]}`)
}

func TestOpenAIAgentEncryptedContentStreamRecoveryRewritesAndSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryCompletedEvent(),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()
	result, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIAgentEncryptedTestBody("agent-enc-stream"))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, "cipher_agent_1", gjson.GetBytes(upstream.bodies[0], "input.0.content.0.encrypted_content").String())
	require.Equal(t, "input_text", gjson.GetBytes(upstream.bodies[1], "input.0.content.0.type").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[1], "input.0.content.0.text").String())
	require.Equal(t, "msg_1", gjson.GetBytes(upstream.bodies[1], "input.0.id").String())
	require.Equal(t, "input_text", gjson.GetBytes(upstream.bodies[1], "input.1.output.0.type").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[1], "input.1.output.0.text").String())
	require.Equal(t, "call_1", gjson.GetBytes(upstream.bodies[1], "input.1.call_id").String())
	require.Contains(t, recorder.Body.String(), "response.completed")

	rawEvents, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := rawEvents.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	require.Equal(t, "stream_failed", events[0].Kind)
	require.Contains(t, events[0].Message, "account_id=7708")
	require.Contains(t, events[0].Message, "rewritten_parts=2")
	require.NotContains(t, events[0].Message, "cipher_agent_1")
	require.NotContains(t, events[0].Message, "cipher_output_2")
}

func TestOpenAIAgentEncryptedContentHTTP400AgentTaskUnavailableRewritesAllItems(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIAgentEncryptedHTTP400Response(`{"error":{"code":"codex_unsupported_capability","message":"input[0]: agent_task_unavailable","param":"input[0]","type":"invalid_request_error"}}`),
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryCompletedEvent(),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()
	result, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIAgentEncryptedTestBody("agent-enc-400-all"))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, "input_text", gjson.GetBytes(upstream.bodies[1], "input.0.content.0.type").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[1], "input.0.content.0.text").String())
	require.Equal(t, "input_text", gjson.GetBytes(upstream.bodies[1], "input.1.output.0.type").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[1], "input.1.output.0.text").String())
	require.Contains(t, recorder.Body.String(), "response.completed")
}

func TestOpenAIAgentEncryptedContentHTTP400TargetWithoutCiphertextDoesNotRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIAgentEncryptedHTTP400Response(`{"error":{"code":"codex_unsupported_capability","message":"input[2]: agent_task_unavailable","param":"input[2]","type":"invalid_request_error"}}`),
	)
	c, _ := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIAgentEncryptedTestBody("agent-enc-400-no-cipher"))
	require.Error(t, err)
	require.Len(t, upstream.bodies, 1)
}

const agentEncryptedOutputError = "Encrypted function output content could not be decrypted or decoded."

func openAIAgentEncryptedFailure() *http.Response {
	return openAIStreamEncryptedRecoveryResponse(
		openAIStreamEncryptedRecoveryCreatedEvent(),
		openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", agentEncryptedOutputError),
	)
}

func openAIAgentEncryptedSuccess() *http.Response {
	return openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), openAIStreamEncryptedRecoveryCompletedEvent())
}

func TestOpenAIAgentEncryptedContentDoesNotReplayAfterOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(openAIStreamEncryptedRecoveryResponse(
		openAIStreamEncryptedRecoveryCreatedEvent(),
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n",
		openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", agentEncryptedOutputError),
	))
	c, recorder := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIAgentEncryptedTestBody("agent-after-output"))
	require.Error(t, err)
	require.Len(t, upstream.bodies, 1)
	require.Contains(t, recorder.Body.String(), "visible")
	require.Contains(t, recorder.Body.String(), "invalid_encrypted_content")
}

func TestOpenAIAgentEncryptedContentRetryIsBounded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		failure func() *http.Response
		message string
	}{
		{"stream", openAIAgentEncryptedFailure, agentEncryptedOutputError},
		{"http", func() *http.Response {
			return openAIAgentEncryptedHTTP400Response(`{"error":{"code":"codex_unsupported_capability","message":"input[0]: agent_task_unavailable","param":"input[0]","type":"invalid_request_error"}}`)
		}, "agent_task_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, upstream := openAIStreamEncryptedRecoveryService(tc.failure(), tc.failure())
			c, recorder := openAIStreamEncryptedRecoveryContext()
			_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIAgentEncryptedTestBody("agent-retry-limit-"+tc.name))
			require.Error(t, err)
			require.Len(t, upstream.bodies, 2)
			require.Contains(t, recorder.Body.String(), tc.message)
		})
	}
}

func TestOpenAIAgentEncryptedContentAndReasoningHaveSeparateRetries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, order := range []string{"agent-first", "reasoning-first"} {
		t.Run(order, func(t *testing.T) {
			first := openAIAgentEncryptedFailure()
			second := openAIStreamEncryptedRecoveryResponse(
				openAIStreamEncryptedRecoveryCreatedEvent(),
				openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "The encrypted content could not be verified."),
			)
			if order == "reasoning-first" {
				first, second = second, first
			}
			svc, upstream := openAIStreamEncryptedRecoveryService(first, second, openAIAgentEncryptedSuccess())
			body := []byte(`{"model":"gpt-5","stream":true,"prompt_cache_key":"` + order + `","input":[
				{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"agent-cipher"}]},
				{"type":"reasoning","id":"rs_1","encrypted_content":"reasoning-cipher","summary":[{"type":"summary_text","text":"useful summary"}]}
			]}`)
			c, recorder := openAIStreamEncryptedRecoveryContext()
			_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), body)
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 3)
			require.Equal(t, order == "reasoning-first", gjson.GetBytes(upstream.bodies[1], "input.0.content.0.encrypted_content").Exists())
			require.Equal(t, order == "agent-first", gjson.GetBytes(upstream.bodies[1], "input.1.encrypted_content").Exists())
			require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[2], "input.0.content.0.text").String())
			require.False(t, gjson.GetBytes(upstream.bodies[2], "input.1.encrypted_content").Exists())
			require.Equal(t, "useful summary", gjson.GetBytes(upstream.bodies[2], "input.1.summary.0.text").String())
			require.Contains(t, recorder.Body.String(), "response.completed")
			require.NotContains(t, recorder.Body.String(), "invalid_encrypted_content")
		})
	}
}

func TestOpenAIAgentEncryptedContentLineageIsScopedToAccountAndDigest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIAgentEncryptedFailure(), openAIAgentEncryptedSuccess(),
		openAIAgentEncryptedSuccess(), openAIAgentEncryptedSuccess(),
	)
	account := openAIStreamEncryptedRecoveryAccount()
	body := openAIAgentEncryptedTestBody("agent-lineage")
	c, _ := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, openAIAgentEncryptedTestBody("agent-lineage"), body)

	// This account only rejected the old ciphertext. A new result may be readable.
	next := []byte(strings.Replace(string(body), "cipher_output_2", "new_ciphertext", 1))
	c, _ = openAIStreamEncryptedRecoveryContext()
	_, err = svc.Forward(context.Background(), c, account, next)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 3)
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(upstream.bodies[2], "input.0.content.0.text").String())
	require.Equal(t, "new_ciphertext", gjson.GetBytes(upstream.bodies[2], "input.1.output.0.encrypted_content").String())

	originalAccount := openAIStreamEncryptedRecoveryAccount()
	originalAccount.ID++
	c, _ = openAIStreamEncryptedRecoveryContext()
	_, err = svc.Forward(context.Background(), c, originalAccount, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 4)
	require.Equal(t, upstream.bodies[0], upstream.bodies[3])
}

func TestOpenAIAgentEncryptedContentPlaintextAndEncryptedArguments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(openAIAgentEncryptedFailure(), openAIAgentEncryptedSuccess())
	body := []byte(`{"model":"gpt-5","stream":true,"prompt_cache_key":"agent-plaintext","input":[
		{"type":"agent_message","content":[
			{"type":"encrypted_content","encrypted_content":"  read this file  "},
			{"type":"encrypted_content","encrypted_content":"请继续执行"},
			{"type":"encrypted_content","encrypted_content":"ab+/cd=="},
			{"type":"encrypted_content","encrypted_content":"v1:enc.payload===.mac"},
			{"type":"input_text","text":"unchanged"}
		]},
		{"type":"function_call","name":"send_input","call_id":"call_2","encrypted_content":"cipher-call","encrypted_function_args":["message"],"arguments":"{\"message\":\"secret\",\"other\":42}"},
		{"type":"custom_tool_call_output","call_id":"call_3","output":[{"type":"encrypted_content","encrypted_content":"custom-cipher"}]}
	]}`)
	c, recorder := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	rewritten := upstream.bodies[1]
	parts := gjson.GetBytes(rewritten, "input.0.content").Array()
	want := []string{"  read this file  ", "请继续执行", openAIAgentEncryptedContentPlaceholder, openAIAgentEncryptedContentPlaceholder, "unchanged"}
	require.Len(t, parts, len(want))
	for i, part := range parts {
		require.Equal(t, "input_text", part.Get("type").String())
		require.Equal(t, want[i], part.Get("text").String())
		require.False(t, part.Get("encrypted_content").Exists())
	}
	call := gjson.GetBytes(rewritten, "input.1")
	require.Equal(t, "call_2", call.Get("call_id").String())
	require.Equal(t, "[]", call.Get("encrypted_function_args").Raw)
	require.False(t, call.Get("encrypted_content").Exists())
	args := gjson.Parse(call.Get("arguments").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, args.Get("message").String())
	require.Equal(t, int64(42), args.Get("other").Int())
	require.Equal(t, "input_text", gjson.GetBytes(rewritten, "input.2.output.0.type").String())
	require.Equal(t, openAIAgentEncryptedContentPlaceholder, gjson.GetBytes(rewritten, "input.2.output.0.text").String())
	require.Contains(t, recorder.Body.String(), "response.completed")
}

func TestOpenAIAgentEncryptedContentAbsentPreservesBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream := openAIStreamEncryptedRecoveryService(openAIAgentEncryptedFailure(), openAIAgentEncryptedSuccess(), openAIAgentEncryptedSuccess())
	account := openAIStreamEncryptedRecoveryAccount()
	c, _ := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, account, openAIAgentEncryptedTestBody("agent-no-cipher"))
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)

	body := []byte(`{ "model":"gpt-5", "stream":true, "instructions":"continue", "prompt_cache_key":"agent-no-cipher", "input":[
		{"type":"reasoning", "encrypted_content":"cipher_agent_1", "summary":[]},
		{"type":"function_call_output", "call_id":"call_1", "output":"hello"}
	]}`)
	got, count, digests, err := rewriteOpenAIAgentEncryptedContentRaw(body, nil)
	require.NoError(t, err)
	require.Zero(t, count)
	require.Empty(t, digests)
	require.Equal(t, body, got)
	c, _ = openAIStreamEncryptedRecoveryContext()
	_, err = svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 3)
	require.Equal(t, string(body), string(upstream.bodies[2]))
}
