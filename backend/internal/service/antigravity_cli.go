package service

import (
	"net/http"
	"regexp"
)

// Antigravity CLI（agy）用 GEMINI_API_KEY 直连时，请求头里没有任何 agy 字样：User-Agent 与
// X-Goog-Api-Client 都是 Go 版 genai SDK 的默认值。能区分它的是 Go 版本串——agy 由 Google
// 内部工具链构建，带有 `cl/<编号>`，公开发行的 Go 工具链不会产生该标记。例如（1.6.4）：
//
//	google-genai-sdk/1.85.0 gl-go/go1.28-20261220-RC00 cl/1049412699 +0066243b49 X:fieldtrack,...
//
// 刻意不检查系统提示词：会话标题、联网搜索与子代理请求都不带 "You are Antigravity" 身份行。
// 刻意不匹配 SDK/Go 版本与 `X:` 实验列表：前者随版本变化，后者各平台不同。
//
// 这是特征识别而非程序鉴真：复制这两个请求头的客户端仍会通过。
var antigravityCLIClientPattern = regexp.MustCompile(`^google-genai-sdk/\S+ gl-go/go\S+ cl/\d+(?: |$)`)

// IsAntigravityCLIRequest 判断请求头是否来自 Antigravity CLI（agy）。
func IsAntigravityCLIRequest(header http.Header) bool {
	return antigravityCLIClientPattern.MatchString(header.Get("User-Agent")) &&
		antigravityCLIClientPattern.MatchString(header.Get("X-Goog-Api-Client"))
}

// RestrictsToAntigravityCLI 报告该分组是否仅允许 Antigravity CLI（agy）接入。
func (g *Group) RestrictsToAntigravityCLI() bool {
	return g != nil && g.Platform == PlatformGemini && g.AntigravityCLIOnly
}
