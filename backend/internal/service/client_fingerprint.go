package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const (
	maxClientFingerprintValueLength = 256
	// anthropic-beta 会列出客户端启用的全部特性，单独放宽。
	maxClientFingerprintBetaLength = 1024
)

// ClientFingerprint 是下游客户端随请求自报的环境与身份信息，仅供管理端分析。
// 所有字段都由客户端控制、可以伪造，不得用于鉴权、计费或调度。
// User-Agent 与 IP 已是 usage_logs 的独立列，不在此重复。
//
// 字段的 JSON 名即 client_fingerprints.fingerprint 的键；ID 由 JSON 内容派生，
// 因此新增字段必须带 omitempty，以免改变既有指纹的 ID。
type ClientFingerprint struct {
	// X-Stainless-*：官方 SDK 自报的语言、版本与系统环境。
	SDKLang        string `json:"sdk_lang,omitempty"`
	SDKVersion     string `json:"sdk_version,omitempty"`
	OS             string `json:"os,omitempty"`
	Arch           string `json:"arch,omitempty"`
	Runtime        string `json:"runtime,omitempty"`
	RuntimeVersion string `json:"runtime_version,omitempty"`

	// 客户端身份头：Claude Code 发 X-App，Codex 发 originator / version。
	XApp          string `json:"x_app,omitempty"`
	Originator    string `json:"originator,omitempty"`
	ClientVersion string `json:"client_version,omitempty"`

	// 协议特性头。
	AnthropicBeta    string `json:"anthropic_beta,omitempty"`
	AnthropicVersion string `json:"anthropic_version,omitempty"`
	OpenAIBeta       string `json:"openai_beta,omitempty"`

	// DeviceID 取自 Claude Code 请求体的 metadata.user_id。
	DeviceID string `json:"device_id,omitempty"`
}

// ClientFingerprintFromHeaders 从入站请求头提取指纹；没有任何可识别信息时返回 nil。
func ClientFingerprintFromHeaders(h http.Header) *ClientFingerprint {
	value := func(name string, limit int) string {
		return sanitizeClientFingerprintValue(strings.Join(h.Values(name), ","), limit)
	}
	fp := ClientFingerprint{
		SDKLang:          value("X-Stainless-Lang", maxClientFingerprintValueLength),
		SDKVersion:       value("X-Stainless-Package-Version", maxClientFingerprintValueLength),
		OS:               value("X-Stainless-OS", maxClientFingerprintValueLength),
		Arch:             value("X-Stainless-Arch", maxClientFingerprintValueLength),
		Runtime:          value("X-Stainless-Runtime", maxClientFingerprintValueLength),
		RuntimeVersion:   value("X-Stainless-Runtime-Version", maxClientFingerprintValueLength),
		XApp:             value("X-App", maxClientFingerprintValueLength),
		Originator:       value("Originator", maxClientFingerprintValueLength),
		ClientVersion:    value("Version", maxClientFingerprintValueLength),
		AnthropicBeta:    value("Anthropic-Beta", maxClientFingerprintBetaLength),
		AnthropicVersion: value("Anthropic-Version", maxClientFingerprintValueLength),
		OpenAIBeta:       value("OpenAI-Beta", maxClientFingerprintBetaLength),
	}
	if fp == (ClientFingerprint{}) {
		return nil
	}
	return &fp
}

// WithClientFingerprint 把指纹写入 context；nil 时原样返回。
func WithClientFingerprint(ctx context.Context, fp *ClientFingerprint) context.Context {
	if fp == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.ClientFingerprint, fp)
}

// ClientFingerprintFromContext 返回当前请求的指纹。返回值在请求间共享，调用方不得修改。
func ClientFingerprintFromContext(ctx context.Context) *ClientFingerprint {
	if ctx == nil {
		return nil
	}
	fp, _ := ctx.Value(ctxkey.ClientFingerprint).(*ClientFingerprint)
	return fp
}

// WithClientDeviceID 从 metadata.user_id 解析设备 ID 并补进当前请求的指纹。
func WithClientDeviceID(ctx context.Context, metadataUserID string) context.Context {
	parsed := ParseMetadataUserID(metadataUserID)
	if parsed == nil {
		return ctx
	}
	deviceID := sanitizeClientFingerprintValue(parsed.DeviceID, maxClientFingerprintValueLength)
	if deviceID == "" {
		return ctx
	}
	var fp ClientFingerprint
	if current := ClientFingerprintFromContext(ctx); current != nil {
		fp = *current
	}
	fp.DeviceID = deviceID
	return WithClientFingerprint(ctx, &fp)
}

// Encode 返回指纹的规范 JSON 及由其内容派生的 ID。相同内容在任何实例上得到相同 ID，
// 写用量行时无需先查字典表。
func (fp *ClientFingerprint) Encode() (id int64, payload []byte, err error) {
	payload, err = json.Marshal(fp)
	if err != nil {
		return 0, nil, err
	}
	sum := sha256.Sum256(payload)
	return int64(binary.BigEndian.Uint64(sum[:8])), payload, nil
}

// sanitizeClientFingerprintValue 丢弃含控制字符的值（JSONB 不接受 NUL），并按字符数截断。
func sanitizeClientFingerprintValue(raw string, limit int) string {
	value := strings.TrimSpace(strings.ToValidUTF8(raw, ""))
	if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	if utf8.RuneCountInString(value) > limit {
		value = string([]rune(value)[:limit])
	}
	return value
}
