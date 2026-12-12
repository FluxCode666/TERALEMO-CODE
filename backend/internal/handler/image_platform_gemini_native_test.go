//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const nativeImageHandlerResponse = `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"aW1hZ2U="}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":321,"candidatesTokenCount":1290}}`

type nativeImageAccountRepo struct {
	openAIImagesFailoverAccountRepo
}

func (r nativeImageAccountRepo) ListSchedulableByGroupID(_ context.Context, _ int64) ([]service.Account, error) {
	return r.accounts, nil
}

type nativeImageHandlerHTTP struct {
	service.HTTPUpstream
	mu     sync.Mutex
	ids    []int64
	paths  []string
	status map[int64]int
}

func (u *nativeImageHandlerHTTP) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ids = append(u.ids, id)
	u.paths = append(u.paths, req.URL.Path)
	status, body := http.StatusOK, nativeImageHandlerResponse
	if code := u.status[id]; code != 0 {
		status, body = code, `{"error":{"code":429,"message":"quota secret-key","status":"RESOURCE_EXHAUSTED"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type nativeImageUsageRepo struct {
	service.UsageLogRepository
	mu   sync.Mutex
	logs []*service.UsageLog
}

func (u *nativeImageUsageRepo) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.logs = append(u.logs, log)
	return true, nil
}

func newNativeImageRouter(t *testing.T, accounts []service.Account, upstream *nativeImageHandlerHTTP, usage *nativeImageUsageRepo) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	gid, price := int64(17), .2
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(nativeImageAccountRepo{openAIImagesFailoverAccountRepo{accounts: accounts}}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 3
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 9, UserID: 7, GroupID: &gid, User: &service.User{ID: 7},
			Group: &service.Group{ID: gid, Platform: service.PlatformImage, AllowImageGeneration: true, RateMultiplier: 1, ImagePrice1K: &price}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 7})
		c.Next()
	})
	router.POST("/v1beta/models/*modelAction", h.ImagePlatformGeminiNative)
	router.GET("/v1beta/models", h.ImagePlatformGeminiModels)
	router.GET("/v1beta/models/:model", h.ImagePlatformGeminiModel)
	return router
}

func nativeImageHandlerAccount(id int64, protocol string, priority int) service.Account {
	return service.Account{ID: id, Platform: service.PlatformImage, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "secret-key", "image_protocol": protocol}}
}

func postNativeImage(router *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestImagePlatformGeminiNativeSchedulesGeminiAccountsAndBills(t *testing.T) {
	upstream := &nativeImageHandlerHTTP{status: map[int64]int{2: http.StatusTooManyRequests}}
	usage := &nativeImageUsageRepo{}
	// The OpenAI-protocol account has the best priority but cannot serve native requests.
	router := newNativeImageRouter(t, []service.Account{
		nativeImageHandlerAccount(1, "openai", 0),
		nativeImageHandlerAccount(2, "gemini", 1),
		nativeImageHandlerAccount(3, "gemini", 2),
	}, upstream, usage)

	rec := postNativeImage(router, "/v1beta/models/gemini-2.5-flash-image:generateContent", `{"contents":[{"role":"user","parts":[{"text":"draw"}]}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "aW1hZ2U=", gjson.Get(rec.Body.String(), "candidates.0.content.parts.0.inlineData.data").String())
	upstream.mu.Lock()
	require.NotContains(t, upstream.ids, int64(1))
	require.Equal(t, int64(3), upstream.ids[len(upstream.ids)-1])
	require.Equal(t, "/v1beta/models/gemini-2.5-flash-image:generateContent", upstream.paths[0])
	upstream.mu.Unlock()

	require.Eventually(t, func() bool {
		usage.mu.Lock()
		defer usage.mu.Unlock()
		return len(usage.logs) == 1
	}, 3*time.Second, 10*time.Millisecond)
	usage.mu.Lock()
	defer usage.mu.Unlock()
	log := usage.logs[0]
	require.Equal(t, int64(3), log.AccountID)
	require.Equal(t, 1, log.ImageCount)
	require.Equal(t, 321, log.InputTokens)
	require.InDelta(t, .2, log.ActualCost, 1e-9) // no token price known in this test: images only
	require.NotNil(t, log.InboundEndpoint)
	require.Contains(t, *log.InboundEndpoint, "/v1beta/models")
}

func TestImagePlatformGeminiNativeGoogleErrors(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		accounts         []service.Account
		status           int
		googleStatus     string
	}{
		{"unsupported_tier", "/v1beta/models/gemini-2.5-flash-image:generateContent",
			`{"contents":[{"parts":[{"text":"draw"}]}],"generationConfig":{"imageConfig":{"imageSize":"4K"}}}`,
			[]service.Account{nativeImageHandlerAccount(2, "gemini", 0)}, http.StatusBadRequest, "INVALID_ARGUMENT"},
		{"cached_content", "/v1beta/models/gemini-2.5-flash-image:generateContent",
			`{"cachedContent":"cachedContents/x","contents":[{"parts":[{"text":"draw"}]}]}`,
			[]service.Account{nativeImageHandlerAccount(2, "gemini", 0)}, http.StatusBadRequest, "INVALID_ARGUMENT"},
		{"count_tokens", "/v1beta/models/gemini-2.5-flash-image:countTokens", `{"contents":[]}`,
			[]service.Account{nativeImageHandlerAccount(2, "gemini", 0)}, http.StatusNotFound, "NOT_FOUND"},
		{"no_gemini_account", "/v1beta/models/gemini-2.5-flash-image:generateContent", `{"contents":[{"parts":[{"text":"draw"}]}]}`,
			[]service.Account{nativeImageHandlerAccount(1, "openai", 0)}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &nativeImageHandlerHTTP{}
			router := newNativeImageRouter(t, tc.accounts, upstream, &nativeImageUsageRepo{})
			rec := postNativeImage(router, tc.path, tc.body)
			if tc.status != 0 {
				require.Equal(t, tc.status, rec.Code, rec.Body.String())
				require.Equal(t, tc.googleStatus, gjson.Get(rec.Body.String(), "error.status").String(), rec.Body.String())
			} else {
				require.GreaterOrEqual(t, rec.Code, 400)
				require.True(t, gjson.Get(rec.Body.String(), "error.status").Exists(), rec.Body.String())
			}
			require.False(t, gjson.Get(rec.Body.String(), "error.type").Exists(), "Google errors have no OpenAI type field")
			require.Empty(t, upstream.ids)
		})
	}
}

