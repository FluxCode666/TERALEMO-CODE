package admin

import (
	"log/slog"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// SetSessionRevoker 注入会话撤销能力，重置 2FA 时用于踢掉目标用户的全部会话。
func (h *UserHandler) SetSessionRevoker(sessions service.UserSessionRevoker) {
	h.sessionRevoker = sessions
}

// ResetTotp 清除目标用户的 2FA 并撤销其全部会话。
// POST /api/v1/admin/users/:id/totp/reset
//
// 重置 2FA 会削弱账号保护，因此无论 step-up 开关是否开启，都要求操作者
// 是真人管理员会话且最近完成过 2FA 验证；admin API key 一律拒绝。
func (h *UserHandler) ResetTotp(c *gin.Context) {
	userID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || userID <= 0 {
		response.BadRequest(c, "Invalid user ID")
		return
	}
	if !middleware.EnforceStepUpAlways(c, h.totpService, h.userService) {
		return
	}

	actorID := getAdminIDFromContext(c)
	if err := h.totpService.ResetByAdmin(c.Request.Context(), actorID, userID, h.sessionRevoker); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	slog.Info("user TOTP reset by admin", "audit", true, "actor_user_id", actorID, "target_user_id", userID)

	response.Success(c, gin.H{"message": "Two-factor authentication reset successfully"})
}
