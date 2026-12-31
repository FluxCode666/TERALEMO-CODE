//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIEncryptedRetry_RepeatedAgentFailurePreservesCompaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		failure func() *http.Response
	}{
		{"sse", openAIAgentEncryptedFailure},
		{"http", func() *http.Response {
			return openAIAgentEncryptedHTTP400Response(`{"error":{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"Encrypted function output content could not be decrypted or decoded."}}`)
		}},
		{"task", func() *http.Response {
			return openAIAgentEncryptedHTTP400Response(`{"error":{"code":"codex_unsupported_capability","type":"invalid_request_error","message":"input[1]: agent_task_unavailable","param":"input[1]"}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, up := openAIStreamEncryptedRecoveryService(tc.failure(), tc.failure(), openAIAgentEncryptedSuccess(), openAIAgentEncryptedSuccess())
			body := []byte(`{"model":"gpt-5","stream":true,"prompt_cache_key":"repeat","input":[{"type":"context_compaction","id":"cmp_good","encrypted_content":"good-summary"},{"type":"agent_message","author":"worker","recipient":"parent","content":[{"type":"encrypted_content","encrypted_content":"agent-opaque"}]},{"type":"message","role":"user","content":"continue"}]}`)
			account := openAIStreamEncryptedRecoveryAccount()
			c, _ := openAIStreamEncryptedRecoveryContext()
			_, err := svc.Forward(context.Background(), c, account, body)
			require.Error(t, err)
			require.Len(t, up.bodies, 2)
			require.Contains(t, string(up.lastBody), "good-summary")
			account.ID++
			c, _ = openAIStreamEncryptedRecoveryContext()
			_, err = svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Len(t, up.bodies, 3)
			require.Contains(t, string(up.lastBody), "good-summary")
			require.Contains(t, string(up.lastBody), "agent-opaque")
		})
	}
}

func TestOpenAIEncryptedRetry_HTTPErrorAfterStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"immediate", "keepalive", "rejected-field"} {
		t.Run(mode, func(t *testing.T) {
			first := openAIAgentEncryptedFailure()
			const failure = `{"error":{"type":"invalid_request_error","code":"invalid_value","message":"Bad input item","param":"input[0]"}}`
			body := openAIAgentEncryptedTestBody(mode)
			responses := []*http.Response{first}
			if mode == "rejected-field" {
				body = []byte(strings.Replace(string(body), `"stream":true`, `"stream":true,"truncation":"auto"`, 1))
				responses = append(responses, openAIAgentEncryptedHTTP400Response(`{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: 'truncation'.","param":"truncation"}}`))
			}
			responses = append(responses, openAIAgentEncryptedHTTP400Response(failure))
			svc, up := openAIStreamEncryptedRecoveryService(responses...)
			if mode != "immediate" {
				svc.cfg.Gateway.StreamKeepaliveInterval = 1
				pr, pw := io.Pipe()
				original := first.Body
				first.Body = pr
				go func() {
					defer original.Close()
					time.Sleep(1450 * time.Millisecond)
					_, _ = io.Copy(pw, original)
					_ = pw.Close()
				}()
			}
			c, rec := openAIStreamEncryptedRecoveryContext()
			_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), body)
			require.Error(t, err)
			require.Len(t, up.bodies, len(responses))
			if mode == "rejected-field" {
				require.False(t, gjson.GetBytes(up.lastBody, "truncation").Exists())
			}
			r := rec.Result()
			defer r.Body.Close()
			if mode == "immediate" {
				require.Equal(t, http.StatusBadRequest, r.StatusCode)
				require.Contains(t, r.Header.Get("Content-Type"), "application/json")
				require.JSONEq(t, failure, rec.Body.String())
				return
			}
			require.Equal(t, http.StatusOK, r.StatusCode)
			require.Contains(t, r.Header.Get("Content-Type"), "text/event-stream")
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.failed"))
			kind, data, ok := extractOpenAISSETerminalEvent(rec.Body.String())
			require.True(t, ok)
			require.Equal(t, "response.failed", kind)
			require.JSONEq(t, gjson.Get(failure, "error").Raw, gjson.GetBytes(data, "response.error").Raw)
		})
	}
}

