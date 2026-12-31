//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestIsGeminiImageGenerationIntent(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		models []string
		want   bool
	}{
		{name: "pro image", models: []string{"gemini-3-pro-image"}, want: true},
		{name: "flash image preview with prefix", models: []string{"models/gemini-3.1-flash-image-preview"}, want: true},
		{name: "image generation experimental", models: []string{"gemini-2.0-flash-exp-image-generation"}, want: true},
		{name: "imageless suffix", models: []string{"gemini-3-pro-imageless"}, want: false},
		{name: "image without gemini prefix", models: []string{"unknown-image", "my-image-chat"}, want: false},
		{name: "banana alias without resolved image model", models: []string{"nano-banana-2"}, want: false},
		{name: "any resolved name", models: []string{"my-alias", "gemini-2.5-flash-image"}, want: true},
		{name: "text model", models: []string{"gemini-3.7-flash", "gemini-3.1-pro-preview"}, want: false},
		{name: "empty", models: []string{"", "  "}, want: false},
		{name: "camelCase modalities", body: `{"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`, models: []string{"gemini-3.7-flash"}, want: true},
		{name: "snake_case modalities", body: `{"generation_config":{"response_modalities":["image"]}}`, want: true},
		{name: "mixed case keys", body: `{"generationConfig":{"response_modalities":[" Image "]}}`, want: true},
		{name: "text only modalities", body: `{"generationConfig":{"responseModalities":["TEXT"]}}`, models: []string{"gemini-3.7-flash"}, want: false},
		{name: "modalities string not array", body: `{"generationConfig":{"responseModalities":"IMAGE"}}`, want: true},
		{name: "no generation config", body: `{"contents":[{"parts":[{"text":"IMAGE"}]}]}`, want: false},
		{name: "integer enum modalities", body: `{"generationConfig":{"responseModalities":[1,2]}}`, want: true},
		{name: "integer enum text only", body: `{"generationConfig":{"responseModalities":[1]}}`, want: false},
		{name: "duplicate generationConfig keys", body: `{"generationConfig":{"responseModalities":["TEXT"]},"generationConfig":{"responseModalities":["IMAGE"]}}`, want: true},
		{name: "duplicate modalities keys", body: `{"generationConfig":{"responseModalities":["TEXT"],"responseModalities":["IMAGE"]}}`, want: true},
		{name: "duplicate generationConfig image first", body: `{"generationConfig":{"responseModalities":["IMAGE"]},"generationConfig":{"responseModalities":["TEXT"]}}`, want: true},
		{name: "duplicate snake_case integer modalities", body: `{"generation_config":{"response_modalities":[1],"response_modalities":[2]}}`, want: true},
		{name: "nano banana 3", models: []string{"gemini-nano-banana-3"}, want: true},
		{name: "nano banana 2.1 with prefix", models: []string{"models/Gemini-Nano-Banana-2.1"}, want: true},
		{name: "flash lite image", models: []string{"gemini-3.1-flash-lite-image"}, want: true},
		{name: "interactions modalities", body: `{"model":"gemini-4-neon","response_modalities":["text","image"]}`, models: []string{"gemini-4-neon"}, want: true},
		{name: "interactions camelCase modalities", body: `{"responseModalities":["IMAGE"]}`, want: true},
		{name: "interactions integer modalities", body: `{"response_modalities":[2]}`, want: true},
		{name: "interactions text and audio modalities", body: `{"response_modalities":["text","audio",1]}`, want: false},
		{name: "interactions response format", body: `{"agent":"antigravity-preview-05-2026","response_format":{"type":"image"}}`, want: true},
		{name: "interactions camelCase response format", body: `{"responseFormat":{"aspect_ratio":"16:9","type":" Image "}}`, want: true},
		{name: "interactions response format array", body: `{"response_format":[{"type":"text"},{"type":"image"}]}`, want: true},
		{name: "interactions response format array without image", body: `{"response_format":[{"type":"text"},{"type":"audio"},"image"]}`, want: false},
		{name: "interactions text response format", body: `{"response_format":{"type":"text","schema":{"type":"image"}}}`, want: false},
		{name: "interactions response format string", body: `{"response_format":"image"}`, want: false},
		{name: "duplicate response format keys", body: `{"response_format":{"type":"text"},"response_format":{"type":"image"}}`, want: true},
		{name: "duplicate response format type", body: `{"response_format":{"type":"text","type":"image"}}`, want: true},
		{name: "image input is not image output", body: `{"input":[{"type":"image","uri":"files/a"}],"response_modalities":["text"]}`, want: false},
		{name: "invalid json", body: `{"generationConfig":{"responseModalities":["IMAGE"]`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isGeminiImageGenerationIntent([]byte(tc.body), tc.models...))
		})
	}
}

