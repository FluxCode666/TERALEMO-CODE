//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIsOpsInterceptedError(t *testing.T) {
	for _, message := range []string{
		"请求被协议拦截",
		"当前对话因上游 CYB 已锁定",
		"此会话触发上游策略违规（Unable to Respond），已封锁当前会话，请开启新会话。",
		"此设备已封禁至 2026-12-16T09:45:01.815Z。",
		"不允许蒸馏",
		"Request blocked by the refusal guard. Anthropic's API previously refused this pattern.",
		"This request was rejected by the upstream content safety policy. 此请求被上游内容安全策略拒绝。",
		"This request was blocked by our safety systems. Reason: Potentially unintended activity.",
		"该会话刚被上游拒绝回答，网关已停止转发（约 700 秒后解除）。",
	} {
		require.True(t, IsOpsInterceptedError("api_error", message), message)
	}
	require.True(t, IsOpsInterceptedError("cyber_policy", ""))
	require.True(t, IsOpsInterceptedError("content_policy", "anything"))
	for _, message := range []string{
		"Upstream service temporarily unavailable",
		"Upstream access forbidden, please contact administrator",
		"OAuth refresh failed",
		"tool_choice requires a non-empty tools list.",
		"Upstream rate limit exceeded, please retry later",
	} {
		require.False(t, IsOpsInterceptedError("upstream_error", message), message)
	}
}

func interceptAlertFixture(stats []*OpsAlertGroupErrorStat) (*OpsAlertEvaluatorService, *alertNotifyEnabledCapture) {
	repo := &opsRepoMock{
		ListAlertGroupErrorStatsFn: func(context.Context, *OpsDashboardFilter, bool, int) ([]*OpsAlertGroupErrorStat, error) {
			return stats, nil
		},
		ListErrorLogsFn: func(context.Context, *OpsErrorLogFilter) (*OpsErrorLogList, error) {
			return &OpsErrorLogList{Errors: []*OpsErrorLog{
				{ID: 1, Type: "api_error", StatusCode: 400, Message: "请求被协议拦截"},
				{ID: 2, Type: "upstream_error", StatusCode: 502, Message: "Upstream service temporarily unavailable"},
			}}, nil
		},
	}
	capture := &alertNotifyEnabledCapture{enabled: true}
	svc := &OpsAlertEvaluatorService{opsRepo: repo}
	svc.SetAlertNotifier(capture)
	return svc, capture
}

func fireInterceptAlert(t *testing.T, svc *OpsAlertEvaluatorService) {
	end := time.Date(2026, 12, 17, 6, 35, 0, 0, time.UTC)
	svc.dispatchOpsAlert(t.Context(), nil,
		&OpsAlertRule{ID: 8, Name: "错误率极高", Severity: "P0", MetricType: "error_rate", Operator: ">", Threshold: 20},
		&OpsAlertEvent{ID: 1, FiredAt: end},
		opsAlertDispatch{status: OpsAlertStatusFiring, at: end, value: 30, windowStart: end.Add(-time.Minute), windowEnd: end})
}

func alertFieldMap(alert AlertNotification) map[string]string {
	labels := map[string]string{}
	for _, field := range alert.Fields {
		labels[field.Label] = field.Value
	}
	return labels
}

func TestOpsAlertMarkedAsInterceptionWhenInterceptionsDominate(t *testing.T) {
	stats := []*OpsAlertGroupErrorStat{
		{GroupID: 15, GroupName: "Claude特惠", ErrorCount: 6, InterceptedErrors: 5, SuccessCount: 10},
		{GroupID: 3, ErrorCount: 1},
		{GroupID: 4, ErrorCount: 1, InterceptedErrors: 1},
		{GroupID: 5, ErrorCount: 1, InterceptedErrors: 0}, // beyond the top 3 but still counted in totals
	}
	svc, capture := interceptAlertFixture(stats)
	fireInterceptAlert(t, svc)
	require.Len(t, capture.alerts, 1)
	alert := capture.alerts[0]
	require.Equal(t, AlertNotifyCauseInterception, alert.Cause)
	require.Equal(t, &AlertNotifyErrorTotals{Errors: 9, Intercepted: 6}, alert.ErrorTotals)
	require.Equal(t, "告警中（拦截导致）：错误率极高", alert.Summary)
	require.Contains(t, alertFieldMap(alert)["告警原因"], "拦截导致：6 / 9 条错误（66.67%）")
	require.Len(t, alert.Groups, 3)
	require.Equal(t, int64(5), alert.Groups[0].Intercepted)
	require.True(t, alert.Groups[0].RecentErrors[0].Intercepted)
	require.False(t, alert.Groups[0].RecentErrors[1].Intercepted)

	title, color := alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【告警中·拦截导致】错误率极高", title)
	require.Equal(t, "violet", color)
	raw, err := json.Marshal(buildAlertNotifyFeishuPayload(alert, "0", ""))
	require.NoError(t, err)
	require.Contains(t, string(raw), "其中拦截 5")
	require.Contains(t, string(raw), "| [拦截] ")

	webhook, err := json.Marshal(buildAlertNotifyWebhookPayload(alert))
	require.NoError(t, err)
	require.Contains(t, string(webhook), `"cause":"interception"`)
	require.Contains(t, string(webhook), `"error_totals":{"errors":9,"intercepted":6}`)
	require.Contains(t, string(webhook), `"intercepted":true`)
}

func TestOpsAlertMinorInterceptionShareIsOnlyNoted(t *testing.T) {
	svc, capture := interceptAlertFixture([]*OpsAlertGroupErrorStat{{GroupID: 5, ErrorCount: 4, InterceptedErrors: 1, SuccessCount: 4}})
	fireInterceptAlert(t, svc)
	alert := capture.alerts[0]
	require.Empty(t, alert.Cause)
	require.Equal(t, "告警中：错误率极高", alert.Summary)
	labels := alertFieldMap(alert)
	require.NotContains(t, labels, "告警原因")
	require.Equal(t, "1 / 4 条错误（25%）是拦截，其余为普通错误", labels["拦截占比"])
	title, color := alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【告警中】错误率极高", title)
	require.Equal(t, "red", color)
	webhook, err := json.Marshal(buildAlertNotifyWebhookPayload(alert))
	require.NoError(t, err)
	require.NotContains(t, string(webhook), `"cause"`)
}

func TestOpsAlertWithoutInterceptionHasNoInterceptionFields(t *testing.T) {
	svc, capture := interceptAlertFixture([]*OpsAlertGroupErrorStat{{GroupID: 5, ErrorCount: 4, SuccessCount: 4}})
	fireInterceptAlert(t, svc)
	labels := alertFieldMap(capture.alerts[0])
	require.NotContains(t, labels, "告警原因")
	require.NotContains(t, labels, "拦截占比")
	require.Equal(t, &AlertNotifyErrorTotals{Errors: 4}, capture.alerts[0].ErrorTotals)
}
