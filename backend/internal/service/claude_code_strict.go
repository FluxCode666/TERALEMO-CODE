package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/tidwall/gjson"
)

// Claude Code 严格校验：分组同时开启 claude_code_only 与 claude_code_strict 时，在
// ClaudeCodeValidator 之上追加的检查，因此开启后只会更严，不会放行原本被拒的请求。
//
// 规则取自真实客户端（2.1.206 / 2.1.239 / 2.1.299 / 2.1.337）的请求，覆盖主对话、子代理、
// 压缩、标题、WebSearch/WebFetch、auto 模式分类器、切换模型探测与 count_tokens。
// 刻意不检查工具清单：Explore 子代理、--disallowedTools、--tools "" 都会合法地缺少 Edit 等工具。
//
// 这是特征识别而非程序鉴真：完整复制全部特征的第三方客户端仍会通过。
const (
	claudeCodeStrictReasonNotClaudeCode  = "not_claude_code"
	claudeCodeStrictReasonUserAgent      = "invalid_user_agent"
	claudeCodeStrictReasonXApp           = "invalid_x_app"
	claudeCodeStrictReasonStainless      = "invalid_stainless_headers"
	claudeCodeStrictReasonSessionHeader  = "invalid_session_header"
	claudeCodeStrictReasonBeta           = "missing_claude_code_beta"
	claudeCodeStrictReasonUserID         = "invalid_user_id"
	claudeCodeStrictReasonSession        = "session_mismatch"
	claudeCodeStrictReasonToolShape      = "openai_tool_shape"
	claudeCodeStrictReasonHarness        = "third_party_harness"
	claudeCodeStrictReasonBillingVersion = "billing_version_mismatch"
	claudeCodeStrictReasonIdentity       = "missing_official_identity"
)

var (
	claudeCodeStrictUAPattern      = regexp.MustCompile(`^claude-cli/(\d+\.\d+\.\d+) \(external, [A-Za-z0-9_-]+(?:, .+)?\)$`)
	claudeCodeStrictUUIDPattern    = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	claudeCodeStrictDevicePattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	claudeCodeStrictBillingPattern = regexp.MustCompile(`^x-anthropic-billing-header: cc_version=(\d+\.\d+\.\d+)(?:\.([0-9a-f]{3}))?;`)

	claudeCodeStrictIdentityPrefixes = []string{
		"You are Claude Code, Anthropic's official CLI for Claude",
		"You are a Claude agent, built on Anthropic's Claude Agent SDK",
	}

	// 会借用 Claude Code 请求头与身份行、但随后仍带自身提示词的第三方客户端。
	claudeCodeStrictHarnessPrefixes = []string{
		"You are omp",
		"You are a coding assistant running inside pi",
	}
)

// claudeCodeStrictRejectReason 返回严格校验的拒绝原因，空串表示通过。
func claudeCodeStrictRejectReason(r *http.Request, body []byte) string {
	ua := claudeCodeStrictUAPattern.FindStringSubmatch(r.Header.Get("User-Agent"))
	if ua == nil {
		return claudeCodeStrictReasonUserAgent
	}
	if xApp := r.Header.Get("X-App"); xApp != "cli" && xApp != "cli-bg" {
		return claudeCodeStrictReasonXApp
	}
	if r.Header.Get("X-Stainless-Lang") != "js" ||
		r.Header.Get("X-Stainless-Runtime") == "" ||
		r.Header.Get("X-Stainless-Package-Version") == "" ||
		r.Header.Get("anthropic-version") == "" {
		return claudeCodeStrictReasonStainless
	}
	// 该请求头自 2.1.86 起提供，更早的客户端无法通过严格校验。
	session := r.Header.Get(claudeCodeSessionHeader)
	if !claudeCodeStrictUUIDPattern.MatchString(session) {
		return claudeCodeStrictReasonSessionHeader
	}

	betas := strings.Join(r.Header.Values("anthropic-beta"), ",")
	hasCodeBeta := anthropicBetaTokensContains(betas, claude.BetaClaudeCode)
	if isMessagesCountTokensPath(r.URL.Path) {
		// count_tokens 不携带 metadata，system 也常为空，只能校验请求头。
		if !hasCodeBeta && !anthropicBetaTokensContains(betas, claude.BetaTokenCounting) {
			return claudeCodeStrictReasonBeta
		}
		return ""
	}
	// 官方客户端只在 haiku 的非主对话请求（标题、压缩、切换模型探测等）上省略该 beta。
	if !hasCodeBeta && !strings.Contains(strings.ToLower(gjson.GetBytes(body, "model").String()), "haiku") {
		return claudeCodeStrictReasonBeta
	}

	rawUserID := gjson.GetBytes(body, "metadata.user_id").String()
	userID := ParseMetadataUserID(rawUserID)
	if userID == nil || !claudeCodeStrictDevicePattern.MatchString(userID.DeviceID) {
		return claudeCodeStrictReasonUserID
	}
	if !strings.EqualFold(session, userID.SessionID) &&
		(!userID.IsNewFormat || !strings.EqualFold(session, gjson.Get(rawUserID, "parent_session_id").String())) {
		return claudeCodeStrictReasonSession
	}

	if gjson.GetBytes(body, `tools.#(type=="function")`).Exists() {
		return claudeCodeStrictReasonToolShape
	}
	return claudeCodeStrictSystemRejectReason(body, ua[1])
}

