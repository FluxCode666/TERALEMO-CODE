//go:build unit

package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// antigravityCLIRouteAPIKeyRepo 在 keyBillingRouteAPIKeyRepo 的基础上补上 UpdateLastUsed，
// 鉴权中间件认证成功后会异步刷新 last_used_at。
type antigravityCLIRouteAPIKeyRepo struct {
	service.APIKeyRepository
	apiKey *service.APIKey
}

func (r *antigravityCLIRouteAPIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*service.APIKey, error) {
	if r.apiKey == nil || key != r.apiKey.Key {
		return nil, service.ErrAPIKeyNotFound
	}
	clone := *r.apiKey
	return &clone, nil
}

func (r *antigravityCLIRouteAPIKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	return nil
}

// 真实 Key 鉴权链路上的 Gemini 原生入口（/v1beta 与 /antigravity/v1beta 使用 Google 格式的 Key 鉴权）。
func newAntigravityCLINativeRouteTestRouter(only bool) (*gin.Engine, string) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{
		ID: 42, Status: service.StatusActive, Hydrated: true,
		Platform: service.PlatformGemini, SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier: 1, AntigravityCLIOnly: only,
	}
	user := &service.User{ID: 7, Role: service.RoleUser, Status: service.StatusActive, Balance: 10}
	apiKey := &service.APIKey{
		ID: 100, UserID: user.ID, Key: "agy-route-test-key", Status: service.StatusActive,
		User: user, GroupID: &group.ID, Group: group,
	}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
	apiKeyService := service.NewAPIKeyService(&antigravityCLIRouteAPIKeyRepo{apiKey: apiKey}, nil, nil, nil, &keyBillingRouteRateRepo{}, nil, cfg)
	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: &handler.OpenAIGatewayHandler{}},
		servermiddleware.NewAPIKeyAuthMiddleware(apiKeyService, nil, cfg),
		apiKeyService, nil, nil, nil, nil, cfg,
	)
	return router, apiKey.Key
}

func TestGatewayRoutesAntigravityCLIOnlyNativeGemini(t *testing.T) {
	const plainUA = "google-genai-sdk/1.85.0 gl-go/go1.27.4 X:fieldtrack"

	// 拒绝路径：使用零值 handler，证明请求在进入 handler 之前被中间件拦下。放行路径由中间件单测覆盖。
	for _, path := range []string{
		"/v1beta/models/gemini-4-neon:generateContent",
		"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse",
		"/antigravity/v1beta/models/gemini-4-neon:generateContent",
		"/v1beta/interactions",
		"/v1beta/decisions",
		"/upload/v1beta/files",
	} {
		for _, ua := range []string{plainUA, "GeminiCLI/0.11.0/gemini-2.5-pro (darwin; arm64) google-genai-sdk/1.25.0 gl-node/22.17.0", "curl/8.7.1"} {
			router, key := newAntigravityCLINativeRouteTestRouter(true)
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", ua)
			req.Header.Set("X-Goog-Api-Client", ua)
			req.Header.Set("x-goog-api-key", key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code, "%s %s: %s", path, ua, w.Body.String())
			require.Contains(t, w.Body.String(), `"status":"PERMISSION_DENIED"`)
			require.Contains(t, w.Body.String(), "restricted to the Antigravity CLI")
		}
	}
}
