//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type alertNotifyEnabledCapture struct {
	alertNotifyCapture
	enabled bool
}

func (capture *alertNotifyEnabledCapture) HasEnabledChannel(string) bool { return capture.enabled }

func alertNotifyGroupContextFixture() (*OpsAlertEvaluatorService, *alertNotifyEnabledCapture, *[]*OpsErrorLogFilter) {
	var filters []*OpsErrorLogFilter
	repo := &opsRepoMock{
		ListAlertGroupErrorStatsFn: func(_ context.Context, filter *OpsDashboardFilter, upstreamOnly bool, limit int) ([]*OpsAlertGroupErrorStat, error) {
			if upstreamOnly || limit != opsAlertNotifyStatGroups || filter.GroupID != nil {
				return nil, nil
			}
			return []*OpsAlertGroupErrorStat{
				{GroupID: 5, GroupName: "企业分组", ErrorCount: 2, SuccessCount: 7},
				{GroupID: 0, ErrorCount: 1, SuccessCount: 0},
			}, nil
		},
		ListErrorLogsFn: func(_ context.Context, filter *OpsErrorLogFilter) (*OpsErrorLogList, error) {
			filters = append(filters, filter)
			if filter.NoGroup {
				return &OpsErrorLogList{Errors: []*OpsErrorLog{{ID: 9, StatusCode: 401, Message: "invalid api key"}}}, nil
			}
			return &OpsErrorLogList{Errors: []*OpsErrorLog{{
				ID: 7, CreatedAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 403, Phase: "internal",
				Model: "fallback", RequestedModel: "gpt-6.1-sol", AccountName: "acc-1", Message: "Enterprise  balance\nis insufficient.",
			}}}, nil
		},
	}
	capture := &alertNotifyEnabledCapture{enabled: true}
	svc := &OpsAlertEvaluatorService{opsRepo: repo}
	svc.SetAlertNotifier(capture)
	return svc, capture, &filters
}

func TestOpsAlertFiringCarriesGroupsAndRecentErrors(t *testing.T) {
	svc, capture, filters := alertNotifyGroupContextFixture()
	windowEnd := time.Date(2026, 12, 17, 6, 35, 0, 0, time.UTC)
	rule := &OpsAlertRule{ID: 8, Name: "错误率极高", Severity: "P0", MetricType: "error_rate", Operator: ">", Threshold: 20}
	event := &OpsAlertEvent{ID: 2132, FiredAt: windowEnd}
	svc.dispatchOpsAlert(t.Context(), nil, rule, event, opsAlertDispatch{
		status: OpsAlertStatusFiring, at: windowEnd, value: 22.2222, windowStart: windowEnd.Add(-time.Minute), windowEnd: windowEnd,
	})
	require.Len(t, capture.alerts, 1)
	alert := capture.alerts[0]
	require.Equal(t, "告警中：错误率极高", alert.Summary)
	labels := map[string]string{}
	for _, field := range alert.Fields {
		labels[field.Label] = field.Value
	}
	require.Equal(t, "告警中（尚未恢复）", labels["状态"])
	require.Equal(t, "错误率 当前 22.22%（阈值 > 20%）", labels["指标"])
	require.Contains(t, labels["统计窗口"], "（1 分钟）")
	require.Equal(t, "2132", labels["事件 ID"])

	require.Len(t, alert.Groups, 2)
	require.Equal(t, AlertNotifyGroup{
		GroupID: 5, GroupName: "企业分组", Errors: 2, Requests: 9, ErrorRate: 22.22,
		RecentErrors: []AlertNotifyErrorRecord{{
			ID: 7, OccurredAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 403, Phase: "internal",
			Model: "gpt-6.1-sol", AccountName: "acc-1", Message: "Enterprise balance is insufficient.",
		}},
	}, alert.Groups[0])
	require.Equal(t, int64(0), alert.Groups[1].GroupID)
	require.Equal(t, float64(100), alert.Groups[1].ErrorRate)
	require.Len(t, alert.Groups[1].RecentErrors, 1)

	require.Len(t, *filters, 2)
	first, second := (*filters)[0], (*filters)[1]
	require.Equal(t, int64(5), *first.GroupID)
	require.False(t, first.NoGroup)
	require.True(t, first.ExcludeCountTokens)
	require.Equal(t, opsAlertNotifyRecordLimit, first.PageSize)
	require.Equal(t, windowEnd, *first.EndTime)
	require.Nil(t, second.GroupID)
	require.True(t, second.NoGroup)
}

