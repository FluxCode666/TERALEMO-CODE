//go:build unit

package service

import (
	"net/http"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestNewGeminiAPIResourcePublicID(t *testing.T) {
	cases := map[string]string{
		GeminiResourceTypeFile:          `^[a-z0-9]{32}$`,
		GeminiResourceTypeInteraction:   `^v1_[a-z0-9]{32}$`,
		GeminiResourceTypeVoice:         `^voice_[a-z0-9]{24}$`,
		GeminiResourceTypeAgent:         `^agt_[a-z0-9]{24}$`,
		GeminiResourceTypeAgentTemplate: `^tpl_[a-z0-9]{24}$`,
		GeminiResourceTypeEnvironment:   `^env_[a-z0-9]{24}$`,
		GeminiResourceTypeCredential:    `^cred_[a-z0-9]{24}$`,
		GeminiResourceTypeTrigger:       `^trg_[a-z0-9]{24}$`,
		GeminiResourceTypeWebhook:       `^whk_[a-z0-9]{24}$`,
	}
	for resourceType, pattern := range cases {
		t.Run(resourceType, func(t *testing.T) {
			first, err := NewGeminiAPIResourcePublicID(resourceType)
			require.NoError(t, err)
			require.Regexp(t, pattern, first)
			require.True(t, IsValidGeminiResourceID(first))

			second, err := NewGeminiAPIResourcePublicID(resourceType)
			require.NoError(t, err)
			require.NotEqual(t, first, second)
		})
	}

	for _, unknown := range []string{"", "files", GeminiUploadSessionTypeEnvironmentFile} {
		id, err := NewGeminiAPIResourcePublicID(unknown)
		require.Error(t, err)
		require.Empty(t, id)
	}
}

func TestNewGeminiAPIResourcePublicID_NormalizesAsClientReference(t *testing.T) {
	fileID, err := NewGeminiAPIResourcePublicID(GeminiResourceTypeFile)
	require.NoError(t, err)
	got, ok := NormalizeGeminiFileID("files/" + fileID)
	require.True(t, ok)
	require.Equal(t, fileID, got)

	voiceID, err := NewGeminiAPIResourcePublicID(GeminiResourceTypeVoice)
	require.NoError(t, err)
	got, ok = NormalizeGeminiVoiceID("voices/" + voiceID)
	require.True(t, ok)
	require.Equal(t, voiceID, got)
}

func TestNewGeminiUploadSessionToken(t *testing.T) {
	first, err := NewGeminiUploadSessionToken()
	require.NoError(t, err)
	require.Regexp(t, `^[a-z0-9]{40}$`, first)
	second, err := NewGeminiUploadSessionToken()
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

func TestNormalizeGeminiFileID(t *testing.T) {
	max := strings.Repeat("a", 40)
	for raw, want := range map[string]string{
		"abc123":        "abc123",
		"files/abc-123": "abc-123",
		" files/a ":     "a",
		max:             max,
	} {
		got, ok := NormalizeGeminiFileID(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got)
	}
	for _, raw := range []string{
		"", "files/", "-abc", "abc-", "ABC", "a_b", "a.b", "a/b", "files/files/abc", "files/../abc", "abc\nx", max + "a",
	} {
		got, ok := NormalizeGeminiFileID(raw)
		require.False(t, ok, raw)
		require.Empty(t, got)
	}
}

func TestNormalizeGeminiVoiceID(t *testing.T) {
	max := strings.Repeat("V", 128)
	for raw, want := range map[string]string{
		"Kore":             "Kore",
		"voices/voice_abc": "voice_abc",
		"en-US.Studio-1":   "en-US.Studio-1",
		max:                max,
	} {
		got, ok := NormalizeGeminiVoiceID(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got)
	}
	for _, raw := range []string{"", "voices/", "..", "_x", "a/b", "voices/../x", "a b", "a%2fb", max + "V"} {
		_, ok := NormalizeGeminiVoiceID(raw)
		require.False(t, ok, raw)
	}
}

func TestIsValidGeminiResourceID(t *testing.T) {
	for _, id := range []string{"a", "env_abc", "v1_ABC-d.e", "...", strings.Repeat("a", 128)} {
		require.True(t, IsValidGeminiResourceID(id), id)
	}
	for _, id := range []string{"", ".", "..", "a/b", "a b", "a?b", "a%2e", "a\n", "é", strings.Repeat("a", 129)} {
		require.False(t, IsValidGeminiResourceID(id), id)
	}
}

func TestGeminiInteractionUsageRequestID_FitsUsageLogColumn(t *testing.T) {
	id, err := NewGeminiAPIResourcePublicID(GeminiResourceTypeInteraction)
	require.NoError(t, err)
	requestID := GeminiInteractionUsageRequestID(id)
	require.Equal(t, "ginter:"+id, requestID)
	require.Len(t, requestID, 42)
}

func TestGeminiAPIResourceErrors(t *testing.T) {
	require.Equal(t, http.StatusNotFound, infraerrors.Code(ErrGeminiAPIResourceNotFound))
	require.Equal(t, "GEMINI_API_RESOURCE_NOT_FOUND", infraerrors.Reason(ErrGeminiAPIResourceNotFound))
	require.Equal(t, http.StatusConflict, infraerrors.Code(ErrGeminiAPIResourceExists))
	require.Equal(t, "GEMINI_API_RESOURCE_EXISTS", infraerrors.Reason(ErrGeminiAPIResourceExists))
	require.Equal(t, http.StatusNotFound, infraerrors.Code(ErrGeminiUploadSessionNotFound))
	require.Equal(t, "GEMINI_UPLOAD_SESSION_NOT_FOUND", infraerrors.Reason(ErrGeminiUploadSessionNotFound))
}
