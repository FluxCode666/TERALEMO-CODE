//go:build unit

package service

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGeminiProjectOwnership(t *testing.T) {
	account := &Account{Platform: PlatformGemini, Credentials: map[string]any{}}
	owner := WithGeminiProjectKey(t.Context(), 42)
	require.True(t, geminiProjectAllowsKey(owner, account))
	require.False(t, account.AllowsGeminiProjectKey(42, true))
	for _, value := range []any{"42", float64(42), int64(42)} {
		account.Credentials[geminiProjectOwnerCredential] = value
		require.NoError(t, validateAccountCredentials(account.Credentials))
		require.True(t, geminiProjectAllowsKey(owner, account))
		require.True(t, account.AllowsGeminiProjectKey(42, true))
		require.False(t, geminiProjectAllowsKey(t.Context(), account))
		require.False(t, geminiProjectAllowsKey(WithGeminiProjectKey(t.Context(), 43), account))
	}
	for _, value := range []any{nil, "", "0", -1, "042", "invalid", "9223372036854775808", 42.5, float64(1 << 53)} {
		account.Credentials[geminiProjectOwnerCredential] = value
		require.Error(t, validateAccountCredentials(account.Credentials))
		require.False(t, geminiProjectAllowsKey(owner, account))
	}
}

func TestIsGeminiAIStudioAccount(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    bool
	}{
		{
			name:    "nil account",
			account: nil,
			want:    false,
		},
		{
			name:    "non-gemini platform",
			account: &Account{Platform: PlatformAntigravity, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k"}},
			want:    false,
		},
		{
			name:    "gemini api key with key",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "AIza-test"}},
			want:    true,
		},
		{
			name:    "gemini api key missing key",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{}},
			want:    false,
		},
		{
			name:    "gemini ai studio oauth without project_id",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "tok"}},
			want:    true,
		},
		{
			name:    "gemini ai studio oauth explicit oauth_type",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeOAuth, Credentials: map[string]any{"project_id": "p", "oauth_type": "ai_studio"}},
			want:    true,
		},
		{
			name:    "gemini code assist oauth excluded",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeOAuth, Credentials: map[string]any{"project_id": "proj-1", "oauth_type": "code_assist"}},
			want:    false,
		},
		{
			name:    "vertex service account excluded",
			account: &Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: map[string]any{"project_id": "p"}},
			want:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, IsGeminiAIStudioAccount(tc.account))
		})
	}
}

func TestBuildGeminiAIStudioPathURL(t *testing.T) {
	u, err := BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com/", "/v1beta/interactions/v1_abc/cancel", nil)
	require.NoError(t, err)
	require.Equal(t, "https://generativelanguage.googleapis.com/v1beta/interactions/v1_abc/cancel", u)

	q := url.Values{"alt": []string{"media"}}
	u2, err := BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com", "/v1beta/files/abc123:download", q)
	require.NoError(t, err)
	require.Equal(t, "https://generativelanguage.googleapis.com/v1beta/files/abc123:download?alt=media", u2)

	u3, err := BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com", "/upload/v1beta/files", nil)
	require.NoError(t, err)
	require.Equal(t, "https://generativelanguage.googleapis.com/upload/v1beta/files", u3)

	// Path traversal and unexpected prefix must be rejected.
	_, err = BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com", "/v1beta/files/../secret", nil)
	require.Error(t, err)

	_, err = BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com", "/v1/models", nil)
	require.Error(t, err)

	_, err = BuildGeminiAIStudioPathURL("https://generativelanguage.googleapis.com", "/v1beta/files/a:b:c", nil)
	require.Error(t, err)
}

func TestIsSafeGeminiRelativeFilePath(t *testing.T) {
	require.True(t, IsSafeGeminiRelativeFilePath("results.csv"))
	require.True(t, IsSafeGeminiRelativeFilePath("/dir/sub/report_1.json"))
	require.False(t, IsSafeGeminiRelativeFilePath(""))
	require.False(t, IsSafeGeminiRelativeFilePath("../etc/passwd"))
	require.False(t, IsSafeGeminiRelativeFilePath("a//b"))
	require.False(t, IsSafeGeminiRelativeFilePath(`a\b`))
}

func TestForwardGeminiAIStudioClientHeaders(t *testing.T) {
	src := http.Header{}
	src.Set("Api-Revision", "2026-10")
	src.Set("Content-Type", "application/json")
	src.Set("Accept", "text/event-stream")
	src.Set("X-Goog-Upload-Protocol", "resumable")
	src.Set("X-Goog-Upload-Command", "start")
	src.Set("x-goog-api-key", "client-secret")
	src.Set("Authorization", "Bearer client-secret")
	src.Set("x-goog-user-project", "evil-project")

	dst := ForwardGeminiAIStudioClientHeaders(src)
	require.Equal(t, "2026-10", dst.Get("Api-Revision"))
	require.Equal(t, "application/json", dst.Get("Content-Type"))
	require.Equal(t, "text/event-stream", dst.Get("Accept"))
	require.Equal(t, "resumable", dst.Get("X-Goog-Upload-Protocol"))
	require.Equal(t, "start", dst.Get("X-Goog-Upload-Command"))
	require.Empty(t, dst.Get("x-goog-api-key"))
	require.Empty(t, dst.Get("Authorization"))
	require.Empty(t, dst.Get("x-goog-user-project"))
}

func TestResolveGatewayPublicOrigin(t *testing.T) {
	gin.SetMode(gin.TestMode)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "http://internal:8080/v1beta/interactions", nil)
	c.Request.Host = "api.example.com"
	c.Request.Header.Set("X-Forwarded-Proto", "https")
	c.Request.Header.Set("X-Forwarded-Host", "public.example.com, proxy.internal")
	require.Equal(t, "https://public.example.com", ResolveGatewayPublicOrigin(c))

	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest(http.MethodGet, "https://direct.example.com/v1beta/files/a", nil)
	c2.Request.Host = "direct.example.com"
	c2.Request.TLS = &tls.ConnectionState{}
	require.Equal(t, "https://direct.example.com", ResolveGatewayPublicOrigin(c2))
}
