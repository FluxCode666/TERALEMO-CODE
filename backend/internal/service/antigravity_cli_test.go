//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// macOS 的头部取自 agy 1.6.4 的实际请求；Linux 与 Windows 只核对了同版本二进制内嵌的 Go 版本串，
// Windows 头部据此拼出，未实际抓包。
func TestIsAntigravityCLIRequest(t *testing.T) {
	const (
		genaiUA   = "google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699 +0066243b49 X:fieldtrack,boringcrypto,nogolistexportnewformat,noruntimecgopurego"
		genaiWin  = "google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699 +0066243b49 X:boringcrypto,nogolistexportnewformat,noruntimecgopurego"
		publicSDK = "google-genai-sdk/1.85.0 gl-go/go1.27.4 X:fieldtrack"
	)
	newReq := func(ua, apiClient string) http.Header {
		h := http.Header{}
		if ua != "" {
			h.Set("User-Agent", ua)
		}
		if apiClient != "" {
			h.Set("X-Goog-Api-Client", apiClient)
		}
		return h
	}

	for _, tc := range []struct {
		name      string
		header    http.Header
		wantMatch bool
	}{
		{"agy macOS/Linux", newReq(genaiUA, genaiUA), true},
		{"agy Windows", newReq(genaiWin, genaiWin), true},
		{"agy 未来版本与新 SDK 版本", newReq("google-genai-sdk/2.0.0 gl-go/go1.30-20270101-RC00 cl/2000000000 +abcdef0123", "google-genai-sdk/2.0.0 gl-go/go1.30-20270101-RC00 cl/2000000000 +abcdef0123"), true},
		{"公开 Go 工具链的 genai SDK", newReq(publicSDK, publicSDK), false},
		{"仅有 User-Agent 匹配", newReq(genaiUA, ""), false},
		{"仅有 X-Goog-Api-Client 匹配", newReq("curl/8.7.1", genaiUA), false},
		{"伪造 User-Agent，但 X-Goog-Api-Client 为公开 SDK", newReq(genaiUA, publicSDK), false},
		{"Gemini CLI（Node SDK）", newReq("GeminiCLI/0.11.0/gemini-2.5-pro (darwin; arm64) google-genai-sdk/1.25.0 gl-node/22.17.0", ""), false},
		{"google-genai-sdk 不带 cl 编号但不以空格收尾", newReq("google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699X", "google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699X"), false},
		{"空请求头", newReq("", ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantMatch, IsAntigravityCLIRequest(tc.header))
		})
	}
}

func TestGroupRestrictsToAntigravityCLI(t *testing.T) {
	require.False(t, (*Group)(nil).RestrictsToAntigravityCLI())
	require.False(t, (&Group{Platform: PlatformGemini}).RestrictsToAntigravityCLI())
	require.False(t, (&Group{Platform: PlatformAntigravity, AntigravityCLIOnly: true}).RestrictsToAntigravityCLI())
	require.True(t, (&Group{Platform: PlatformGemini, AntigravityCLIOnly: true}).RestrictsToAntigravityCLI())
}