func TestGeminiImageGenerationDenied_GroupScope(t *testing.T) {
	cases := []struct {
		name  string
		group *Group
		want  bool
	}{
		{name: "ungrouped key", group: nil, want: false},
		{name: "gemini disabled", group: &Group{Platform: PlatformGemini}, want: true},
		{name: "antigravity disabled", group: &Group{Platform: PlatformAntigravity}, want: true},
		{name: "composite disabled", group: &Group{Platform: PlatformComposite}, want: true},
		{name: "gemini enabled", group: &Group{Platform: PlatformGemini, AllowImageGeneration: true}, want: false},
		{name: "anthropic group without the switch", group: &Group{Platform: PlatformAnthropic}, want: false},
		{name: "openai group gated elsewhere", group: &Group{Platform: PlatformOpenAI}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, GeminiImageGenerationDenied(tc.group, nil, "gemini-3-pro-image"))
		})
	}
}

func withGeminiImageGateAPIKey(c *gin.Context, group *Group) {
	c.Set("api_key", &APIKey{ID: 1, Group: group})
}

func imageDisabledGroup() *Group {
	return &Group{ID: 10, Platform: PlatformGemini, AllowImageGeneration: false}
}

func requireGeminiImageLocalRejection(t *testing.T, c *gin.Context, err error) {
	t.Helper()
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "local image gate must not trigger account failover")
	require.True(t, HasOpsClientBusinessLimited(c))
	require.Equal(t, OpsClientBusinessLimitedReasonLocalFeatureGate, OpsClientBusinessLimitedReason(c))
	require.Positive(t, c.Writer.Size())
}

func requireGeminiImagePermissionError(t *testing.T, rec *httptest.ResponseRecorder, wantGoogleStatus string) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, rec.Code)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	errObj, ok := payload["error"].(map[string]any)
	require.True(t, ok, "error object: %s", rec.Body.String())
	require.Equal(t, ImageGenerationPermissionMessage(), errObj["message"])
	if wantGoogleStatus != "" {
		require.Equal(t, wantGoogleStatus, errObj["status"])
	} else {
		require.Equal(t, "invalid_request_error", errObj["type"])
	}
}

func TestGeminiForwardNative_ImageGenerationDisabledGroupRejectsBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	textBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}]}`)
	imageModalityBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`)

	cases := []struct {
		name    string
		model   string
		mapping map[string]any
		body    []byte
	}{
		{name: "image model", model: "gemini-3-pro-image", body: textBody},
		{name: "account mapping alias to image model", model: "my-draw", mapping: map[string]any{"my-draw": "gemini-3.1-flash-image"}, body: textBody},
		{name: "text model asking for image modality", model: "gemini-3.7-flash", body: imageModalityBody},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, httpStub := newGeminiVertexAPIKeyTestService()
			c, rec := newGeminiNativeTestContext(t)
			withGeminiImageGateAPIKey(c, imageDisabledGroup())
			account := geminiVertexAPIKeyTestAccount("")
			if tc.mapping != nil {
				account.Credentials["model_mapping"] = tc.mapping
			}

			result, err := svc.ForwardNative(context.Background(), c, account, tc.model, "generateContent", false, tc.body)
			requireGeminiImageLocalRejection(t, c, err)
			require.Nil(t, result)
			require.Zero(t, httpStub.calls)
			requireGeminiImagePermissionError(t, rec, "INVALID_ARGUMENT")
		})
	}
}

