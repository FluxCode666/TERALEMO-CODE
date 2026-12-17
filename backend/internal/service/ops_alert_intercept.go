package service

import "strings"

// opsInterceptErrorTypes are error types recorded when a request is blocked by a
// content/cyber policy rather than failing.
var opsInterceptErrorTypes = []string{"cyber_policy", "content_policy"}

// opsInterceptMessagePatterns are lower-case substrings of error messages that
// mean the request was intercepted by an upstream or protocol policy (session
// locks, policy violations, device bans, refusal guards, safety systems). Most
// are relayed verbatim from upstream providers, so they are matched by text.
var opsInterceptMessagePatterns = []string{
	"协议拦截",
	"cyb 已锁定",
	"上游策略违规",
	"unable to respond",
	"设备已封禁",
	"不允许蒸馏",
	"refusal guard",
	"content safety policy",
	"内容安全策略",
	"blocked by our safety systems",
	"被上游拒绝回答",
	"网关已停止转发",
}

// IsOpsInterceptedError reports whether an ops error log row was caused by an
// upstream or protocol interception. Keep in sync with OpsInterceptSQLCondition.
func IsOpsInterceptedError(errType, message string) bool {
	for _, t := range opsInterceptErrorTypes {
		if errType == t {
			return true
		}
	}
	msg := strings.ToLower(message)
	for _, pattern := range opsInterceptMessagePatterns {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}

// OpsInterceptErrorTypes returns a copy of the interception error types.
func OpsInterceptErrorTypes() []string { return append([]string(nil), opsInterceptErrorTypes...) }

// OpsInterceptMessagePatterns returns a copy of the lower-case interception message substrings.
func OpsInterceptMessagePatterns() []string {
	return append([]string(nil), opsInterceptMessagePatterns...)
}
