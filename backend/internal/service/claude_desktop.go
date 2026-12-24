package service

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/tidwall/gjson"
)

// Claude Desktop 的对话、Cowork 与子代理都由它拉起的 Claude Code 发出，按 Claude Code 校验即可。
// 但第三方网关模式下，主进程还会绕过 Claude Code 直接发两种请求：连接测试与生成会话标题。
// 它们没有 claude-cli UA、会话头和 metadata，只能按固定的请求形态识别（取自 4.4212.0）。
// 不能只凭 UA 放行，否则任何客户端改个 UA 就能绕过分组限制。
const (
	claudeDesktopTitleSystem       = "You write short session titles. Reply with only the tagged fields the prompt asks for."
	claudeDesktopTitlePromptPrefix = "You are coming up with a succinct title "
	claudeDesktopTitleMaxTokens    = 200
)

var claudeDesktopUAPattern = regexp.MustCompile(`^Mozilla/5\.0 \(.+\) .*\bClaude/\d+\.\d+\.\d+ .*\bElectron/\d+\.\d+\.\d+\b`)

func isClaudeDesktopDirectRequest(r *http.Request, body []byte) bool {
	if !claudeDesktopUAPattern.MatchString(r.Header.Get("User-Agent")) || r.Header.Get("anthropic-version") == "" {
		return false
	}

	onlyKnownFields := true
	gjson.ParseBytes(body).ForEach(func(key, _ gjson.Result) bool {
		switch key.String() {
		case "model", "max_tokens", "messages", "system":
		default:
			onlyKnownFields = false
		}
		return onlyKnownFields
	})
	messages := gjson.GetBytes(body, "messages").Array()
	if !onlyKnownFields || len(messages) != 1 || messages[0].Get("role").String() != "user" {
		return false
	}
	content := messages[0].Get("content")
	if content.Type != gjson.String {
		return false
	}

	maxTokens := gjson.GetBytes(body, "max_tokens").Int()
	system := gjson.GetBytes(body, "system")
	if !system.Exists() {
		return maxTokens == 1 && content.String() == "."
	}
	return system.String() == claudeDesktopTitleSystem &&
		maxTokens > 0 && maxTokens <= claudeDesktopTitleMaxTokens &&
		strings.HasPrefix(content.String(), claudeDesktopTitlePromptPrefix)
}

// WithClaudeDesktopDirectCheck 识别 Claude Desktop 主进程直接发出的请求并写入 context。
// 刻意不复用 IsClaudeCodeClient：该标识还决定 OAuth 账号是否跳过 Claude Code 伪装以及是否检查
// CLI 版本，而这类请求并不具备 Claude Code 的请求特征。
func WithClaudeDesktopDirectCheck(ctx context.Context, r *http.Request, body []byte) context.Context {
	if !isClaudeDesktopDirectRequest(r, body) {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.IsClaudeDesktopDirectRequest, true)
}

func isClaudeDesktopDirectRequestContext(ctx context.Context) bool {
	v, _ := ctx.Value(ctxkey.IsClaudeDesktopDirectRequest).(bool)
	return v
}
