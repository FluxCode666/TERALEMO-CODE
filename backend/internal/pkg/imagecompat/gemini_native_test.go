//go:build unit

package imagecompat

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeGeminiImageTier(t *testing.T) {
	for _, tc := range []struct {
		model, size, tier string
		ok                bool
	}{
		{"gemini-2.5-flash-image", "", "1K", true},
		{"gemini-2.5-flash-image", "1K", "1K", true},
		{"gemini-2.5-flash-image", "2K", "", false},
		{"models/gemini-3-pro-image-preview", "4K", "4K", true},
		{"gemini-3-pro-image-preview", "2k", "2K", true},
		{"gemini-3.1-flash-image-preview", "4K", "4K", true},
		{"gemini-3-pro-image-preview", "8K", "", false},
	} {
		tier, err := NativeGeminiImageTier(tc.model, tc.size)
		require.Equal(t, tc.ok, err == nil, "%s %s: %v", tc.model, tc.size, err)
		require.Equal(t, tc.tier, tier)
		if err != nil {
			require.Equal(t, http.StatusBadRequest, err.HTTPStatus)
		}
	}
	tier, err := NativeImagenTier("imagen-4.0-generate-001", "2K")
	require.Nil(t, err)
	require.Equal(t, "2K", tier)
	_, err = NativeImagenTier("imagen-4.0-fast-generate-001", "2K")
	require.NotNil(t, err)
	tier, err = NativeImagenTier("imagen-4.0-fast-generate-001", "")
	require.Nil(t, err)
	require.Equal(t, "1K", tier)
}

func TestConvertNativeUpstreamError(t *testing.T) {
	echoed := ConvertNativeUpstreamError(400, []byte(`{"error":{"code":400,"message":"Unknown name \"api_key\" at 'generation_config': billing quota location is not supported","status":"INVALID_ARGUMENT"}}`))
	require.False(t, echoed.Retryable)
	require.Equal(t, http.StatusBadRequest, echoed.HTTPStatus)
	require.Equal(t, "upstream_invalid_request", echoed.Code)

	invalidKey := ConvertNativeUpstreamError(400, []byte(`{"error":{"code":400,"message":"API key not valid","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`))
	require.True(t, invalidKey.Retryable)
	require.Equal(t, "upstream_auth_failed", invalidKey.Code)

	region := ConvertNativeUpstreamError(400, []byte(`{"error":{"code":400,"message":"User location is not supported","status":"FAILED_PRECONDITION"}}`))
	require.True(t, region.Retryable)
	require.Equal(t, "upstream_account_unavailable", region.Code)

	limited := ConvertNativeUpstreamError(429, []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`))
	require.True(t, limited.Retryable)
	require.Equal(t, http.StatusTooManyRequests, limited.HTTPStatus)
}
