//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiThinkingUpstream struct {
	service.HTTPUpstream
	body []byte
}

func (u *geminiThinkingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.body = body
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}}` + "\n\n")),
	}, nil
}

// A Gemini group can select a mixed-scheduling OAuth account whose catalog
// contains only the fixed xhigh variant. Exercise scheduling and protocol conversion together.
func TestGemini4XHighMixedScheduling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		path, route, body, responsePath string
	}{
		{"/v1/messages", "/v1/messages", `{"model":"gemini-4-neon","max_tokens":512,"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`, "content.0.text"},
		{"/v1/messages", "/v1/messages", `{"model":"gemini-4-neon","max_tokens":512,"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`, "content.0.text"},
		{"/v1beta/models/gemini-4-neon:generateContent", "/v1beta/models/*modelAction", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"XHIGH"}}}`, "candidates.0.content.parts.0.text"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			group := &service.Group{ID: 201, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive}
			account := &service.Account{
				ID: 202, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				Extra: map[string]any{"mixed_scheduling": true},
				Credentials: map[string]any{
					"project_id": "test-project", "access_token": "test-token",
					"model_mapping": map[string]any{"gemini-4-neon-xhigh": "gemini-4-neon-xhigh"},
				},
				AccountGroups: []service.AccountGroup{{GroupID: group.ID, AccountID: 202}},
			}
			h, cleanup := newTestGatewayHandler(t, group, []*service.Account{account})
			t.Cleanup(cleanup)
			upstream := &geminiThinkingUpstream{}
			tokens := service.NewAntigravityTokenProvider(nil, nil, nil)
			settings := service.NewSettingService(&gatewayDynamicSettingRepoStub{}, nil)
			h.antigravityGatewayService = service.NewAntigravityGatewayService(nil, nil, nil, tokens, nil, upstream, settings, nil)
			key := &service.APIKey{ID: 203, GroupID: &group.ID, Group: group, UserID: 204, Status: service.StatusActive,
				User: &service.User{ID: 204, Concurrency: 10, Balance: 100}}
			router := gin.New()
			router.POST(tc.route, func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID, Concurrency: 10})
				if tc.path == "/v1/messages" {
					h.Messages(c)
				} else {
					h.GeminiV1BetaModels(c)
				}
			})
			req := httptest.NewRequestWithContext(context.WithValue(t.Context(), ctxkey.Group, group), http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, "gemini-4-neon-xhigh", gjson.GetBytes(upstream.body, "model").String())
			require.Equal(t, "hi", gjson.GetBytes(upstream.body, "request.contents.0.parts.0.text").String())
			require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), tc.responsePath).String(), rec.Body.String())
		})
	}
}
