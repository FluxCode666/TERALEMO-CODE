package service

import (
	"strconv"
	"strings"
)

// maxModelPlazaCNYRate 是模型广场人民币折算汇率的合理上限，用于挡住明显的误填。
const maxModelPlazaCNYRate = 1000

// IsValidModelPlazaCNYRate 判断汇率是否可用：必须是大于 0 且不超过上限的有限数。
// NaN 和 +Inf 都不满足比较条件，会被判为无效。
func IsValidModelPlazaCNYRate(v float64) bool {
	return v > 0 && v <= maxModelPlazaCNYRate
}

// parseModelPlazaCNYRate 解析存储的汇率；缺失、格式错误或越界时回落到默认汇率，
// 保证前端永远拿到可用的数值。
func parseModelPlazaCNYRate(raw string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || !IsValidModelPlazaCNYRate(v) {
		return DefaultModelPlazaCNYRate
	}
	return v
}
