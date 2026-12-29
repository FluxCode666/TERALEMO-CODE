package service

import "slices"

// 自定义菜单项的可见范围。
const (
	CustomMenuVisibilityUser          = "user"           // 所有用户
	CustomMenuVisibilityAdmin         = "admin"          // 仅管理员
	CustomMenuVisibilitySelectedUsers = "selected_users" // 指定用户（管理员始终可见）
)

// IsPublicCustomMenuVisibility 判断菜单项能否出现在免登录的公开设置中。
// 采用白名单：受限或未知的可见范围一律不公开（空值为历史数据，等同所有用户）。
func IsPublicCustomMenuVisibility(visibility string) bool {
	return visibility == "" || visibility == CustomMenuVisibilityUser
}

// CanViewCustomMenuItem 判断已登录用户能否查看菜单项，管理员可查看全部。
func CanViewCustomMenuItem(visibility string, allowedUserIDs []int64, userID int64, isAdmin bool) bool {
	if isAdmin || IsPublicCustomMenuVisibility(visibility) {
		return true
	}
	return visibility == CustomMenuVisibilitySelectedUsers && userID > 0 && slices.Contains(allowedUserIDs, userID)
}
