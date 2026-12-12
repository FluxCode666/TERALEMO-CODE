//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagecompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const geminiNativeImageResponse = `{
  "candidates": [{"content": {"role": "model", "parts": [
    {"text": "Here you go"},
    {"inlineData": {"mimeType": "image/png", "data": "aW1hZ2U="}}
  ]}, "finishReason": "STOP"}],
  "usageMetadata": {"promptTokenCount": 1200, "cachedContentTokenCount": 200, "candidatesTokenCount": 1290, "thoughtsTokenCount": 10},
  "modelVersion": "gemini-3-pro-image-preview"
}`

func parseNativeImageForTest(t *testing.T, model, action, alt, body string) *OpenAIImagesRequest {
	t.Helper()
	parsed, err := ParseGeminiNativeImageRequest(model, action, alt, []byte(body))
	require.NoError(t, err)
	return parsed
}

func requireNativeImageParseError(t *testing.T, model, action, body, param string) {
	t.Helper()
	_, err := ParseGeminiNativeImageRequest(model, action, "", []byte(body))
	var typed *imagecompat.Error
	require.True(t, errors.As(err, &typed), "error = %v", err)
	require.Equal(t, http.StatusBadRequest, typed.HTTPStatus)
	require.Equal(t, param, typed.Param)
}

func TestParseGeminiNativeImageRequestGenerateContent(t *testing.T) {
	body := `{
	  "model": "models/expensive-model",
	  "systemInstruction": {"parts": [{"text": "house style"}]},
	  "contents": [
	    {"role": "user", "parts": [{"text": "draw a cat"}, {"inlineData": {"mimeType": "image/png", "data": "dXNlcg=="}}]},
	    {"role": "model", "parts": [{"inlineData": {"mimeType": "image/png", "data": "bW9kZWw="}}]},
	    {"role": "user", "parts": [{"text": "make it blue"}]}
	  ],
	  "generationConfig": {"responseModalities": ["IMAGE"], "candidateCount": 2, "imageConfig": {"aspectRatio": "16:9", "imageSize": "2K"}},
	  "tools": [{"googleSearch": {}}]
	}`
	parsed := parseNativeImageForTest(t, "models/gemini-3-pro-image-preview", "generateContent", "", body)
	require.Equal(t, "gemini-3-pro-image-preview", parsed.Model)
	require.Equal(t, 2, parsed.N)
	require.Equal(t, "2K", parsed.Size)
	require.True(t, parsed.ExplicitSize)
	require.False(t, parsed.Stream)
	require.Equal(t, OpenAIImagesCapabilityGeminiNative, parsed.RequiredCapabilityForModel("gemini-3-pro-image-preview"))
	require.Equal(t, GeminiNativeImageActionGenerate, parsed.GeminiNative.Action)
	require.Equal(t, "2K", parsed.GeminiNative.ImageSize)
	require.Equal(t, "house style\ndraw a cat\nmake it blue", parsed.Prompt)
	// The body sent upstream drops the body model and keeps everything else.
	require.False(t, gjson.GetBytes(parsed.Body, "model").Exists())
	require.Equal(t, "16:9", gjson.GetBytes(parsed.Body, "generationConfig.imageConfig.aspectRatio").String())
	require.True(t, gjson.GetBytes(parsed.Body, "tools.0.googleSearch").Exists())
	// Only client input (not earlier model turns) is moderated.
	moderation := string(parsed.ModerationBody())
	require.Contains(t, moderation, "data:image/png;base64,dXNlcg==")
	require.NotContains(t, moderation, "bW9kZWw=")
	require.Contains(t, moderation, "make it blue")
}

func TestParseGeminiNativeImageRequestTierAndSpellings(t *testing.T) {
	contents := `"contents":[{"parts":[{"text":"draw"}]}]`
	parsed := parseNativeImageForTest(t, "gemini-3-pro-image-preview", "generateContent", "", `{`+contents+`}`)
	require.Equal(t, "1K", parsed.Size)
	require.False(t, parsed.ExplicitSize)

	parsed = parseNativeImageForTest(t, "gemini-3-pro-image-preview", "generateContent", "", `{`+contents+`,"generation_config":{"image_config":{"image_size":"4k"}}}`)
	require.Equal(t, "4K", parsed.Size)

	// Duplicate keys: the value billed is the value sent upstream.
	parsed = parseNativeImageForTest(t, "gemini-3-pro-image-preview", "generateContent", "",
		`{`+contents+`,"generationConfig":{"imageConfig":{"imageSize":"1K"}},"generationConfig":{"imageConfig":{"imageSize":"4K"}}}`)
	require.Equal(t, "4K", parsed.Size)
	require.Equal(t, "4K", gjson.GetBytes(parsed.Body, "generationConfig.imageConfig.imageSize").String())
	require.Equal(t, 1, strings.Count(string(parsed.Body), "imageSize"))

	requireNativeImageParseError(t, "gemini-3-pro-image-preview", "generateContent",
		`{`+contents+`,"generationConfig":{"imageConfig":{"imageSize":"1K","image_size":"4K"}}}`, "imageSize")
	requireNativeImageParseError(t, "gemini-3-pro-image-preview", "generateContent",
		`{`+contents+`,"generationConfig":{},"generation_config":{}}`, "generationConfig")
	requireNativeImageParseError(t, "gemini-3-pro-image-preview", "generateContent",
		`{`+contents+`,"generationConfig":{"imageConfig":{"imageSize":"1024x1024"}}}`, "imageSize")
	requireNativeImageParseError(t, "gemini-3-pro-image-preview", "generateContent",
		`{`+contents+`,"generationConfig":{"imageConfig":{"imageSize":8}}}`, "imageSize")
	requireNativeImageParseError(t, "gemini-3-pro-image-preview", "generateContent",
		`{`+contents+`,"generationConfig":{"candidateCount":9}}`, "candidateCount")
}

func TestParseGeminiNativeImageRequestRejects(t *testing.T) {
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent",
		`{"cachedContent":"cachedContents/abc","contents":[{"parts":[{"text":"draw"}]}]}`, "cachedContent")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent",
		`{"cached_content":"cachedContents/abc","contents":[{"parts":[{"text":"draw"}]}]}`, "cachedContent")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent",
		`{"contents":[{"parts":[{"fileData":{"fileUri":"https://generativelanguage.googleapis.com/v1beta/files/x"}}]}]}`, "fileData")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent",
		`{"contents":[{"role":"model","parts":[{"file_data":{"file_uri":"files/x"}}]}]}`, "fileData")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent", `{"contents":[]}`, "contents")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent", `[1]`, "body")
	requireNativeImageParseError(t, "gemini-2.5-flash-image", "generateContent", `{"contents":[{"parts":[{"text":"a"}]}]} {}`, "body")
	requireNativeImageParseError(t, "bad/model", "generateContent", `{"contents":[{"parts":[{"text":"a"}]}]}`, "model")

	_, err := ParseGeminiNativeImageRequest("gemini-2.5-flash-image", "countTokens", "", []byte(`{}`))
	var typed *imagecompat.Error
	require.True(t, errors.As(err, &typed))
	require.Equal(t, http.StatusNotFound, typed.HTTPStatus)
}

func TestParseGeminiNativeImageRequestStreamAndPredict(t *testing.T) {
	parsed := parseNativeImageForTest(t, "gemini-2.5-flash-image", "streamGenerateContent", "sse", `{"contents":[{"parts":[{"text":"draw"}]}]}`)
	require.True(t, parsed.GeminiNative.Stream)
	require.True(t, parsed.GeminiNative.SSE)
	require.Equal(t, GeminiNativeImageActionGenerate, parsed.GeminiNative.Action)
	require.False(t, parsed.Stream)

	parsed = parseNativeImageForTest(t, "imagen-4.0-generate-001", "predict", "", `{"instances":[{"prompt":"draw"}]}`)
	require.Equal(t, 4, parsed.N)
	require.Equal(t, "draw", parsed.Prompt)
	require.Equal(t, "1K", parsed.Size)

	parsed = parseNativeImageForTest(t, "imagen-4.0-generate-001", "predict", "", `{"instances":[{"prompt":"draw"}],"parameters":{"sample_count":2,"sampleImageSize":"2K"}}`)
	require.Equal(t, 2, parsed.N)
	require.Equal(t, "2K", parsed.Size)

	requireNativeImageParseError(t, "imagen-4.0-generate-001", "predict", `{"instances":[{"prompt":"draw"}],"parameters":{"sampleCount":5}}`, "sampleCount")
	requireNativeImageParseError(t, "imagen-4.0-generate-001", "predict", `{"instances":[{"prompt":"draw"}],"parameters":[]}`, "parameters")
	requireNativeImageParseError(t, "imagen-4.0-generate-001", "predict", `{"parameters":{}}`, "instances")
}

type nativeImageUpstreamCall struct {
	path, key string
	body      []byte
}

func newNativeImageForwardTest(t *testing.T, status int, response string) (*OpenAIGatewayService, *atomic.Int32, *nativeImageUpstreamCall) {
	t.Helper()
	var calls atomic.Int32
	seen := &nativeImageUpstreamCall{}
	upstream := imagePlatformHTTPFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		seen.path = req.URL.Path
		seen.key = req.Header.Get("x-goog-api-key")
		seen.body, _ = io.ReadAll(req.Body)
		require.Empty(t, req.Header.Get("Authorization"))
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-1"}},
			Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	svc := newOpenAIImagesTestService(upstream)
	return svc, &calls, seen
}

func newNativeImageContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/x:generateContent", bytes.NewReader(nil))
	c.Set(GoogleErrorFormatContextKey, true)
	return c, rec
}

func nativeImageAccount(protocol string, mapping map[string]any) *Account {
	credentials := map[string]any{"api_key": "secret-key", "image_protocol": protocol}
	if mapping != nil {
		credentials["model_mapping"] = mapping
	}
	return &Account{ID: 9, Platform: PlatformImage, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: credentials}
}

func TestForwardImagePlatformGeminiNativeSuccess(t *testing.T) {
	svc, calls, seen := newNativeImageForwardTest(t, http.StatusOK, geminiNativeImageResponse)
	c, rec := newNativeImageContext(t)
	parsed := parseNativeImageForTest(t, "nano-banana-pro", "generateContent", "",
		`{"model":"other","contents":[{"parts":[{"text":"draw"}]}],"generationConfig":{"imageConfig":{"imageSize":"2K"}}}`)
	account := nativeImageAccount("gemini", map[string]any{"nano-banana-pro": "gemini-3-pro-image-preview"})

	result, err := svc.ForwardImages(c.Request.Context(), c, account, parsed.Body, parsed, "")
	require.NoError(t, err)
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, "/v1beta/models/gemini-3-pro-image-preview:generateContent", seen.path)
	require.Equal(t, "secret-key", seen.key)
	require.JSONEq(t, string(parsed.Body), string(seen.body))
	require.False(t, gjson.GetBytes(seen.body, "model").Exists())

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "aW1hZ2U=", gjson.Get(rec.Body.String(), "candidates.0.content.parts.1.inlineData.data").String())
	require.Equal(t, "nano-banana-pro", gjson.Get(rec.Body.String(), "modelVersion").String())

	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, "2K", result.ImageSize)
	require.Equal(t, "2K", result.ImagePlanSizeTier)
	require.True(t, result.BillImageInputTokens)
	require.Equal(t, "nano-banana-pro", result.Model)
	require.Equal(t, "gemini-3-pro-image-preview", result.UpstreamModel)
	require.Equal(t, 1200, result.Usage.InputTokens)
	require.Equal(t, 200, result.Usage.CacheReadInputTokens)
	require.Equal(t, 1300, result.Usage.OutputTokens)
}

func TestForwardImagePlatformGeminiNativeStreamFraming(t *testing.T) {
	for _, tc := range []struct {
		alt, contentType, prefix, suffix string
	}{
		{"sse", "text/event-stream", "data: {", "}\r\n\r\n"},
		{"", "application/json", "[{", "}]"},
	} {
		t.Run("alt="+tc.alt, func(t *testing.T) {
			svc, _, seen := newNativeImageForwardTest(t, http.StatusOK, geminiNativeImageResponse)
			c, rec := newNativeImageContext(t)
			parsed := parseNativeImageForTest(t, "gemini-3-pro-image-preview", "streamGenerateContent", tc.alt, `{"contents":[{"parts":[{"text":"draw"}]}]}`)
			result, err := svc.ForwardImages(c.Request.Context(), c, nativeImageAccount("gemini", nil), parsed.Body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, "/v1beta/models/gemini-3-pro-image-preview:generateContent", seen.path)
			require.Equal(t, 1, result.ImageCount)
			require.Equal(t, "1K", result.ImageSize)
			require.Contains(t, rec.Header().Get("Content-Type"), tc.contentType)
			out := rec.Body.String()
			require.True(t, strings.HasPrefix(out, tc.prefix), out)
			require.True(t, strings.HasSuffix(out, tc.suffix), out)
			payload := strings.TrimSuffix(strings.TrimPrefix(out, "data: "), "\r\n\r\n")
			if tc.alt == "" {
				require.Len(t, gjson.Parse(out).Array(), 1)
				payload = gjson.Get(out, "0").Raw
			} else {
				// One event whose JSON fits on a single data line.
				require.Equal(t, 1, strings.Count(out, "data: "))
				require.NotContains(t, payload, "\n")
			}
			require.Equal(t, "aW1hZ2U=", gjson.Get(payload, "candidates.0.content.parts.1.inlineData.data").String())
		})
	}
}

func TestForwardImagePlatformGeminiNativePredict(t *testing.T) {
	svc, _, seen := newNativeImageForwardTest(t, http.StatusOK,
		`{"predictions":[{"bytesBase64Encoded":"aW1hZ2U=","mimeType":"image/png"},{"raiFilteredReason":"filtered"},{"bytesBase64Encoded":"aW1hZ2U=","mimeType":"image/png"}]}`)
	c, rec := newNativeImageContext(t)
	parsed := parseNativeImageForTest(t, "imagen-4.0-generate-001", "predict", "", `{"instances":[{"prompt":"draw"}],"parameters":{"sampleCount":3,"sampleImageSize":"2K"}}`)
	result, err := svc.ForwardImages(c.Request.Context(), c, nativeImageAccount("gemini", nil), parsed.Body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, "/v1beta/models/imagen-4.0-generate-001:predict", seen.path)
	require.Equal(t, 2, result.ImageCount)
	require.Equal(t, "2K", result.ImageSize)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, gjson.Get(rec.Body.String(), "predictions").Array(), 3)
}

func TestForwardImagePlatformGeminiNativeValidationBeforeUpstream(t *testing.T) {
	for _, tc := range []struct {
		name, model, action, body, mapped string
		protocol                          string
		status                            int
	}{
		{"tier_unsupported", "gemini-2.5-flash-image", "generateContent", `{"contents":[{"parts":[{"text":"d"}]}],"generationConfig":{"imageConfig":{"imageSize":"2K"}}}`, "", "gemini", 400},
		{"imagen_tier_unsupported", "imagen-4.0-fast-generate-001", "predict", `{"instances":[{"prompt":"d"}],"parameters":{"sampleImageSize":"2K"}}`, "", "gemini", 400},
		{"generate_on_imagen", "my-imagen", "generateContent", `{"contents":[{"parts":[{"text":"d"}]}]}`, "imagen-4.0-generate-001", "gemini", 400},
		{"predict_on_gemini", "gemini-2.5-flash-image", "predict", `{"instances":[{"prompt":"d"}]}`, "", "gemini", 400},
		{"openai_account", "gemini-2.5-flash-image", "generateContent", `{"contents":[{"parts":[{"text":"d"}]}]}`, "", "openai", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, calls, _ := newNativeImageForwardTest(t, http.StatusOK, geminiNativeImageResponse)
			c, rec := newNativeImageContext(t)
			parsed := parseNativeImageForTest(t, tc.model, tc.action, "", tc.body)
			var mapping map[string]any
			if tc.mapped != "" {
				mapping = map[string]any{tc.model: tc.mapped}
			}
			result, err := svc.ForwardImages(c.Request.Context(), c, nativeImageAccount(tc.protocol, mapping), parsed.Body, parsed, "")
			require.Error(t, err)
			require.Nil(t, result)
			require.Zero(t, calls.Load())
			require.Equal(t, tc.status, rec.Code)
			// Google error shape for /v1beta clients.
			require.Equal(t, "INVALID_ARGUMENT", gjson.Get(rec.Body.String(), "error.status").String(), rec.Body.String())
			require.EqualValues(t, tc.status, gjson.Get(rec.Body.String(), "error.code").Int())
		})
	}
}

func TestForwardImagePlatformGeminiNativeUpstreamErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		failover   bool
		clientCode int
	}{
		// Client-chosen field names are echoed in Google's 400 message; they must
		// not be read as an invalid key / unavailable account.
		{"echoed_field_name", `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"api_key\": Cannot find field. user location is not supported","status":"INVALID_ARGUMENT"}}`, 400, false, 400},
		{"invalid_key_reason", `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`, 400, true, 0},
		{"failed_precondition", `{"error":{"code":400,"message":"User location is not supported for the API use.","status":"FAILED_PRECONDITION"}}`, 400, true, 0},
		{"rate_limited", `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`, 429, true, 0},
		{"no_image", `{"candidates":[{"content":{"parts":[{"text":"only text"}]},"finishReason":"STOP"}]}`, 200, false, 502},
		{"safety", `{"promptFeedback":{"blockReason":"SAFETY"}}`, 200, false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := newNativeImageForwardTest(t, tc.status, tc.body)
			c, rec := newNativeImageContext(t)
			parsed := parseNativeImageForTest(t, "gemini-2.5-flash-image", "generateContent", "", `{"contents":[{"parts":[{"text":"draw"}]}]}`)
			result, err := svc.ForwardImages(c.Request.Context(), c, nativeImageAccount("gemini", nil), parsed.Body, parsed, "")
			require.Error(t, err)
			require.Nil(t, result)
			var failoverErr *UpstreamFailoverError
			require.Equal(t, tc.failover, errors.As(err, &failoverErr), err.Error())
			if tc.failover {
				require.False(t, c.Writer.Written())
				require.NotNil(t, failoverErr.ImagePlatformError)
				return
			}
			require.Equal(t, tc.clientCode, rec.Code)
			require.True(t, gjson.Get(rec.Body.String(), "error.status").Exists(), rec.Body.String())
			require.NotContains(t, rec.Body.String(), "secret-key")
		})
	}
}

func TestImageAccountGeminiNativeCapability(t *testing.T) {
	require.True(t, nativeImageAccount("gemini", nil).SupportsOpenAIImageCapability(OpenAIImagesCapabilityGeminiNative))
	require.False(t, nativeImageAccount("openai", nil).SupportsOpenAIImageCapability(OpenAIImagesCapabilityGeminiNative))
	require.False(t, nativeImageAccount("grok", nil).SupportsOpenAIImageCapability(OpenAIImagesCapabilityGeminiNative))
	require.True(t, nativeImageAccount("openai", nil).SupportsOpenAIImageCapability(OpenAIImagesCapabilityBasic))
	openAIKey := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.False(t, openAIKey.SupportsOpenAIImageCapability(OpenAIImagesCapabilityGeminiNative))
}

func TestGeminiNativeImageModels(t *testing.T) {
	gid := int64(5)
	repo := &geminiNativeImageAccountRepoStub{accounts: []Account{
		*nativeImageAccount("gemini", map[string]any{"nano-banana": "gemini-2.5-flash-image", "my-imagen": "imagen-4.0-generate-001", "bad/name": "x"}),
		*nativeImageAccount("openai", map[string]any{"gpt-image-2": "gpt-image-2"}),
		*nativeImageAccount("gemini", nil),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo}
	models := svc.GeminiNativeImageModels(context.Background(), &APIKey{GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformImage}})
	methods := map[string][]string{}
	for _, model := range models {
		methods[model.ID] = model.Methods
	}
	require.Equal(t, []string{"generateContent", "streamGenerateContent"}, methods["nano-banana"])
	require.Equal(t, []string{"predict"}, methods["my-imagen"])
	require.Equal(t, []string{"predict"}, methods["imagen-4.0-generate-001"])
	require.Contains(t, methods, "gemini-3-pro-image-preview")
	require.NotContains(t, methods, "gpt-image-2")
	require.NotContains(t, methods, "bad/name")
}

type geminiNativeImageAccountRepoStub struct {
	AccountRepository
	accounts []Account
}

func (r *geminiNativeImageAccountRepoStub) ListSchedulableByGroupID(context.Context, int64) ([]Account, error) {
	return r.accounts, nil
}

func TestImagePlatformNativeUsageBillsImagesAndInputTokens(t *testing.T) {
	logs, users := &openAIRecordUsageLogRepoStub{inserted: true}, &openAIRecordUsageUserRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
	svc.billingService = NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
		"gemini-3-pro-image-preview": {InputCostPerToken: 2e-6, OutputCostPerToken: 12e-6, CacheReadInputTokenCost: 0.2e-6},
	}})
	price2K, gid := 0.134, int64(7)
	group := &Group{ID: gid, Platform: PlatformImage, RateMultiplier: 1.5, ImageRateIndependent: true, ImageRateMultiplier: 1, ImagePrice2K: &price2K}
	result := &OpenAIForwardResult{RequestID: "native-1", Model: "nano-banana-pro", UpstreamModel: "gemini-3-pro-image-preview",
		ImageCount: 2, ImageSize: "2K", ImagePlanSizeTier: "2K", BillImageInputTokens: true, Duration: time.Second,
		Usage: OpenAIUsage{InputTokens: 10000, CacheReadInputTokens: 1000, OutputTokens: 2600}}
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, User: &User{ID: 2},
		APIKey:  &APIKey{ID: 1, GroupID: &gid, Group: group},
		Account: nativeImageAccount("gemini", nil)})
	require.NoError(t, err)
	require.NotNil(t, logs.lastLog)
	// Images: 2 × 0.134 × image multiplier (1.0, independent of the token rate).
	// Input: (9000 × 2e-6 + 1000 × 0.2e-6) × token rate 1.5. Output tokens are not billed.
	imageCost := 2 * 0.134
	tokenCost := (9000*2e-6 + 1000*0.2e-6) * 1.5
	require.InDelta(t, imageCost+tokenCost, logs.lastLog.ActualCost, 1e-9)
	require.InDelta(t, 9000*2e-6, logs.lastLog.InputCost, 1e-9)
	require.Zero(t, logs.lastLog.OutputCost)
	require.Equal(t, string(BillingModeImage), *logs.lastLog.BillingMode)

	// Without the flag (OpenAI-compatible entry) only images are billed.
	logs.lastLog = nil
	result.BillImageInputTokens = false
	result.RequestID = "compat-1"
	err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, User: &User{ID: 2},
		APIKey: &APIKey{ID: 1, GroupID: &gid, Group: group}, Account: nativeImageAccount("gemini", nil)})
	require.NoError(t, err)
	require.InDelta(t, imageCost, logs.lastLog.ActualCost, 1e-9)
}

func TestImageInputTokenCostWithoutKnownPrice(t *testing.T) {
	svc := &OpenAIGatewayService{billingService: NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{}})}
	cost := svc.imageInputTokenCost(context.Background(), nil, &OpenAIForwardResult{UpstreamModel: "nano-banana"}, []string{"nano-banana"}, UsageTokens{InputTokens: 100}, 1)
	require.Nil(t, cost)
	addImageInputTokenCost(nil, &CostBreakdown{TotalCost: 1})
}
