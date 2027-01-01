//go:build unit

package handler

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiAcceptanceHTTPUpstream struct {
	client *http.Client
}

func (u *geminiAcceptanceHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

func (u *geminiAcceptanceHTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.client.Do(req)
}

type geminiAcceptanceHarness struct {
	handler     *GatewayHandler
	usageRepo   *openAIWSUsageHandlerUsageLogRepoStub
	billingRepo *compatStreamUsageBillingRepo
	apiKey      *service.APIKey
}

func newGeminiAcceptanceHarness(t *testing.T, upstreamURL string) *geminiAcceptanceHarness {
	t.Helper()
	cfg := &config.Config{
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{
				Enabled:           false,
				AllowInsecureHTTP: true,
			},
		},
	}
	groupID := int64(9400)
	group := &service.Group{
		ID:             groupID,
		Hydrated:       true,
		Platform:       service.PlatformGemini,
		Status:         service.StatusActive,
		RateMultiplier: 1,
	}
	account := &service.Account{
		ID:          264,
		Name:        "hk-g-coding",
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Credentials: map[string]any{
			"api_key":  "vm2api-test-key",
			"base_url": upstreamURL,
		},
		AccountGroups: []service.AccountGroup{{AccountID: 264, GroupID: groupID}},
	}
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 16)}
	billingRepo := &compatStreamUsageBillingRepo{}
	billingCache := service.NewBillingCacheService(newHandlerInflightCache(100), nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	httpUpstream := &geminiAcceptanceHTTPUpstream{client: &http.Client{}}
	gw := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, usageRepo, billingRepo, nil, nil, nil, nil, cfg,
		snapshot, nil, service.NewBillingService(cfg, nil), nil, nil, nil, httpUpstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	geminiCompat := service.NewGeminiMessagesCompatService(
		nil, &fakeGroupRepo{group: group}, nil, snapshot, nil, nil, httpUpstream, nil, cfg,
	)
	h := &GatewayHandler{
		gatewayService:      gw,
		geminiCompatService: geminiCompat,
		billingCacheService: billingCache,
		cfg:                 cfg,
		maxAccountSwitches:  1,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatNone, 0),
	}
	apiKey := &service.APIKey{
		ID:      9402,
		UserID:  9403,
		GroupID: &groupID,
		Group:   group,
		User:    &service.User{ID: 9403, Balance: 100},
	}
	return &geminiAcceptanceHarness{
		handler:     h,
		usageRepo:   usageRepo,
		billingRepo: billingRepo,
		apiKey:      apiKey,
	}
}

func (h *geminiAcceptanceHarness) newContext(method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 4})
	return c, rec
}

func (h *geminiAcceptanceHarness) billingCount() int {
	h.billingRepo.mu.Lock()
	defer h.billingRepo.mu.Unlock()
	return len(h.billingRepo.commands)
}

func (h *geminiAcceptanceHarness) lastBillingCommand() *service.UsageBillingCommand {
	h.billingRepo.mu.Lock()
	defer h.billingRepo.mu.Unlock()
	if len(h.billingRepo.commands) == 0 {
		return nil
	}
	return h.billingRepo.commands[len(h.billingRepo.commands)-1]
}

