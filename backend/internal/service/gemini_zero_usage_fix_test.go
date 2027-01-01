//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newGeminiZeroUsageService(headers http.Header, body string) *GeminiMessagesCompatService {
	if headers == nil {
		headers = http.Header{}
	}
	if headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "text/event-stream; charset=utf-8")
	}
	if headers.Get("X-Request-Id") == "" {
		headers.Set("X-Request-Id", "upstream-req-zero-fix")
	}
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     headers,
			Body:       io.NopCloser(strings.NewReader(body)),
		},
	}
	cfg := &config.Config{}
	return &GeminiMessagesCompatService{
		httpUpstream:         httpStub,
		cfg:                  cfg,
		rateLimitService:     NewRateLimitService(&errorPolicyRepoStub{}, nil, cfg, nil, nil),
		responseHeaderFilter: compileResponseHeaderFilter(cfg),
	}
}

func TestGatewayServiceRecordUsage_SkipsWhenSkipUsageRecordTrue(t *testing.T) {
	svc := &GatewayService{}
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{SkipUsageRecord: true},
	})
	require.NoError(t, err)
}

func TestGeminiForwardNative_ExplicitLocalToolDrainSkipsUsageAndPreservesHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("streaming", func(t *testing.T) {
		body := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"main.go"}}}]},"finishReason":"STOP"}]}` + "\n\n"
		headers := http.Header{
			"Content-Type":              []string{"text/event-stream; charset=utf-8"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, body)
		c, rec := newGeminiNativeTestContext(t)

		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-carbon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, body, rec.Body.String())
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("non-streaming", func(t *testing.T) {
		body := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"main.go"}}}]},"finishReason":"STOP"}]}`
		headers := http.Header{
			"Content-Type":              []string{"application/json"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, body)
		c, rec := newGeminiNativeTestContext(t)

		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-carbon", "generateContent", false, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, body, rec.Body.String())
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})
}

func TestGeminiForwardNative_ExplicitLocalToolDrainWithNonZeroUsageNeverSkips(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name  string
		model string
		body  string
	}{
		{
			name:  "input tokens",
			model: "gemini-4-carbon",
			body:  `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":120}}` + "\n\n",
		},
		{
			name:  "output tokens",
			model: "gemini-4-carbon",
			body:  `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":15}}` + "\n\n",
		},
		{
			name:  "cache read tokens only",
			model: "gemini-4-carbon",
			body:  `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"cachedContentTokenCount":8000}}` + "\n\n",
		},
		{
			name:  "thoughts tokens only",
			model: "gemini-4-carbon",
			body:  `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"thoughtsTokenCount":42}}` + "\n\n",
		},
		{
			name:  "image generation model",
			model: "gemini-3-pro-image",
			body:  `data: {"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}]},"finishReason":"STOP"}]}` + "\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{
				"Content-Type":              []string{"text/event-stream"},
				"X-Vm2api-Local-Tool-Drain": []string{"1"},
			}
			svc := newGeminiZeroUsageService(headers, tc.body)
			c, _ := newGeminiNativeTestContext(t)

			result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
				tc.model, "streamGenerateContent", true, geminiSignalTestRequest())
			require.NoError(t, err)
			require.NotNil(t, result)
			require.False(t, result.SkipUsageRecord, "billable output must never skip usage recording")
		})
	}
}