func TestImagePlatformGeminiNativeStreamAndModels(t *testing.T) {
	accounts := []service.Account{nativeImageHandlerAccount(2, "gemini", 0), nativeImageHandlerAccount(1, "openai", 0)}
	accounts[0].Credentials["model_mapping"] = map[string]any{"nano-banana": "gemini-2.5-flash-image", "my-imagen": "imagen-4.0-generate-001"}
	router := newNativeImageRouter(t, accounts, &nativeImageHandlerHTTP{}, &nativeImageUsageRepo{})

	rec := postNativeImage(router, "/v1beta/models/nano-banana:streamGenerateContent?alt=sse", `{"contents":[{"parts":[{"text":"draw"}]}]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	require.True(t, strings.HasPrefix(rec.Body.String(), "data: {"))

	list := httptest.NewRecorder()
	router.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1beta/models", nil))
	require.Equal(t, http.StatusOK, list.Code)
	names := map[string]string{}
	for _, model := range gjson.Get(list.Body.String(), "models").Array() {
		names[model.Get("name").String()] = model.Get("supportedGenerationMethods").Raw
	}
	require.Equal(t, `["generateContent","streamGenerateContent"]`, names["models/nano-banana"])
	require.Equal(t, `["predict"]`, names["models/my-imagen"])
	require.NotContains(t, names, "models/gpt-image-2")

	one := httptest.NewRecorder()
	router.ServeHTTP(one, httptest.NewRequest(http.MethodGet, "/v1beta/models/nano-banana", nil))
	require.Equal(t, http.StatusOK, one.Code)
	require.Equal(t, "models/nano-banana", gjson.Get(one.Body.String(), "name").String())
	missing := httptest.NewRecorder()
	router.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/v1beta/models/gpt-image-2", nil))
	require.Equal(t, http.StatusNotFound, missing.Code)
	require.Equal(t, "NOT_FOUND", gjson.Get(missing.Body.String(), "error.status").String())
}