// TestAcceptance_GeminiV1Beta_MultiTurnAgyToolContinuationAndCountTokens
// 模拟真实 vm2api HTTP 上游，端到端验证 /v1beta/models 的多轮 agy 工具调用：
// 1) 父回合正常记账与落库；
// 2) 带 x-vm2api-local-tool-drain: 1 的 0/0 drain 透传头且不写 usage_logs/不计费；
// 3) 去头中转（agy role:"model" functionResponse 形态）0/0 drain 不写 usage_logs/不计费；
// 4) countTokens 不写 usage_logs/不计费；
// 5) 负向守卫：即使携带 drain 头，只要有非零 token 仍必须正常记账落库。
func TestAcceptance_GeminiV1Beta_MultiTurnAgyToolContinuationAndCountTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var mu sync.Mutex
	var nextStatus int
	var nextHeaders http.Header
	var nextBody string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		status := nextStatus
		headers := nextHeaders.Clone()
		body := nextBody
		mu.Unlock()
		for k, vals := range headers {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer srv.Close()

	setUpstream := func(status int, headers http.Header, body string) {
		mu.Lock()
		defer mu.Unlock()
		nextStatus = status
		nextHeaders = headers
		nextBody = body
	}

	h := newGeminiAcceptanceHarness(t, srv.URL)

	invokeV1Beta := func(modelAction, reqBody string) (*gin.Context, *httptest.ResponseRecorder) {
		c, rec := h.newContext(http.MethodPost, "/v1beta/models/"+modelAction, reqBody)
		c.Params = gin.Params{{Key: "modelAction", Value: "/" + modelAction}}
		h.handler.GeminiV1BetaModels(c)
		return c, rec
	}

	// Step 1: Parent model turn with real token usage -> MUST record 1 usage_log & 1 billing command.
	setUpstream(http.StatusOK, http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
		`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"a.go"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":35000,"cachedContentTokenCount":32000,"candidatesTokenCount":200,"thoughtsTokenCount":800,"totalTokenCount":36000}}`+"\n\n",
	)
	c1, rec1 := invokeV1Beta("gemini-4-carbon:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"text":"inspect repo"}]}]}`)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Empty(t, service.GetOpsStreamErrors(c1))
	require.Equal(t, 1, len(h.usageRepo.created))
	require.Equal(t, 1, h.billingCount())
	cmd1 := h.lastBillingCommand()
	require.NotNil(t, cmd1)
	require.Equal(t, 3000, cmd1.InputTokens)
	require.Equal(t, 32000, cmd1.CacheReadTokens)
	require.Equal(t, 1000, cmd1.OutputTokens)

	// Step 2: vm2api local tool drain with explicit header -> HTTP 200, header preserved, 0 new usage_logs/billing.
	drainSSE := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"
	setUpstream(http.StatusOK, http.Header{
		"Content-Type":              []string{"text/event-stream; charset=utf-8"},
		"X-Vm2api-Local-Tool-Drain": []string{"1"},
	}, drainSSE)
	c2, rec2 := invokeV1Beta("gemini-4-carbon:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"text":"inspect repo"}]},{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"a.go"}}}]},{"role":"model","parts":[{"functionResponse":{"name":"read_file","response":{"result":"ok"}}}]}]}`)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, "1", rec2.Header().Get("X-Vm2api-Local-Tool-Drain"))
	require.Equal(t, drainSSE, rec2.Body.String())
	require.Empty(t, service.GetOpsStreamErrors(c2))
	require.Equal(t, 1, len(h.usageRepo.created), "explicit tool drain must not create usage_log")
	require.Equal(t, 1, h.billingCount(), "explicit tool drain must not bill")

	// Step 3: Headerless local tool drain (agy role:"model" functionResponse-only) -> 0 new usage_logs/billing.
	setUpstream(http.StatusOK, http.Header{
		"Content-Type": []string{"text/event-stream; charset=utf-8"},
	}, drainSSE)
	c3, rec3 := invokeV1Beta("gemini-4-carbon:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"text":"inspect repo"}]},{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},{"role":"model","parts":[{"functionResponse":{"name":"list_dir","response":{"result":"ok"}}}]}]}`)
	require.Equal(t, http.StatusOK, rec3.Code)
	require.Equal(t, drainSSE, rec3.Body.String())
	require.Empty(t, service.GetOpsStreamErrors(c3))
	require.Equal(t, 1, len(h.usageRepo.created), "headerless agy tool drain must not create usage_log")
	require.Equal(t, 1, h.billingCount(), "headerless agy tool drain must not bill")

	// Step 4: countTokens -> HTTP 200, 0 new usage_logs/billing.
	setUpstream(http.StatusOK, http.Header{"Content-Type": []string{"application/json"}}, `{"totalTokens":1234}`)
	c4, rec4 := invokeV1Beta("gemini-4-carbon:countTokens",
		`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	require.Equal(t, http.StatusOK, rec4.Code)
	require.JSONEq(t, `{"totalTokens":1234}`, rec4.Body.String())
	require.Empty(t, service.GetOpsStreamErrors(c4))
	require.Equal(t, 1, len(h.usageRepo.created), "countTokens must not create usage_log")
	require.Equal(t, 1, h.billingCount(), "countTokens must not bill")

	// Step 5: Negative guard — explicit drain header WITH non-zero tokens MUST still record & bill.
	setUpstream(http.StatusOK, http.Header{
		"Content-Type":              []string{"text/event-stream; charset=utf-8"},
		"X-Vm2api-Local-Tool-Drain": []string{"1"},
	}, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"final_tool","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":15}}`+"\n\n")
	c5, rec5 := invokeV1Beta("gemini-4-carbon:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.Equal(t, http.StatusOK, rec5.Code)
	require.Empty(t, service.GetOpsStreamErrors(c5))
	require.Equal(t, 2, len(h.usageRepo.created), "non-zero usage must never be skipped")
	require.Equal(t, 2, h.billingCount())
	cmd5 := h.lastBillingCommand()
	require.Equal(t, 100, cmd5.InputTokens)
	require.Equal(t, 15, cmd5.OutputTokens)
}

// TestAcceptance_GeminiChatCompletions_ProductionZeroUsageRepro
// 端到端复现 .70 线上 /v1/chat/completions（gemini-4-neon）的两类 0/0 场景，并验证完整账务与 ops 信号。
func TestAcceptance_GeminiChatCompletions_ProductionZeroUsageRepro(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const vm2apiKeepalive = `data: {"candidates":[{"content":{"role":"model","parts":[]},"index":0}]}` + "\n\n"

	runCC := func(t *testing.T, upstreamHeaders http.Header, upstreamChunks []string, reqBody string) (*gin.Context, *httptest.ResponseRecorder, *geminiAcceptanceHarness) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k, vals := range upstreamHeaders {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			for _, chunk := range upstreamChunks {
				_, _ = fmt.Fprint(w, chunk)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer srv.Close()

		h := newGeminiAcceptanceHarness(t, srv.URL)
		c, rec := h.newContext(http.MethodPost, "/v1/chat/completions", reqBody)
		h.handler.ChatCompletions(c)
		return c, rec, h
	}

	ccToolReq := `{
		"model": "gemini-4-neon",
		"stream": true,
		"messages": [
			{"role": "user", "content": "check repo"},
			{"role": "assistant", "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"a.go\"}"}}]},
			{"role": "tool", "tool_call_id": "call_1", "content": "ok"}
		]
	}`
	ccSimpleReq := `{"model":"gemini-4-neon","stream":true,"messages":[{"role":"user","content":"hello"}]}`

	t.Run("local tool drain with explicit header emits tool_calls and skips usage", func(t *testing.T) {
		c, rec, h := runCC(t,
			http.Header{
				"Content-Type":              []string{"text/event-stream; charset=utf-8"},
				"X-Vm2api-Local-Tool-Drain": []string{"1"},
			},
			[]string{`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}` + "\n\n"},
			ccToolReq,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.Contains(t, rec.Body.String(), `"list_dir"`)
		require.Contains(t, rec.Body.String(), "data: [DONE]")
		require.Empty(t, service.GetOpsStreamErrors(c))
		require.Empty(t, h.usageRepo.created)
		require.Zero(t, h.billingCount())
	})

	t.Run("exact .70 repro: 50s keepalive then 503 UNAVAILABLE ACP exit marks ops error and writes 0 usage", func(t *testing.T) {
		c, rec, h := runCC(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			[]string{
				vm2apiKeepalive,
				vm2apiKeepalive,
				`data: {"error":{"code":503,"message":"agy ACP process exited","status":"UNAVAILABLE"}}` + "\n\n",
			},
			ccSimpleReq,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		out := rec.Body.String()
		require.Contains(t, out, ":\n\n")
		require.Contains(t, out, `"agy ACP process exited"`)
		require.NotContains(t, out, "data: [DONE]")
		require.NotContains(t, out, `"finish_reason":"stop"`)

		opsErrs := service.GetOpsStreamErrors(c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, "UNAVAILABLE", opsErrs[0].Code)
		require.Equal(t, http.StatusServiceUnavailable, opsErrs[0].IntendedStatus)
		require.True(t, opsErrs[0].CountTowardsSLA)

		require.Empty(t, h.usageRepo.created, "keepalive + 503 in-stream failure must not write 0/0 usage_log")
		require.Zero(t, h.billingCount())
	})

	t.Run("keepalive then silent EOF marks EMPTY_STREAM and writes 0 usage", func(t *testing.T) {
		c, rec, h := runCC(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			[]string{vm2apiKeepalive},
			ccSimpleReq,
		)
		out := rec.Body.String()
		require.Contains(t, out, `"EMPTY_STREAM"`)
		require.NotContains(t, out, "data: [DONE]")

		opsErrs := service.GetOpsStreamErrors(c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, "EMPTY_STREAM", opsErrs[0].Code)
		require.True(t, opsErrs[0].CountTowardsSLA)
		require.Empty(t, h.usageRepo.created)
		require.Zero(t, h.billingCount())
	})

	t.Run("keepalive then real content with trailing empty usageMetadata bills observed tokens", func(t *testing.T) {
		c, rec, h := runCC(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			[]string{
				vm2apiKeepalive,
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hello world"}]}}],"usageMetadata":{"promptTokenCount":500,"cachedContentTokenCount":200,"candidatesTokenCount":25}}` + "\n\n",
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{}}` + "\n\n",
			},
			ccSimpleReq,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "hello world")
		require.Contains(t, rec.Body.String(), "data: [DONE]")
		require.Empty(t, service.GetOpsStreamErrors(c))
		require.Len(t, h.usageRepo.created, 1)
		require.Equal(t, 1, h.billingCount())
		cmd := h.lastBillingCommand()
		require.Equal(t, 300, cmd.InputTokens)
		require.Equal(t, 200, cmd.CacheReadTokens)
		require.Equal(t, 25, cmd.OutputTokens)
	})

	t.Run("partial billable tokens before in-stream api_error still bills and marks ops error", func(t *testing.T) {
		c, rec, h := runCC(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			[]string{
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":9}}` + "\n\n",
				"event: error\n" + `data: {"type":"error","error":{"type":"api_error","message":"Upstream stream ended without verified completion"}}` + "\n\n",
			},
			ccSimpleReq,
		)
		out := rec.Body.String()
		require.Contains(t, out, "partial")
		require.Contains(t, out, "Upstream stream ended without verified completion")
		require.NotContains(t, out, "data: [DONE]")

		opsErrs := service.GetOpsStreamErrors(c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, "API_ERROR", opsErrs[0].Code)
		require.True(t, opsErrs[0].CountTowardsSLA)

		require.Len(t, h.usageRepo.created, 1)
		require.Equal(t, 1, h.billingCount())
		cmd := h.lastBillingCommand()
		require.Equal(t, 120, cmd.InputTokens)
		require.Equal(t, 9, cmd.OutputTokens)
	})
}

// TestAcceptance_GeminiAnthropicMessages_LocalToolDrainAndKeepaliveError
// 端到端验证 /v1/messages（Gemini 分组）的本地工具 drain 跳过与保活后流内错误处理。
func TestAcceptance_GeminiAnthropicMessages_LocalToolDrainAndKeepaliveError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const vm2apiKeepalive = `data: {"candidates":[{"content":{"role":"model","parts":[]},"index":0}]}` + "\n\n"

	runMessages := func(t *testing.T, upstreamHeaders http.Header, upstreamBody, reqBody string) (*gin.Context, *httptest.ResponseRecorder, *geminiAcceptanceHarness) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k, vals := range upstreamHeaders {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, upstreamBody)
		}))
		defer srv.Close()

		h := newGeminiAcceptanceHarness(t, srv.URL)
		c, rec := h.newContext(http.MethodPost, "/v1/messages", reqBody)
		h.handler.Messages(c)
		return c, rec, h
	}

	reqBody := `{"model":"gemini-4-carbon","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

	t.Run("explicit drain skips usage and preserves header", func(t *testing.T) {
		c, rec, h := runMessages(t,
			http.Header{
				"Content-Type":              []string{"text/event-stream; charset=utf-8"},
				"X-Vm2api-Local-Tool-Drain": []string{"1"},
			},
			`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"dir":"."}}}]},"finishReason":"STOP"}]}`+"\n\n",
			reqBody,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "1", rec.Header().Get("X-Vm2api-Local-Tool-Drain"))
		require.Contains(t, rec.Body.String(), `"type":"tool_use"`)
		require.Contains(t, rec.Body.String(), `"type":"message_stop"`)
		require.Empty(t, service.GetOpsStreamErrors(c))
		require.Empty(t, h.usageRepo.created)
		require.Zero(t, h.billingCount())
	})

	t.Run("keepalive then vm2api stream_tasks api_error emits anthropic error event and skips 0/0 usage", func(t *testing.T) {
		c, rec, h := runMessages(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			vm2apiKeepalive+"event: error\n"+`data: {"type":"error","error":{"type":"api_error","message":"Upstream stream ended without verified completion"}}`+"\n\n",
			reqBody,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		out := rec.Body.String()
		require.Contains(t, out, ":\n\n")
		require.Contains(t, out, "event: error")
		require.NotContains(t, out, "event: message_stop")
		require.True(t, strings.Contains(out, "Upstream stream ended without verified completion"))

		opsErrs := service.GetOpsStreamErrors(c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, "API_ERROR", opsErrs[0].Code)
		require.True(t, opsErrs[0].CountTowardsSLA)

		require.Empty(t, h.usageRepo.created)
		require.Zero(t, h.billingCount())
	})

	t.Run("normal billed turn records usage once", func(t *testing.T) {
		c, rec, h := runMessages(t,
			http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":6}}`+"\n\n",
			reqBody,
		)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"text":"hello"`)
		require.Contains(t, rec.Body.String(), "event: message_stop")
		require.Empty(t, service.GetOpsStreamErrors(c))
		require.Len(t, h.usageRepo.created, 1)
		require.Equal(t, 1, h.billingCount())
		cmd := h.lastBillingCommand()
		require.Equal(t, 40, cmd.InputTokens)
		require.Equal(t, 6, cmd.OutputTokens)
	})
}