func TestGeminiForwardNative_HeaderlessLocalToolDrainFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	toolOnlySSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"
	toolAndTextSSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"checking"},{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"
	toolAndThoughtSSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"thinking","thought":true},{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"
	toolWithTokensSSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":10}}` + "\n\n"

	userToolResultReq := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"inspect repo"}]},
		{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"a.go"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}
	]}`)

	// agy (google-genai-sdk) places functionResponse in an independent role:"model" entry.
	agyModelToolResultReq := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"inspect repo"}]},
		{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"a.go"}}}]},
		{"role":"model","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}
	]}`)

	// Mixed functionCall + functionResponse inside role:"model" is still a model turn boundary, not trailing tool results.
	mixedModelTurnReq := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"inspect repo"}]},
		{"role":"model","parts":[{"functionCall":{"name":"a","args":{}}},{"functionResponse":{"name":"b","response":{"result":"ok"}}}]}
	]}`)

	cases := []struct {
		name     string
		reqBody  []byte
		respBody string
		wantSkip bool
	}{
		{
			name:     "user role trailing functionResponse + tool-only 0/0 skips",
			reqBody:  userToolResultReq,
			respBody: toolOnlySSE,
			wantSkip: true,
		},
		{
			name:     "agy model role functionResponse-only + tool-only 0/0 skips",
			reqBody:  agyModelToolResultReq,
			respBody: toolOnlySSE,
			wantSkip: true,
		},
		{
			name:     "mixed functionCall+functionResponse model turn does not skip",
			reqBody:  mixedModelTurnReq,
			respBody: toolOnlySSE,
			wantSkip: false,
		},
		{
			name:     "no trailing functionResponse does not skip",
			reqBody:  geminiSignalTestRequest(),
			respBody: toolOnlySSE,
			wantSkip: false,
		},
		{
			name:     "response with visible text alongside functionCall does not skip",
			reqBody:  userToolResultReq,
			respBody: toolAndTextSSE,
			wantSkip: false,
		},
		{
			name:     "response with thought text alongside functionCall does not skip",
			reqBody:  userToolResultReq,
			respBody: toolAndThoughtSSE,
			wantSkip: false,
		},
		{
			name:     "non-zero usage never skips",
			reqBody:  userToolResultReq,
			respBody: toolWithTokensSSE,
			wantSkip: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, tc.respBody)
			c, _ := newGeminiNativeTestContext(t)
			result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
				"gemini-4-carbon", "streamGenerateContent", true, tc.reqBody)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.wantSkip, result.SkipUsageRecord)
		})
	}
}

func TestGeminiForwardAsChatCompletions_LocalToolDrainSkipsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ccToolResultStreamReq := []byte(`{
		"model": "gemini-4-neon",
		"stream": true,
		"messages": [
			{"role": "user", "content": "check files"},
			{"role": "assistant", "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"a.go\"}"}}]},
			{"role": "tool", "tool_call_id": "call_1", "content": "package main"}
		],
		"tools": [
			{"type": "function", "function": {"name": "read_file", "parameters": {"type": "object"}}},
			{"type": "function", "function": {"name": "list_dir", "parameters": {"type": "object"}}}
		]
	}`)
	toolOnlySSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"

	t.Run("streaming explicit header preserves header and skips usage", func(t *testing.T) {
		headers := http.Header{
			"Content-Type":              []string{"text/event-stream"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, toolOnlySSE)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(ccToolResultStreamReq))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), ccToolResultStreamReq)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.Contains(t, rec.Body.String(), `"list_dir"`)
		require.Contains(t, rec.Body.String(), "data: [DONE]")
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("streaming headerless fallback skips usage when trailing role=tool", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, toolOnlySSE)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(ccToolResultStreamReq))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), ccToolResultStreamReq)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("non-streaming explicit header skips usage and keeps json content-type", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		respBody := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}`
		headers := http.Header{
			"Content-Type":              []string{"application/json"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, respBody)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		require.True(t, result.SkipUsageRecord)
	})

	t.Run("non-zero usage with drain header never skips", func(t *testing.T) {
		headers := http.Header{
			"Content-Type":              []string{"text/event-stream"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		billedSSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20}}` + "\n\n"
		svc := newGeminiZeroUsageService(headers, billedSSE)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(ccToolResultStreamReq))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), ccToolResultStreamReq)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.False(t, result.SkipUsageRecord)
		require.Equal(t, 100, result.Usage.InputTokens)
		require.Equal(t, 20, result.Usage.OutputTokens)
	})
}

func TestGeminiForward_AnthropicMessagesCompat_LocalToolDrainSkipsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	claudeToolResultReq := []byte(`{
		"model": "gemini-4-carbon",
		"max_tokens": 1024,
		"stream": true,
		"messages": [
			{"role": "user", "content": "check files"},
			{"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_1", "name": "read_file", "input": {"path": "a.go"}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "package main"}]}
		]
	}`)
	toolOnlySSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"

	t.Run("streaming explicit header preserves header and skips usage", func(t *testing.T) {
		headers := http.Header{
			"Content-Type":              []string{"text/event-stream"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, toolOnlySSE)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(claudeToolResultReq))

		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), claudeToolResultReq)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.Contains(t, rec.Body.String(), `"type":"tool_use"`)
		require.Contains(t, rec.Body.String(), `"name":"list_dir"`)
		require.Contains(t, rec.Body.String(), `"type":"message_stop"`)
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("streaming headerless fallback skips usage when trailing tool_result", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, toolOnlySSE)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(claudeToolResultReq))

		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), claudeToolResultReq)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.SkipUsageRecord)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("non-streaming explicit header skips usage", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-carbon","max_tokens":1024,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		respBody := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}`
		headers := http.Header{
			"Content-Type":              []string{"application/json"},
			"X-Vm2api-Local-Tool-Drain": []string{"1"},
		}
		svc := newGeminiZeroUsageService(headers, respBody)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(req))

		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.True(t, result.SkipUsageRecord)
	})
}

