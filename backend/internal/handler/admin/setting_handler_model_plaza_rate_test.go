package admin

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/stretchr/testify/require"
)

// 模型广场汇率只影响展示，但越界/非法值必须在管理端入口被拒绝，且不得产生任何写入。
func TestUpdateSettingsModelPlazaCNYRateRejectsInvalid(t *testing.T) {
	for _, rate := range []float64{0, -1, -6.7, 1000.01, 1e9} {
		h, repo := newStepUpSwitchTestHandler(t, map[string]string{
			service.SettingKeyModelPlazaCNYRate: "6.7",
		})

		rec := doUpdateSettings(t, h, map[string]any{"model_plaza_cny_rate": rate}, nil)

		require.Equal(t, http.StatusBadRequest, rec.Code, "rate=%v", rate)
		require.Contains(t, rec.Body.String(), "Model plaza CNY rate", "rate=%v", rate)
		require.Equal(t, "6.7", repo.values[service.SettingKeyModelPlazaCNYRate], "rate=%v", rate)
	}
}

// 只传汇率一个字段时必须能写入（防止被「省略字段」逻辑漏掉）。
func TestUpdateSettingsModelPlazaCNYRateIsWritable(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyModelPlazaCNYRate: "6.7",
	})

	rec := doUpdateSettings(t, h, map[string]any{"model_plaza_cny_rate": 7.25}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "7.25", repo.values[service.SettingKeyModelPlazaCNYRate])
}

// 请求里不带汇率（旧客户端/只改其他字段）时，已配置的汇率保持不变。
func TestUpdateSettingsModelPlazaCNYRateKeptWhenOmitted(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyModelPlazaCNYRate: "7.25",
	})

	rec := doUpdateSettings(t, h, map[string]any{"model_plaza_description": "notes"}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "7.25", repo.values[service.SettingKeyModelPlazaCNYRate])
	require.Equal(t, "notes", repo.values[service.SettingKeyModelPlazaDescription])
}