func claudeCodeStrictSystemRejectReason(body []byte, uaVersion string) string {
	system := gjson.GetBytes(body, "system")
	// 额度与 API Key 探测（max_tokens=1）不带 system；只换得 1 个输出 token，不要求身份。
	if !system.Exists() && gjson.GetBytes(body, "max_tokens").Int() == 1 {
		return ""
	}

	official := false
	for _, block := range system.Array() {
		text := strings.TrimSpace(block.Get("text").String())
		if hasAnyPrefix(text, claudeCodeStrictHarnessPrefixes) {
			return claudeCodeStrictReasonHarness
		}
		if hasAnyPrefix(text, claudeCodeStrictIdentityPrefixes) {
			official = true
			continue
		}
		billing := claudeCodeStrictBillingPattern.FindStringSubmatch(text)
		if billing == nil {
			continue
		}
		if billing[1] != uaVersion {
			return claudeCodeStrictReasonBillingVersion
		}
		// auto 模式分类器等内部请求没有身份行，改用计费块指纹证明来源。指纹不匹配不作为
		// 拒绝依据：客户端计算指纹后，首条用户消息仍可能被插入 system-reminder 或被压缩改写。
		if !official && claudeCodeFingerprintMatches(body, billing[1], billing[2]) {
			official = true
		}
	}
	if !official {
		return claudeCodeStrictReasonIdentity
	}
	return ""
}

// claudeCodeFingerprintMatches 判断指纹是否与首条用户消息的任一文本块一致。
func claudeCodeFingerprintMatches(body []byte, version, fingerprint string) bool {
	if fingerprint == "" {
		return false
	}
	content := gjson.GetBytes(body, `messages.#(role=="user").content`)
	if content.Type == gjson.String {
		return claudeCodeTextFingerprint(content.String(), version) == fingerprint
	}
	for _, block := range content.Array() {
		if block.Get("type").String() == "text" &&
			claudeCodeTextFingerprint(block.Get("text").String(), version) == fingerprint {
			return true
		}
	}
	return false
}

// claudeCodeTextFingerprint 按官方客户端的 JavaScript 语义取第 4、7、20 个 UTF-16 码元。
// computeClaudeCodeFingerprint 按字节取，遇到中文等非 ASCII 文本时结果不同，不能用于校验。
func claudeCodeTextFingerprint(text, version string) string {
	units := utf16.Encode([]rune(text))
	chars := make([]rune, 0, 3)
	for _, i := range []int{4, 7, 20} {
		if i < len(units) {
			chars = append(chars, utf16.Decode(units[i:i+1])...)
		} else {
			chars = append(chars, '0')
		}
	}
	sum := sha256.Sum256([]byte(fingerprintSalt + string(chars) + version))
	return hex.EncodeToString(sum[:])[:3]
}

func hasAnyPrefix(text string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// WithClaudeCodeStrictCheck 执行严格校验并把结果写入 context，供分组解析时读取。
// 结果与分组无关：降级链上的任一分组都可能开启严格校验。
func WithClaudeCodeStrictCheck(ctx context.Context, r *http.Request, body []byte) context.Context {
	return context.WithValue(ctx, ctxkey.ClaudeCodeStrictRejectReason, claudeCodeStrictRejectReason(r, body))
}

// ClaudeCodeClientRejectReason 返回分组的 Claude Code 客户端限制拒绝本次请求的原因，
// 空串表示允许。Claude Desktop 视为官方客户端；未执行过校验的请求按非 Claude Code 处理。
func ClaudeCodeClientRejectReason(ctx context.Context, group *Group) string {
	if group == nil || !group.ClaudeCodeOnly || isClaudeDesktopDirectRequestContext(ctx) {
		return ""
	}
	if !IsClaudeCodeClient(ctx) {
		return claudeCodeStrictReasonNotClaudeCode
	}
	if !group.ClaudeCodeStrict {
		return ""
	}
	reason, ok := ctx.Value(ctxkey.ClaudeCodeStrictRejectReason).(string)
	if !ok {
		return claudeCodeStrictReasonNotClaudeCode
	}
	return reason
}
