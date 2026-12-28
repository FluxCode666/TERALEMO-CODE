//go:build unit

package service

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClientFingerprintFromHeaders_ExtractsAllFields(t *testing.T) {
	h := http.Header{}
	h.Set("X-Stainless-Lang", "js")
	h.Set("X-Stainless-Package-Version", "0.60.0")
	h.Set("X-Stainless-OS", "MacOS")
	h.Set("X-Stainless-Arch", "arm64")
	h.Set("X-Stainless-Runtime", "node")
	h.Set("X-Stainless-Runtime-Version", "v22.14.0")
	h.Set("X-App", "cli")
	h.Set("Originator", "codex_cli_rs")
	h.Set("Version", "0.88.0")
	h.Set("Anthropic-Beta", "claude-code-20250219,oauth-2025-04-20")
	h.Set("Anthropic-Version", "2023-06-01")
	h.Set("OpenAI-Beta", "responses=v1")

	fp := ClientFingerprintFromHeaders(h)
	require.NotNil(t, fp)
	require.Equal(t, "js", fp.SDKLang)
	require.Equal(t, "0.60.0", fp.SDKVersion)
	require.Equal(t, "MacOS", fp.OS)
	require.Equal(t, "arm64", fp.Arch)
	require.Equal(t, "node", fp.Runtime)
	require.Equal(t, "v22.14.0", fp.RuntimeVersion)
	require.Equal(t, "cli", fp.XApp)
	require.Equal(t, "codex_cli_rs", fp.Originator)
	require.Equal(t, "0.88.0", fp.ClientVersion)
	require.Equal(t, "claude-code-20250219,oauth-2025-04-20", fp.AnthropicBeta)
	require.Equal(t, "2023-06-01", fp.AnthropicVersion)
	require.Equal(t, "responses=v1", fp.OpenAIBeta)
	require.Empty(t, fp.DeviceID)
}

func TestClientFingerprintFromHeaders_EmptyWhenNoKnownHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("User-Agent", "curl/8.0")
	h.Set("Authorization", "Bearer secret")
	require.Nil(t, ClientFingerprintFromHeaders(h))
}

func TestClientFingerprintFromHeaders_DropsControlCharsAndTruncates(t *testing.T) {
	h := http.Header{}
	h.Set("X-Stainless-Lang", "js\x00evil")
	h.Set("Originator", "  codex_cli_rs  ")
	h.Set("X-Stainless-OS", strings.Repeat("a", maxClientFingerprintValueLength+50))
	h.Set("Anthropic-Beta", strings.Repeat("b", maxClientFingerprintBetaLength+50))

	fp := ClientFingerprintFromHeaders(h)
	require.NotNil(t, fp)
	require.Empty(t, fp.SDKLang, "value with control char must be dropped")
	require.Equal(t, "codex_cli_rs", fp.Originator)
	require.Len(t, []rune(fp.OS), maxClientFingerprintValueLength)
	require.Len(t, []rune(fp.AnthropicBeta), maxClientFingerprintBetaLength)
}

func TestClientFingerprintEncode_DeterministicAndContentAddressed(t *testing.T) {
	a := &ClientFingerprint{XApp: "cli", SDKLang: "js"}
	b := &ClientFingerprint{SDKLang: "js", XApp: "cli"}
	c := &ClientFingerprint{XApp: "cli", SDKLang: "js", OS: "MacOS"}

	idA, payloadA, err := a.Encode()
	require.NoError(t, err)
	idB, payloadB, err := b.Encode()
	require.NoError(t, err)
	idC, _, err := c.Encode()
	require.NoError(t, err)

	require.Equal(t, idA, idB)
	require.Equal(t, string(payloadA), string(payloadB))
	require.NotEqual(t, idA, idC)
	require.NotZero(t, idA)
	require.JSONEq(t, `{"x_app":"cli","sdk_lang":"js"}`, string(payloadA))
}

func TestWithClientFingerprintAndDeviceID(t *testing.T) {
	ctx := context.Background()
	require.Nil(t, ClientFingerprintFromContext(ctx))

	ctx = WithClientFingerprint(ctx, nil)
	require.Nil(t, ClientFingerprintFromContext(ctx))

	base := &ClientFingerprint{XApp: "cli"}
	ctx = WithClientFingerprint(ctx, base)
	require.Equal(t, base, ClientFingerprintFromContext(ctx))

	// 设备 ID 解析自 metadata.user_id，补进已有指纹且不改动原对象。
	ctx = WithClientDeviceID(ctx, `{"device_id":"dev-123","account_uuid":"acc","session_id":"sess"}`)
	fp := ClientFingerprintFromContext(ctx)
	require.Equal(t, "cli", fp.XApp)
	require.Equal(t, "dev-123", fp.DeviceID)
	require.Empty(t, base.DeviceID, "original fingerprint must not be mutated")

	// 无法解析的 metadata.user_id 不影响已有指纹。
	ctx = WithClientDeviceID(ctx, "not-a-user-id")
	require.Equal(t, "dev-123", ClientFingerprintFromContext(ctx).DeviceID)

	// 空上下文也能单独记录设备 ID。
	deviceOnly := WithClientDeviceID(context.Background(), "user_"+strings.Repeat("a", 64)+"_account__session_11111111-2222-3333-4444-555555555555")
	require.NotNil(t, ClientFingerprintFromContext(deviceOnly))
	require.Equal(t, strings.Repeat("a", 64), ClientFingerprintFromContext(deviceOnly).DeviceID)
}