func TestOpenAIEncryptedRetry_PassthroughKeepsFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []string{"true", "false"} {
		failed := "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded."}}}` + "\n\n"
		svc, up := openAIStreamEncryptedRecoveryService(openAIStreamEncryptedRecoveryResponse(failed))
		account := openAIStreamEncryptedRecoveryAccount()
		account.Extra["openai_passthrough"] = true
		c, _ := openAIStreamEncryptedRecoveryContext()
		body := strings.Replace(string(openAIAgentEncryptedTestBody("pass")), `"stream":true`, `"stream":`+stream, 1)
		_, err := svc.Forward(context.Background(), c, account, []byte(body))
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Len(t, up.bodies, 1)
		require.Contains(t, string(up.lastBody), "cipher_agent_1")
		require.False(t, failover.ShouldReportAccountScheduleFailure())
	}
}

func TestOpenAIEncryptedRetry_SDKTopLevelCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	failed := "event: error\ndata: " + `{"type":"error","sequence_number":1,"code":"invalid_encrypted_content","message":"The encrypted content could not be verified.","param":"input[0]"}` + "\n\n"
	svc, up := openAIStreamEncryptedRecoveryService(openAIStreamEncryptedRecoveryResponse(failed), openAIAgentEncryptedSuccess())
	c, rec := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIStreamEncryptedRecoveryBody())
	require.NoError(t, err)
	require.Len(t, up.bodies, 2)
	require.NotContains(t, string(up.lastBody), "stale-ciphertext")
	require.Contains(t, rec.Body.String(), "response.completed")
}

func TestOpenAIEncryptedRetry_UsageAndModelBelongToAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, kind := range []string{"agent", "reasoning"} {
		t.Run(kind, func(t *testing.T) {
			msg := agentEncryptedOutputError
			body := openAIAgentEncryptedTestBody("observer")
			if kind == "reasoning" {
				msg = "The encrypted content could not be verified."
				body = openAIStreamEncryptedRecoveryBody()
			}
			failed := "event: response.failed\ndata: " + `{"type":"response.failed","response":{"id":"resp_failed","model":"gpt-5-2025-08-07","status":"failed","service_tier":"default","usage":{"input_tokens":77,"output_tokens":3,"total_tokens":80},"error":{"code":"invalid_encrypted_content","message":"` + msg + `"}}}` + "\n\n"
			first := openAIStreamEncryptedRecoveryResponse(failed)
			first.Header.Set("X-Request-Id", "first-failed")
			svc, up := openAIStreamEncryptedRecoveryService(first, openAIAgentEncryptedSuccess())
			account := openAIStreamEncryptedRecoveryAccount()
			body = []byte(strings.Replace(string(body), `"stream":true`, `"stream":true,"service_tier":"priority"`, 1))
			c, rec := openAIStreamEncryptedRecoveryContext()
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Len(t, up.bodies, 2)
			require.NotContains(t, rec.Body.String(), "resp_failed")
			require.Equal(t, 10, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
			resolution := ApplyOpenAIServiceTierBillingResolution(account, result)
			require.False(t, resolution.Downgraded)
			require.Empty(t, resolution.Observed)
			require.False(t, result.UpstreamResponseModelConflict)
			raw, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			events, ok := raw.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, events, 1)
			require.Equal(t, "first-failed", events[0].UpstreamRequestID)
			require.Contains(t, events[0].Message, "input_tokens=77")
			require.Contains(t, events[0].Message, "output_tokens=3")
		})
	}
}

func TestOpenAIEncryptedRetry_SchedulerUsesFinalError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	observer := &OpenAIGatewayService{rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true")}
	account := openAIStreamEncryptedRecoveryAccount()
	scheduler, ok := observer.getOpenAIAccountScheduler(context.Background()).(*defaultOpenAIAccountScheduler)
	require.True(t, ok)
	for _, kind := range []string{"agent", "http", "task", "rate_limit"} {
		second := openAIAgentEncryptedFailure()
		if kind == "task" {
			second = openAIAgentEncryptedHTTP400Response(`{"error":{"code":"codex_unsupported_capability","message":"input[0]: agent_task_unavailable","param":"input[0]"}}`)
		}
		if kind == "http" {
			second = openAIAgentEncryptedHTTP400Response(`{"error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded."}}`)
		}
		if kind == "rate_limit" {
			second = openAIAgentEncryptedHTTP400Response(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit exceeded."}}`)
			second.StatusCode = http.StatusTooManyRequests
		}
		svc, up := openAIStreamEncryptedRecoveryService(openAIAgentEncryptedFailure(), second)
		c, _ := openAIStreamEncryptedRecoveryContext()
		_, err := svc.Forward(context.Background(), c, account, openAIAgentEncryptedTestBody(kind))
		require.Error(t, err)
		require.Len(t, up.bodies, 2)
		observer.ReportOpenAIAccountScheduleResult(account, "gpt-5", false, nil, err)
		_, rate, _, _ := scheduler.shouldEscapeStickyAccount(account.ID, observer.openAIStickyEscapeConfig())
		if kind == "rate_limit" {
			require.Positive(t, rate)
		} else {
			require.Zero(t, rate)
		}
	}
}

func TestOpenAIEncryptedRetry_OAuthNonStreamingFailedEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const failed = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"id":"resp_old","model":"gpt-5","status":"failed","usage":{"input_tokens":33,"output_tokens":1},"error":{"code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded."}}}` + "\n\n"
	svc, up := openAIStreamEncryptedRecoveryService(openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), failed), openAIAgentEncryptedSuccess())
	account := openAIStreamEncryptedRecoveryAccount()
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "test", "chatgpt_account_id": "acct-7708"}
	body := []byte(`{"model":"gpt-5","stream":false,"input":[{"type":"agent_message","author":"/root","recipient":"/root/w","content":[{"type":"encrypted_content","encrypted_content":"opaque"}]},{"role":"user","content":"continue"}]}`)
	c, rec := openAIStreamEncryptedRecoveryContext()
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.Len(t, up.bodies, 2)
	require.True(t, gjson.GetBytes(up.lastBody, "stream").Bool())
	require.Contains(t, string(up.lastBody), openAIAgentEncryptedContentPlaceholder)
	require.Equal(t, 10, result.Usage.InputTokens)
	require.Equal(t, "resp_7708", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), "resp_old")
	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	require.Contains(t, events[0].Message, "input_tokens=33 output_tokens=1")
}

func TestOpenAIEncryptedRetry_ExhaustedRecoveryKeepsFailoverRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []string{"true", "false"} {
		failed := "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded."}}}` + "\n\n"
		svc, up := openAIStreamEncryptedRecoveryService(openAIStreamEncryptedRecoveryResponse(failed), openAIStreamEncryptedRecoveryResponse(failed))
		body := strings.Replace(string(openAIAgentEncryptedTestBody("exhausted")), `"stream":true`, `"stream":`+stream, 1)
		c, rec := openAIStreamEncryptedRecoveryContext()
		_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), []byte(body))
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.True(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.ShouldReportAccountScheduleFailure())
		require.Len(t, up.bodies, 2)
		require.Empty(t, rec.Body.String())
	}
}
