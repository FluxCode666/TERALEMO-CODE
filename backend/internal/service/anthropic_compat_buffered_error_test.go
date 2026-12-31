//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func anthropicErrorOnlyStream(errType string) string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":20,\"output_tokens\":1}}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"" + errType + "\",\"message\":\"upstream says no\"}}\n\n"
}

func anthropicCompatErrorContext(path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	return c, rec
}

func anthropicSSEResponse(stream string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
}

func TestForwardAsCompatBuffered_UpstreamErrorEventFailsOver(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		for name, stream := range map[string]string{
			"before content": anthropicErrorOnlyStream("overloaded_error"),
			"after content":  anthropicStreamWithInBandError("Overloaded", ""),
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				body := `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}],"input":"hi"}`
				c, rec := anthropicCompatErrorContext(path, body)
				svc := &GatewayService{
					cfg:              rawChatCompletionsTestConfig(),
					httpUpstream:     &anthropicHTTPUpstreamRecorder{resp: anthropicSSEResponse(stream)},
					rateLimitService: &RateLimitService{accountRepo: &errorPolicyRepoStub{}, cfg: &config.Config{}},
				}
				account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}
				forward := svc.ForwardAsChatCompletions
				if path == "/v1/responses" {
					forward = svc.ForwardAsResponses
				}
				result, err := forward(context.Background(), c, account, []byte(body), nil)

				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, 529, failoverErr.StatusCode)
				require.Nil(t, result, "a failed response is not billed")
				require.Zero(t, rec.Body.Len(), "the handler can still use another account")
			})
		}
	}
}

func TestNativeAnthropicForward_UpstreamErrorEvent(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		for _, tc := range []struct {
			name         string
			clientStream bool
			stream       string
			wantFailover int
			wantStatus   int
		}{
			{"buffered overload", false, anthropicErrorOnlyStream("overloaded_error"), 529, 0},
			{"buffered overload after content", false, anthropicStreamWithInBandError("Overloaded", ""), 529, 0},
			{"buffered invalid request", false, anthropicErrorOnlyStream("invalid_request_error"), 0, http.StatusBadRequest},
			{"streaming overload before output", true, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"upstream says no\"}}\n\n", 529, 0},
			{"streaming error after output", true, anthropicStreamWithInBandError("upstream says no", ""), 0, http.StatusOK},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				body := `{"model":"glm-4.7","messages":[{"role":"user","content":"hi"}]}`
				if path == "/v1/responses" {
					body = `{"model":"glm-4.7","input":"hi"}`
				}
				if tc.clientStream {
					body = strings.Replace(body, `{`, `{"stream":true,`, 1)
				}
				c, rec := anthropicCompatErrorContext(path, body)
				svc := newNativeAnthropicHangTestService(5)
				svc.httpUpstream = &httpUpstreamRecorder{resp: anthropicSSEResponse(tc.stream)}
				var result *OpenAIForwardResult
				var err error
				if path == "/v1/responses" {
					result, err = svc.forwardResponsesViaNativeAnthropic(context.Background(), c, nativeAnthropicTestAccount(), []byte(body), "")
				} else {
					result, err = svc.forwardChatCompletionsViaNativeAnthropic(context.Background(), c, nativeAnthropicTestAccount(), []byte(body), "")
				}
				require.Error(t, err)
				require.Nil(t, result, "a failed response is not billed")
				if tc.wantFailover != 0 {
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, err, &failoverErr)
					require.Equal(t, tc.wantFailover, failoverErr.StatusCode)
					require.Zero(t, rec.Body.Len())
					return
				}
				require.Equal(t, tc.wantStatus, rec.Code)
				require.Contains(t, rec.Body.String(), "upstream says no")
				if tc.clientStream {
					require.NotContains(t, rec.Body.String(), "[DONE]")
					require.NotContains(t, rec.Body.String(), "response.completed")
					return
				}
				require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
				require.Equal(t, "upstream says no", gjson.Get(rec.Body.String(), "error.message").String())
			})
		}
	}
}