func TestGeminiKeepaliveAndInStreamError_AllEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)

	keepaliveFrame := `data: {"candidates":[{"content":{"role":"model","parts":[]},"index":0}]}` + "\n\n"
	apiErrFrame := `data: {"type":"error","error":{"type":"api_error","message":"Upstream stream ended without verified completion"}}` + "\n\n"
	realContentFrame := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3}}` + "\n\n"

	t.Run("native stream keepalive only marks EMPTY_STREAM and skips 0/0 usage", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame)
		c, rec := newGeminiNativeTestContext(t)

		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-neon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, keepaliveFrame, rec.Body.String(), "keepalive frame still passed through to client")
		require.Nil(t, result.FirstTokenMs, "keepalive chunk must not count as firstTokenMs")
		require.True(t, result.SkipUsageRecord)

		streamErrs := GetOpsStreamErrors(c)
		require.Len(t, streamErrs, 1)
		require.Equal(t, geminiSignalEmptyStreamReason, streamErrs[0].Code)
		require.True(t, streamErrs[0].CountTowardsSLA)
	})

	t.Run("native stream keepalive then api_error envelope marks ops error and skips 0/0 usage", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame+apiErrFrame)
		c, rec := newGeminiNativeTestContext(t)

		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-neon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, keepaliveFrame+apiErrFrame, rec.Body.String())
		require.Nil(t, result.FirstTokenMs)
		require.True(t, result.SkipUsageRecord)

		streamErrs := GetOpsStreamErrors(c)
		require.Len(t, streamErrs, 1)
		require.Equal(t, "API_ERROR", streamErrs[0].Code)
		require.Equal(t, http.StatusBadGateway, streamErrs[0].IntendedStatus)
		require.True(t, streamErrs[0].CountTowardsSLA)
		require.Contains(t, streamErrs[0].Message, "Upstream stream ended without verified completion")
	})

	t.Run("native stream keepalive then real content bills normally", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame+realContentFrame)
		c, rec := newGeminiNativeTestContext(t)

		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-neon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, keepaliveFrame+realContentFrame, rec.Body.String())
		require.NotNil(t, result.FirstTokenMs)
		require.False(t, result.SkipUsageRecord)
		require.Equal(t, 12, result.Usage.InputTokens)
		require.Equal(t, 3, result.Usage.OutputTokens)
		require.Empty(t, GetOpsStreamErrors(c))
	})

	t.Run("chat completions stream keepalive then EOF emits SSE error instead of DONE and skips 0/0 usage", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Nil(t, result.FirstTokenMs)
		require.True(t, result.SkipUsageRecord)

		out := rec.Body.String()
		require.Contains(t, out, ":\n\n")
		require.Contains(t, out, `"EMPTY_STREAM"`)
		require.NotContains(t, out, "data: [DONE]")
		require.NotContains(t, out, `"finish_reason":"stop"`)

		streamErrs := GetOpsStreamErrors(c)
		require.Len(t, streamErrs, 1)
		require.Equal(t, geminiSignalEmptyStreamReason, streamErrs[0].Code)
		require.True(t, streamErrs[0].CountTowardsSLA)
	})

	t.Run("chat completions stream keepalive then api_error emits SSE error and skips 0/0 usage", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame+apiErrFrame)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Nil(t, result.FirstTokenMs)
		require.True(t, result.SkipUsageRecord)

		out := rec.Body.String()
		require.Contains(t, out, `"error"`)
		require.Contains(t, out, "Upstream stream ended without verified completion")
		require.NotContains(t, out, "data: [DONE]")

		streamErrs := GetOpsStreamErrors(c)
		require.Len(t, streamErrs, 1)
		require.Equal(t, "API_ERROR", streamErrs[0].Code)
		require.True(t, streamErrs[0].CountTowardsSLA)
	})

	t.Run("chat completions stream partial tokens before in-stream error still bills tokens", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		partialChunk := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10}}` + "\n\n"
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, partialChunk+apiErrFrame)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.False(t, result.SkipUsageRecord, "partial billable tokens must still be recorded")
		require.Equal(t, 100, result.Usage.InputTokens)
		require.Equal(t, 10, result.Usage.OutputTokens)
		require.NotContains(t, rec.Body.String(), "data: [DONE]")
		require.Len(t, GetOpsStreamErrors(c), 1)
	})

	t.Run("anthropic messages stream keepalive then api_error emits error event and skips 0/0 usage", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, keepaliveFrame+apiErrFrame)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(req))

		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Nil(t, result.FirstTokenMs)
		require.True(t, result.SkipUsageRecord)

		out := rec.Body.String()
		require.Contains(t, out, ":\n\n")
		require.Contains(t, out, "event: error")
		require.NotContains(t, out, "event: message_stop")

		streamErrs := GetOpsStreamErrors(c)
		require.Len(t, streamErrs, 1)
		require.Equal(t, "API_ERROR", streamErrs[0].Code)
		require.True(t, streamErrs[0].CountTowardsSLA)
	})

	t.Run("chat completions non-stream HTTP 200 error envelope returns error instead of fake 200", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		errBody := `{"error":{"code":503,"message":"agy ACP process exited","status":"UNAVAILABLE"}}`
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"application/json"}}, errBody)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)

		var respMap map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &respMap))
		require.Contains(t, respMap, "error")
		require.Len(t, GetOpsStreamErrors(c), 1)
	})

	t.Run("anthropic messages non-stream empty body returns 502 instead of fake 200", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","max_tokens":128,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"application/json"}}, `{}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(req))

		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), req)
		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Len(t, GetOpsStreamErrors(c), 1)
		require.Equal(t, geminiSignalEmptyResponseReason, GetOpsStreamErrors(c)[0].Code)
	})
}

