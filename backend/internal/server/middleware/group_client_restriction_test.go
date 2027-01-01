//go:build unit

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	agyUserAgent      = "google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699 +0066243b49 X:fieldtrack,boringcrypto,nogolistexportnewformat,noruntimecgopurego"
	plainSDKUserAgent = "google-genai-sdk/1.85.0 gl-go/go1.27.4 X:fieldtrack"
)

func newClientRestrictionRouter(group *service.Group) (*gin.Engine, *int) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	calls := 0
	r.Use(func(c *gin.Context) {
		if group != nil {
			c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 1, Group: group})
		}
		c.Next()
	})
	r.Use(GroupClientRestriction())
	handler := func(c *gin.Context) { calls++; c.Status(http.StatusOK) }
	r.POST("/v1beta/models/*modelAction", handler)
	r.GET("/v1beta/models", handler)
	r.POST("/v1/messages", handler)
	r.POST("/v1/chat/completions", handler)
	r.POST("/v1/responses", handler)
	r.GET("/v1/responses", handler)
	r.POST("/antigravity/v1/messages", handler)
	r.POST("/antigravity/v1beta/models/*modelAction", handler)
	return r, &calls
}

func doClientReq(r *gin.Engine, method, path, ua string, ws bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if ua != "" {
		req.Header.Set("User-Agent", ua)
		req.Header.Set("X-Goog-Api-Client", ua)
	}
	if ws {
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "Upgrade")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestGroupClientRestrictionAllowsAgy(t *testing.T) {
	r, calls := newClientRestrictionRouter(&service.Group{Platform: service.PlatformGemini, AntigravityCLIOnly: true})
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent"},
		{http.MethodPost, "/v1beta/models/gemini-3.1-flash-lite:generateContent"},
		{http.MethodGet, "/v1beta/models"},
		{http.MethodPost, "/antigravity/v1beta/models/gemini-4-neon:generateContent"},
	} {
		w := doClientReq(r, tc.method, tc.path, agyUserAgent, false)
		require.Equal(t, http.StatusOK, w.Code, tc.path)
	}
	require.Equal(t, 4, *calls)
}

func TestGroupClientRestrictionRejectsOtherClientsInInboundProtocolFormat(t *testing.T) {
	r, calls := newClientRestrictionRouter(&service.Group{Platform: service.PlatformGemini, AntigravityCLIOnly: true})
	for _, tc := range []struct {
		name, method, path, ua string
		wantBody               []string
		notWantBody            []string
	}{
		{"plain SDK on Gemini native", http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent", plainSDKUserAgent,
			[]string{`"code":403`, `"status":"PERMISSION_DENIED"`, "restricted to the Antigravity CLI"}, nil},
		{"Gemini CLI on Gemini native", http.MethodPost, "/v1beta/models/gemini-4-neon:streamGenerateContent", "GeminiCLI/0.11.0/gemini-2.5-pro (darwin; arm64)", []string{`"code":403`}, nil},
		{"curl on Messages route", http.MethodPost, "/v1/messages", "curl/8.7.1",
			[]string{`"permission_error"`, "restricted to the Antigravity CLI"}, []string{"model_not_found", `"invalid_request_error"`}},
		{"plain SDK on Chat Completions route", http.MethodPost, "/v1/chat/completions", plainSDKUserAgent,
			[]string{`"type":"permission_error"`, `"code":"permission_denied"`}, []string{"model_not_found"}},
		{"plain SDK on Responses route", http.MethodPost, "/v1/responses", plainSDKUserAgent,
			[]string{`"type":"permission_error"`}, []string{"model_not_found"}},
		{"WebSocket upgrade is rejected", http.MethodGet, "/v1/responses", plainSDKUserAgent,
			[]string{`"type":"permission_error"`}, nil},
		{"antigravity forced route", http.MethodPost, "/antigravity/v1/messages", plainSDKUserAgent,
			[]string{`"permission_error"`}, nil},
		{"antigravity forced Gemini route", http.MethodPost, "/antigravity/v1beta/models/gemini-4-neon:generateContent", plainSDKUserAgent,
			[]string{`"status":"PERMISSION_DENIED"`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doClientReq(r, tc.method, tc.path, tc.ua, tc.name == "WebSocket upgrade is rejected")
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			for _, want := range tc.wantBody {
				require.Contains(t, w.Body.String(), want)
			}
			for _, notWant := range tc.notWantBody {
				require.NotContains(t, w.Body.String(), notWant)
			}
		})
	}
	require.Equal(t, 0, *calls)
}

func TestGroupClientRestrictionAllowsPlainGetReads(t *testing.T) {
	r, calls := newClientRestrictionRouter(&service.Group{Platform: service.PlatformGemini, AntigravityCLIOnly: true})
	w := doClientReq(r, http.MethodGet, "/v1beta/models", "curl/8.7.1", false)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, *calls)
}

func TestGroupClientRestrictionInactiveWithoutSwitch(t *testing.T) {
	for _, group := range []*service.Group{
		{Platform: service.PlatformGemini},
		{Platform: service.PlatformAntigravity, AntigravityCLIOnly: true},
	} {
		r, calls := newClientRestrictionRouter(group)
		w := doClientReq(r, http.MethodPost, "/v1beta/models/gemini-4-neon:generateContent", "curl/8.7.1", false)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, 1, *calls)
	}
}
