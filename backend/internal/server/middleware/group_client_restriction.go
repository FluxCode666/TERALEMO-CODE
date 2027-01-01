package middleware

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// GroupClientRestriction 是分组级客户端限制中间件，目前用于「仅限 Antigravity CLI（agy）」的
// Gemini 分组。挂载在每条网关链的 apiKeyAuth 之后，因此 Gemini 原生、Messages、
// Chat Completions、Responses 与 /antigravity 入口都受约束，不能换协议绕过。
//
// 普通 GET 只读取模型列表、用量或已有任务，不产生推理，保持放行；WebSocket 升级除外。
// 拒绝时返回 403：客户端不会像 5xx 那样反复重试。
func GroupClientRestriction() gin.HandlerFunc {
	return func(c *gin.Context) {
		apiKey, ok := GetAPIKeyFromContext(c)
		if !ok || apiKey == nil || !apiKey.Group.RestrictsToAntigravityCLI() ||
			(c.Request.Method == http.MethodGet && !c.IsWebsocket()) ||
			service.IsAntigravityCLIRequest(c.Request.Header) {
			c.Next()
			return
		}
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		inboundProtocolErrorWriter(c)(c, http.StatusForbidden, "This group is restricted to the Antigravity CLI (agy)")
		c.Abort()
	}
}