func TestGeminiTrailingZeroUsageNeverOverwritesObservedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sseBody := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":40,"cachedContentTokenCount":200,"thoughtsTokenCount":10}}` + "\n\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":" world"}]},"finishReason":"STOP"}],"usageMetadata":{}}` + "\n\n"

	t.Run("native stream", func(t *testing.T) {
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, sseBody)
		c, _ := newGeminiNativeTestContext(t)
		result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
			"gemini-4-carbon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.NoError(t, err)
		require.Equal(t, 300, result.Usage.InputTokens)
		require.Equal(t, 200, result.Usage.CacheReadInputTokens)
		require.Equal(t, 50, result.Usage.OutputTokens)
		require.False(t, result.SkipUsageRecord)
	})

	t.Run("chat completions stream", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, sseBody)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req))
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.Equal(t, 300, result.Usage.InputTokens)
		require.Equal(t, 200, result.Usage.CacheReadInputTokens)
		require.Equal(t, 50, result.Usage.OutputTokens)
		require.False(t, result.SkipUsageRecord)
	})

	t.Run("anthropic messages stream", func(t *testing.T) {
		req := []byte(`{"model":"gemini-4-neon","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"text/event-stream"}}, sseBody)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(req))
		result, err := svc.Forward(context.Background(), c, geminiSignalTestAccount(), req)
		require.NoError(t, err)
		require.Equal(t, 300, result.Usage.InputTokens)
		require.Equal(t, 200, result.Usage.CacheReadInputTokens)
		require.Equal(t, 50, result.Usage.OutputTokens)
		require.False(t, result.SkipUsageRecord)
	})

	t.Run("collectGeminiSSEObserved", func(t *testing.T) {
		_, usage, stats, err := collectGeminiSSEObserved(strings.NewReader(sseBody), false, nil)
		require.NoError(t, err)
		require.Equal(t, 2, stats.dataEvents)
		require.Equal(t, 300, usage.InputTokens)
		require.Equal(t, 200, usage.CacheReadInputTokens)
		require.Equal(t, 50, usage.OutputTokens)
	})
}

func TestGeminiForwardNative_CountTokensSetsSkipUsageRecord(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newGeminiZeroUsageService(http.Header{"Content-Type": []string{"application/json"}}, `{"totalTokens":42}`)
	c, rec := newGeminiNativeTestContext(t)

	result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(),
		"gemini-4-carbon", "countTokens", false, geminiSignalTestRequest())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `{"totalTokens":42}`, rec.Body.String())
	require.True(t, result.SkipUsageRecord)
	require.Empty(t, GetOpsStreamErrors(c))
}