func TestOpsAlertResolvedIsClearlyMarked(t *testing.T) {
	svc, capture, filters := alertNotifyGroupContextFixture()
	firedAt := time.Date(2026, 12, 17, 6, 35, 0, 0, time.UTC)
	rule := &OpsAlertRule{ID: 8, Name: "错误率极高", Severity: "P0", MetricType: "error_rate", Operator: ">", Threshold: 20}
	svc.dispatchOpsAlert(t.Context(), nil, rule, &OpsAlertEvent{ID: 2132, FiredAt: firedAt}, opsAlertDispatch{
		status: OpsAlertStatusResolved, at: firedAt.Add(75 * time.Minute), value: 1.5,
	})
	require.Len(t, capture.alerts, 1)
	alert := capture.alerts[0]
	require.Empty(t, alert.Groups)
	require.Empty(t, *filters)
	require.Equal(t, "已恢复：错误率极高，持续 1 小时 15 分钟", alert.Summary)
	labels := map[string]string{}
	for _, field := range alert.Fields {
		labels[field.Label] = field.Value
	}
	require.Equal(t, "已恢复（告警已结束）", labels["状态"])
	require.Equal(t, "1 小时 15 分钟", labels["持续时长"])
	require.Contains(t, labels, "恢复时间")
	require.NotContains(t, labels, "统计窗口")
	require.Equal(t, "2132", labels["事件 ID"])

	title, color := alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【已恢复】错误率极高", title)
	require.Equal(t, "green", color)
}

func TestOpsAlertLoadsClassifierRulesOnceAndKeepsInterceptionSemantics(t *testing.T) {
	svc, capture, _ := alertNotifyGroupContextFixture()
	repo, ok := svc.opsRepo.(*opsRepoMock)
	require.True(t, ok)
	lookups := 0
	repo.ListAlertErrorClassifiersFn = func(ctx context.Context) ([]*OpsAlertErrorClassifier, error) {
		lookups++
		_, hasDeadline := ctx.Deadline()
		require.True(t, hasDeadline)
		return []*OpsAlertErrorClassifier{
			{Name: "企业额度不足", Severity: "P0", Description: "查看企业额度", Enabled: true, IsIntercept: true, MatchMessagePattern: `balance\nis`},
			{Name: "旧拦截模式", Severity: "P2", Enabled: true, MatchErrTypes: []string{"cyber_policy"}},
		}, nil
	}
	list := repo.ListErrorLogsFn
	repo.ListErrorLogsFn = func(ctx context.Context, filter *OpsErrorLogFilter) (*OpsErrorLogList, error) {
		if filter.NoGroup {
			return &OpsErrorLogList{Errors: []*OpsErrorLog{{ID: 9, Type: "cyber_policy"}}}, nil
		}
		return list(ctx, filter)
	}
	windowEnd := time.Date(2026, 12, 17, 6, 35, 0, 0, time.UTC)
	rule := &OpsAlertRule{ID: 8, Name: "错误率极高", Severity: "P1", MetricType: "error_rate"}
	event := &OpsAlertEvent{ID: 2132, FiredAt: windowEnd}
	dispatch := opsAlertDispatch{status: OpsAlertStatusFiring, at: windowEnd, windowStart: windowEnd.Add(-time.Minute), windowEnd: windowEnd}
	svc.dispatchOpsAlert(t.Context(), nil, rule, event, dispatch)
	require.Equal(t, 1, lookups)
	require.Len(t, capture.alerts, 1)
	first, second := capture.alerts[0].Groups[0].RecentErrors[0], capture.alerts[0].Groups[1].RecentErrors[0]
	require.Equal(t, "企业额度不足", first.ClassifierName)
	require.Equal(t, "P0", first.ClassifierSeverity)
	require.Equal(t, "查看企业额度", first.ClassifierDescription)
	require.True(t, first.Intercepted)
	require.True(t, second.Intercepted)
	require.EqualValues(t, 0, capture.alerts[0].ErrorTotals.Intercepted)

	repo.ListAlertErrorClassifiersFn = func(context.Context) ([]*OpsAlertErrorClassifier, error) {
		return nil, errors.New("classifier query unavailable")
	}
	svc.dispatchOpsAlert(t.Context(), nil, rule, event, dispatch)
	require.Len(t, capture.alerts, 2)
	require.Empty(t, capture.alerts[1].Groups[0].RecentErrors[0].ClassifierName)
	require.False(t, capture.alerts[1].Groups[0].RecentErrors[0].Intercepted)
	require.True(t, capture.alerts[1].Groups[1].RecentErrors[0].Intercepted)
}