func TestGeminiForwardNative_ImageGenerationGateAllowsPermittedRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}]}`)

	cases := []struct {
		name   string
		group  *Group
		model  string
		action string
	}{
		{name: "group allows image generation", group: &Group{ID: 34, Platform: PlatformGemini, AllowImageGeneration: true}, model: "gemini-3-pro-image", action: "generateContent"},
		{name: "ungrouped key", group: nil, model: "gemini-3-pro-image", action: "generateContent"},
		{name: "text model in disabled group", group: imageDisabledGroup(), model: "gemini-3.7-flash", action: "generateContent"},
		{name: "countTokens on image model", group: imageDisabledGroup(), model: "gemini-3-pro-image", action: "countTokens"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, httpStub := newGeminiVertexAPIKeyTestService()
			c, rec := newGeminiNativeTestContext(t)
			withGeminiImageGateAPIKey(c, tc.group)

			_, _ = svc.ForwardNative(context.Background(), c, geminiVertexAPIKeyTestAccount(""), tc.model, tc.action, false, body)
			require.Equal(t, 1, httpStub.calls)
			require.NotEqual(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestGeminiCompatForward_ImageGenerationDisabledGroupRejectsBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiVertexAPIKeyTestService()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	withGeminiImageGateAPIKey(c, imageDisabledGroup())
	body := []byte(`{"model":"gemini-3-pro-image","max_tokens":16,"messages":[{"role":"user","content":"draw a cat"}]}`)

	result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), body)
	requireGeminiImageLocalRejection(t, c, err)
	require.Nil(t, result)
	require.Zero(t, httpStub.calls)
	requireGeminiImagePermissionError(t, rec, "")
}

func TestGeminiForwardAsChatCompletions_ImageGenerationDisabledGroupRejectsBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiVertexAPIKeyTestService()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-3.1-flash-image","messages":[{"role":"user","content":"draw a cat"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	withGeminiImageGateAPIKey(c, imageDisabledGroup())

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiVertexAPIKeyTestAccount(""), body)
	requireGeminiImageLocalRejection(t, c, err)
	require.Nil(t, result)
	require.Zero(t, httpStub.calls)
	requireGeminiImagePermissionError(t, rec, "")
}

func newAntigravityImageGateAccount() *Account {
	account := newAntigravityCompatAccount(AccountTypeOAuth)
	account.Credentials["model_mapping"] = map[string]any{
		"gemini-3-pro-image": "gemini-3-pro-image",
		"my-draw":            "gemini-3.1-flash-image",
	}
	return account
}

func TestAntigravityForwards_ImageGenerationGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	geminiBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}]}`)
	claudeBody := []byte(`{"model":"my-draw","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"draw a cat"}]}`)
	chatBody := []byte(`{"model":"gemini-3-pro-image","stream":true,"messages":[{"role":"user","content":"draw a cat"}]}`)
	responsesBody := []byte(`{"model":"my-draw","stream":true,"input":"draw a cat"}`)

	forwards := []struct {
		name             string
		path             string
		body             []byte
		wantGoogleStatus string
		forward          func(*AntigravityGatewayService, *gin.Context, *Account) (*ForwardResult, error)
	}{
		{
			name:             "ForwardGemini",
			path:             "/v1beta/models/gemini-3-pro-image:streamGenerateContent",
			body:             geminiBody,
			wantGoogleStatus: "INVALID_ARGUMENT",
			forward: func(svc *AntigravityGatewayService, c *gin.Context, account *Account) (*ForwardResult, error) {
				return svc.ForwardGemini(context.Background(), c, account, "gemini-3-pro-image", "streamGenerateContent", true, geminiBody, false)
			},
		},
		{
			name: "Forward",
			path: "/v1/messages",
			body: claudeBody,
			forward: func(svc *AntigravityGatewayService, c *gin.Context, account *Account) (*ForwardResult, error) {
				return svc.Forward(context.Background(), c, account, claudeBody, false)
			},
		},
		{
			name: "ForwardAsChatCompletions",
			path: "/v1/chat/completions",
			body: chatBody,
			forward: func(svc *AntigravityGatewayService, c *gin.Context, account *Account) (*ForwardResult, error) {
				return svc.ForwardAsChatCompletions(context.Background(), c, account, chatBody, nil)
			},
		},
		{
			name: "ForwardAsResponses",
			path: "/v1/responses",
			body: responsesBody,
			forward: func(svc *AntigravityGatewayService, c *gin.Context, account *Account) (*ForwardResult, error) {
				return svc.ForwardAsResponses(context.Background(), c, account, responsesBody, nil)
			},
		},
	}
	for _, fw := range forwards {
		t.Run(fw.name+"/disabled group rejects", func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			c, rec := newAntigravityCompatContext(http.MethodPost, fw.path, fw.body)
			withGeminiImageGateAPIKey(c, &Group{ID: 20, Platform: PlatformAntigravity, AllowImageGeneration: false})

			result, err := fw.forward(svc, c, newAntigravityImageGateAccount())
			requireGeminiImageLocalRejection(t, c, err)
			require.Nil(t, result)
			require.Zero(t, upstream.callCount)
			requireGeminiImagePermissionError(t, rec, fw.wantGoogleStatus)
		})
		t.Run(fw.name+"/enabled group reaches upstream", func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			c, rec := newAntigravityCompatContext(http.MethodPost, fw.path, fw.body)
			withGeminiImageGateAPIKey(c, &Group{ID: 21, Platform: PlatformAntigravity, AllowImageGeneration: true})

			_, _ = fw.forward(svc, c, newAntigravityImageGateAccount())
			require.Equal(t, 1, upstream.callCount)
			require.NotEqual(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestAntigravityForwardGemini_ImageGenerationGateChecksFallbackModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, allowImages := range []bool{false, true} {
		name := "disabled group rejects image fallback"
		if allowImages {
			name = "enabled group forwards image fallback"
		}
		t.Run(name, func(t *testing.T) {
			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
				{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"model not found"}}`)),
				},
				antigravityCompatSuccessResponse(),
			}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			svc.settingService = NewSettingService(&antigravitySettingRepoStub{values: map[string]string{
				SettingKeyEnableModelFallback:      "true",
				SettingKeyFallbackModelAntigravity: "gemini-3-pro-image",
			}}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}})
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/gemini-3.1-pro-high:generateContent", body)
			withGeminiImageGateAPIKey(c, &Group{ID: 22, Platform: PlatformAntigravity, AllowImageGeneration: allowImages})

			result, err := svc.ForwardGemini(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), "gemini-3.1-pro-high", "generateContent", false, body, false)
			if allowImages {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 2, upstream.callCount)
				require.Contains(t, string(upstream.requestBodies[1]), `"model":"gemini-3-pro-image"`)
				return
			}
			requireGeminiImageLocalRejection(t, c, err)
			require.Nil(t, result)
			require.Equal(t, 1, upstream.callCount, "image fallback must be rejected before a second upstream request")
			requireGeminiImagePermissionError(t, rec, "INVALID_ARGUMENT")
		})
	}
}
