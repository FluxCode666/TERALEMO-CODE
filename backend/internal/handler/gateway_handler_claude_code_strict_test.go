//go:build unit

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type strictSettingRepo struct{ service.SettingRepository }

func (strictSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

// 官方请求带齐客户端特征；仿冒请求只缺会话头，能通过普通校验但过不了严格校验。
func TestGatewayMessagesClaudeCodeStrict(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		primaryGroupID    = int64(9400)
		fallbackGroupID   = int64(9401)
		primaryAccountID  = int64(9410)
		fallbackAccountID = int64(9411)
		session           = "6f74f570-340b-4dcb-938f-0423d381b7f8"
		body              = `{"model":"claude-sonnet-4-5","max_tokens":1024,` +
			`"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],` +
			`"metadata":{"user_id":"{\"device_id\":\"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\",\"account_uuid\":\"\",\"session_id\":\"` + session + `\"}"},` +
			`"messages":[{"role":"user","content":"hello"}]}`
		desktopUA    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Claude/4.4212.0 Chrome/152.0.7977.167 Electron/44.9.3 Safari/537.36"
		desktopProbe = `{"model":"claude-sonnet-4-5","max_tokens":1,"messages":[{"role":"user","content":"."}]}`
		desktopOther = `{"model":"claude-sonnet-4-5","max_tokens":1024,"messages":[{"role":"user","content":"hello"}]}`
	)

	// 账号不带 api_key：转发在取令牌时失败，请求不会触达上游，断言只看选号结果。
	newAccount := func(id, groupID int64) *service.Account {
		return &service.Account{
			ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		}
	}

	endpoints := []struct {
		name string
		path string
		beta string
		call func(*GatewayHandler, *gin.Context)
	}{
		{"messages", "/v1/messages", "claude-code-20250219", (*GatewayHandler).Messages},
		{"count tokens", "/v1/messages/count_tokens", "token-counting-2024-11-01", (*GatewayHandler).CountTokens},
	}
	for _, ep := range endpoints {
		for _, tc := range []struct {
			name        string
			strict      bool
			imitation   bool
			desktopBody string // 非空时改为 Claude Desktop 主进程直接发出的请求
			hasFallback bool
			wantAccount int64 // 0 表示应在选号前返回 403
		}{
			{name: "official client", strict: true, wantAccount: primaryAccountID},
			{name: "imitation is rejected", strict: true, imitation: true},
			{name: "imitation uses fallback group", strict: true, imitation: true, hasFallback: true, wantAccount: fallbackAccountID},
			{name: "imitation passes when strict is off", imitation: true, wantAccount: primaryAccountID},
			{name: "desktop connection test", strict: true, desktopBody: desktopProbe, wantAccount: primaryAccountID},
			{name: "desktop connection test when strict is off", desktopBody: desktopProbe, wantAccount: primaryAccountID},
			{name: "desktop user agent alone is rejected", strict: true, desktopBody: desktopOther},
		} {
			t.Run(ep.name+"/"+tc.name, func(t *testing.T) {
				requestBody := body
				if tc.desktopBody != "" {
					requestBody = tc.desktopBody
				}
				primary := &service.Group{
					ID: primaryGroupID, Hydrated: true, Platform: service.PlatformAnthropic,
					Status: service.StatusActive, ClaudeCodeOnly: true, ClaudeCodeStrict: tc.strict,
				}
				if tc.hasFallback {
					fallbackID := fallbackGroupID
					primary.FallbackGroupID = &fallbackID
				}
				fallback := &service.Group{
					ID: fallbackGroupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive,
				}
				schedulerCache := &groupScopedSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{
					newAccount(primaryAccountID, primaryGroupID),
					newAccount(fallbackAccountID, fallbackGroupID),
				}}}
				gatewayService := service.NewGatewayService(
					nil, &groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{
						primaryGroupID:  primary,
						fallbackGroupID: fallback,
					}}, nil, nil, nil, nil, nil, nil, nil,
					service.NewSchedulerSnapshotService(schedulerCache, nil, nil, nil, nil),
					nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				)
				cfg := &config.Config{RunMode: config.RunModeSimple}
				billingCacheService := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				t.Cleanup(billingCacheService.Stop)
				h := &GatewayHandler{
					gatewayService:      gatewayService,
					billingCacheService: billingCacheService,
					concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
					settingService:      service.NewSettingService(&strictSettingRepo{}, cfg),
					maxAccountSwitches:  1,
					cfg:                 cfg,
				}

				groupID := primaryGroupID
				apiKey := &service.APIKey{
					ID: 9420, UserID: 9430, GroupID: &groupID, Group: primary, Status: service.StatusActive,
					User: &service.User{ID: 9430, Concurrency: 10, Balance: 100},
				}
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, ep.path, bytes.NewBufferString(requestBody)).
					WithContext(context.WithValue(context.Background(), ctxkey.Group, primary))
				for name, value := range map[string]string{
					"Content-Type":                "application/json",
					"User-Agent":                  "claude-cli/2.1.337 (external, cli)",
					"X-App":                       "cli",
					"X-Stainless-Lang":            "js",
					"X-Stainless-Runtime":         "node",
					"X-Stainless-Package-Version": "0.128.0",
					"anthropic-version":           "2023-06-01",
					"anthropic-beta":              ep.beta,
				} {
					c.Request.Header.Set(name, value)
				}
				if tc.desktopBody != "" {
					c.Request.Header = http.Header{}
					c.Request.Header.Set("Content-Type", "application/json")
					c.Request.Header.Set("User-Agent", desktopUA)
					c.Request.Header.Set("anthropic-version", "2023-06-01")
				} else if !tc.imitation {
					c.Request.Header.Set("X-Claude-Code-Session-Id", session)
				}
				c.Set(string(middleware.ContextKeyAPIKey), apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

				ep.call(h, c)

				selected, reachedSelection := c.Get(opsAccountIDKey)
				if tc.wantAccount == 0 {
					require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
					require.JSONEq(t, `{"type":"error","error":{"type":"permission_error","code":"claude_code_only",`+
						`"message":"This group is restricted to official Claude Code and Claude Desktop clients"}}`, recorder.Body.String())
					require.False(t, reachedSelection)
					require.Empty(t, schedulerCache.queriedGroupIDs())
					require.True(t, service.HasOpsClientBusinessLimited(c), "a client rejection must not count as an upstream failure")
					return
				}
				require.True(t, reachedSelection, recorder.Body.String())
				require.Equal(t, tc.wantAccount, selected)
			})
		}
	}
}