func TestOpsAlertGroupContextSkippedWithoutChannelsOrForSystemMetrics(t *testing.T) {
	svc, capture, filters := alertNotifyGroupContextFixture()
	now := time.Now().UTC()
	dispatch := opsAlertDispatch{status: OpsAlertStatusFiring, at: now, windowStart: now.Add(-time.Minute), windowEnd: now}
	svc.dispatchOpsAlert(t.Context(), nil, &OpsAlertRule{ID: 5, Name: "CPU", MetricType: "cpu_usage_percent"}, &OpsAlertEvent{ID: 1}, dispatch)
	capture.enabled = false
	svc.dispatchOpsAlert(t.Context(), nil, &OpsAlertRule{ID: 1, Name: "错误率", MetricType: "error_rate"}, &OpsAlertEvent{ID: 2}, dispatch)
	require.Len(t, capture.alerts, 2)
	require.Empty(t, capture.alerts[0].Groups)
	require.Empty(t, capture.alerts[1].Groups)
	require.Empty(t, *filters)
	for _, field := range capture.alerts[0].Fields {
		require.NotEqual(t, "统计窗口", field.Label)
	}
}

func alertNotifyFeishuHeader(t *testing.T, alert AlertNotification) (string, string) {
	t.Helper()
	raw, err := json.Marshal(buildAlertNotifyFeishuPayload(alert, "1700000000", ""))
	require.NoError(t, err)
	var payload struct {
		Card struct {
			Header struct {
				Template string
				Title    struct{ Content string }
			}
		}
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	return payload.Card.Header.Title.Content, payload.Card.Header.Template
}

func TestAlertNotifyFeishuRendersGroupsAsTable(t *testing.T) {
	alert := AlertNotification{
		Event: AlertNotifyEventOps, Status: OpsAlertStatusFiring, Severity: "critical", Title: "错误率极高", Summary: "告警中：错误率极高",
		Groups: []AlertNotifyGroup{
			{GroupID: 5, GroupName: "<at user_id=\"all\"></at>", Errors: 2, Requests: 9, ErrorRate: 22.22, RecentErrors: []AlertNotifyErrorRecord{{
				OccurredAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 403, Model: "gpt", AccountName: "acc",
				Phase: "internal", Message: "**bold** [x](https://evil.example) " + strings.Repeat("长", 300),
			}}},
			{GroupID: 0, Errors: 1, Requests: 1, ErrorRate: 100},
		},
	}
	title, color := alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【告警中】错误率极高", title)
	require.Equal(t, "red", color)

	raw, err := json.Marshal(buildAlertNotifyFeishuPayload(alert, "1700000000", ""))
	require.NoError(t, err)
	var payload struct {
		Card struct {
			Elements []struct {
				Tag  string
				Text struct{ Tag, Content string }
			}
		}
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	elements := payload.Card.Elements
	// summary, hr, group 1 header, group 1 records, group 2 header, note
	require.Len(t, elements, 6)
	require.Equal(t, "**告警中：错误率极高**", elements[0].Text.Content)
	require.Equal(t, "hr", elements[1].Tag)
	require.Equal(t, "lark_md", elements[2].Text.Tag)
	require.Contains(t, elements[2].Text.Content, "问题分组 1：&lt;at user_id=&#34;all&#34;&gt;&lt;/at&gt;（#5）")
	require.Contains(t, elements[2].Text.Content, "错误 2 / 请求 9，错误率 22.22%")
	require.Equal(t, "lark_md", elements[3].Text.Tag)
	records := elements[3].Text.Content
	require.Contains(t, records, "最近 1 条错误调用：")
	require.Contains(t, records, "| 时间 | 状态 | 模型 | 账号 | 阶段 | 分类 | 错误信息 |")
	localTime := time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC).In(time.Local).Format("15:04:05")
	require.Contains(t, records, localTime+" | 403 | gpt | acc | internal |")
	require.Contains(t, records, `\*\*bold\*\* \[x\](https://evil.example)`)
	require.NotContains(t, records, "**bold**")
	require.LessOrEqual(t, len([]rune(records)), 300)
	require.Contains(t, elements[4].Text.Content, "问题分组 2：未分配分组的请求")
	require.Equal(t, "note", elements[5].Tag)
}

func TestAlertNotifyWebhookGroupsUseUTC(t *testing.T) {
	local := time.Date(2026, 12, 17, 14, 34, 16, 0, time.FixedZone("CST", 8*60*60))
	payload := buildAlertNotifyWebhookPayload(AlertNotification{Groups: []AlertNotifyGroup{
		{GroupID: 5, RecentErrors: []AlertNotifyErrorRecord{
			{ID: 7, OccurredAt: local, ClassifierName: "内容拦截", ClassifierSeverity: "P1", ClassifierDescription: "说明"},
			{ID: 8, OccurredAt: local},
		}},
		{GroupID: 6},
	}})
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"occurred_at":"2026-12-17T06:34:16Z"`)
	require.Contains(t, string(raw), `"recent_errors":[]`)
	require.Contains(t, string(raw), `"classifier_name":"内容拦截","classifier_severity":"P1","classifier_description":"说明"`)
	require.Equal(t, 1, strings.Count(string(raw), `"classifier_name"`))
	empty, err := json.Marshal(buildAlertNotifyWebhookPayload(AlertNotification{}))
	require.NoError(t, err)
	require.NotContains(t, string(empty), `"groups"`)
}

func TestAlertNotifyFeishuRendersClassifierAndOverridesFiringHeader(t *testing.T) {
	alert := AlertNotification{
		Event: AlertNotifyEventOps, Status: OpsAlertStatusFiring, Severity: "warning", Title: "错误率极高",
		Cause: AlertNotifyCauseInterception,
		Groups: []AlertNotifyGroup{{RecentErrors: []AlertNotifyErrorRecord{
			{OccurredAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 403, Model: "gpt", AccountName: "acc", Phase: "upstream",
				Intercepted: true, Message: "upstream denied", ClassifierSeverity: "P0", ClassifierName: "端点|[异常]*\n<at>",
				ClassifierDescription: strings.Repeat("长", 30) + "不显示"},
			{Message: "unclassified"},
		}}},
	}
	table := alertNotifyFeishuErrorTable(alert.Groups[0].RecentErrors)
	require.Contains(t, table, "| 时间 | 状态 | 模型 | 账号 | 阶段 | 分类 | 错误信息 |\n|---|---|---|---|---|---|---|")
	require.Contains(t, table, `| P0·端点｜\[异常\]\* &lt;at&gt;：`+strings.Repeat("长", 30)+" | upstream denied |")
	require.Contains(t, table, "|  | unclassified |")
	require.NotContains(t, table, "不显示")
	t.Logf("\n%s", table)

	title, color := alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【告警中·拦截导致】错误率极高·含P0", title)
	require.Equal(t, "red", color)
	alert.Status = OpsAlertStatusResolved
	title, color = alertNotifyFeishuHeader(t, alert)
	require.Equal(t, "【已恢复】错误率极高", title)
	require.Equal(t, "green", color)
}

func TestAlertNotifyFeishuTableEscapesMarkupInEveryUpstreamColumn(t *testing.T) {
	records := []AlertNotifyErrorRecord{{
		OccurredAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 403, Phase: "upstream",
		Model:              `<at id="all"></at>`,
		AccountName:        "<at id=all></at> & co",
		Message:            `**bold** [x](https://evil.example) <at id="all"></at>`,
		ClassifierName:     "A & B",
		ClassifierSeverity: "P1",
	}}
	table := alertNotifyFeishuErrorTable(records)
	require.NotContains(t, table, "<at")
	require.NotContains(t, table, "**bold**")
	require.Equal(t, 3, strings.Count(table, "&lt;at"))
	require.Equal(t, 2, strings.Count(table, "&amp;"))
}

func TestAlertNotifyFeishuTableEscapesPhaseColumn(t *testing.T) {
	table := alertNotifyFeishuErrorTable([]AlertNotifyErrorRecord{{
		OccurredAt: time.Date(2026, 12, 17, 6, 34, 16, 0, time.UTC), StatusCode: 400,
		Phase: "stage|**qa**", Message: "boom",
	}})
	require.Contains(t, table, "| stage｜\\*\\*qa\\*\\* |")
	require.NotContains(t, table, "**qa**")
	// Every table row must keep exactly 7 columns (8 pipes): an unescaped pipe in
	// the phase cell would split it into 8 columns.
	for _, row := range strings.Split(table, "\n") {
		if strings.HasPrefix(row, "|") && !strings.HasPrefix(row, "| 时间") {
			require.Equal(t, 8, strings.Count(row, "|"), row)
		}
	}
}
