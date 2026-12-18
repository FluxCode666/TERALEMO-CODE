package service

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// opsAlertDispatch carries evaluation context that is only known inside the evaluator loop.
type opsAlertDispatch struct {
	status      string
	at          time.Time
	value       float64
	platform    string
	groupID     *int64
	windowStart time.Time
	windowEnd   time.Time
}

const (
	opsAlertNotifyGroupLimit   = 3
	opsAlertNotifyRecordLimit  = 3
	opsAlertNotifyQueryTimeout = 3 * time.Second
	// opsAlertNotifyStatGroups bounds the groups summed into the alert-wide error totals.
	opsAlertNotifyStatGroups = 100
)

var opsAlertMetricLabels = map[string]struct{ label, unit string }{
	"success_rate":                   {"成功率", "%"},
	"error_rate":                     {"错误率", "%"},
	"upstream_error_rate":            {"上游错误率", "%"},
	"p95_latency_ms":                 {"P95 请求时长", " ms"},
	"p99_latency_ms":                 {"P99 请求时长", " ms"},
	"cpu_usage_percent":              {"CPU 使用率", "%"},
	"memory_usage_percent":           {"内存使用率", "%"},
	"concurrency_queue_depth":        {"并发排队深度", ""},
	"group_available_accounts":       {"分组可用账号数", ""},
	"group_available_ratio":          {"分组可用比例", "%"},
	"group_rate_limit_ratio":         {"分组限流比例", "%"},
	"account_rate_limited_count":     {"限流账号数", ""},
	"account_error_count":            {"错误账号数", ""},
	"account_error_ratio":            {"错误账号比例", "%"},
	"account_temp_unscheduled_count": {"临时不可调度账号数", ""},
	"overload_account_count":         {"过载账号数", ""},
	"proxy_expired_count":            {"已过期代理数", ""},
	"proxy_expiring_soon_count":      {"即将过期代理数", ""},
}

func formatOpsAlertMetric(rule *OpsAlertRule, value float64) string {
	metric := strings.TrimSpace(rule.MetricType)
	meta, ok := opsAlertMetricLabels[metric]
	if !ok {
		meta.label = metric
	}
	return fmt.Sprintf("%s 当前 %s%s（阈值 %s %s%s）", meta.label, formatAlertNotifyNumber(value), meta.unit,
		strings.TrimSpace(rule.Operator), formatAlertNotifyNumber(rule.Threshold), meta.unit)
}

// opsAlertRequestMetric reports whether the metric is computed from request/error logs.
func opsAlertRequestMetric(metric string) (request bool, upstreamOnly bool) {
	switch strings.TrimSpace(metric) {
	case "success_rate", "error_rate":
		return true, false
	case "upstream_error_rate":
		return true, true
	default:
		return false, false
	}
}

func formatOpsAlertDuration(d time.Duration) string {
	if d < time.Minute {
		return "不足 1 分钟"
	}
	d = d.Round(time.Minute)
	if hours := int(d.Hours()); hours > 0 {
		if minutes := int(d.Minutes()) % 60; minutes > 0 {
			return fmt.Sprintf("%d 小时 %d 分钟", hours, minutes)
		}
		return fmt.Sprintf("%d 小时", hours)
	}
	return fmt.Sprintf("%d 分钟", int(d.Minutes()))
}

func (s *OpsAlertEvaluatorService) dispatchOpsAlert(ctx context.Context, runtimeCfg *OpsAlertRuntimeSettings, rule *OpsAlertRule, event *OpsAlertEvent, d opsAlertDispatch) {
	if s.alertNotifier == nil || (runtimeCfg != nil && isOpsAlertSilenced(d.at, rule, event, runtimeCfg.Silencing)) {
		return
	}
	resolved := d.status == OpsAlertStatusResolved
	name := strings.TrimSpace(rule.Name)
	metric := formatOpsAlertMetric(rule, d.value)
	fields := []AlertNotifyField{{Label: "规则名", Value: name}, {Label: "级别", Value: rule.Severity}}
	var summary, cause string
	var groups []AlertNotifyGroup
	var totals *AlertNotifyErrorTotals
	if resolved {
		summary = "已恢复：" + name + "，持续 " + formatOpsAlertDuration(d.at.Sub(event.FiredAt))
		fields = append(fields,
			AlertNotifyField{Label: "状态", Value: "已恢复（告警已结束）"},
			AlertNotifyField{Label: "指标", Value: metric},
			AlertNotifyField{Label: "触发时间", Value: formatAlertNotifyLocalTime(event.FiredAt)},
			AlertNotifyField{Label: "恢复时间", Value: formatAlertNotifyLocalTime(d.at)},
			AlertNotifyField{Label: "持续时长", Value: formatOpsAlertDuration(d.at.Sub(event.FiredAt))},
		)
	} else {
		if upstreamOnly, collect := s.opsAlertGroupContext(rule, d); collect {
			if ctx == nil {
				ctx = context.Background()
			}
			classifierCtx, cancelClassifiers := context.WithTimeout(ctx, opsAlertNotifyQueryTimeout)
			classifiers, err := s.opsRepo.ListAlertErrorClassifiers(classifierCtx)
			cancelClassifiers()
			var compiled []compiledOpsAlertErrorClassifier
			if err != nil {
				logger.LegacyPrintf("service.ops_alert_evaluator", "[OpsAlertEvaluator] error classifier lookup failed (rule=%d): %v", rule.ID, err)
			} else {
				compiled = compileOpsAlertErrorClassifiers(classifiers)
			}
			queryCtx, cancel := context.WithTimeout(ctx, opsAlertNotifyQueryTimeout)
			defer cancel()
			groups, totals = s.collectOpsAlertGroups(queryCtx, rule, d, upstreamOnly, compiled)
		}
		summary = "告警中：" + name
		fields = append(fields, AlertNotifyField{Label: "状态", Value: "告警中（尚未恢复）"})
		if totals != nil && totals.Intercepted > 0 {
			share := formatAlertNotifyNumber(float64(totals.Intercepted) * 100 / float64(totals.Errors))
			if totals.Intercepted*2 >= totals.Errors {
				cause = AlertNotifyCauseInterception
				summary = "告警中（拦截导致）：" + name
				fields = append(fields, AlertNotifyField{Label: "告警原因", Value: fmt.Sprintf(
					"拦截导致：%d / %d 条错误（%s%%）是请求被上游或协议策略拦截，通常不是服务故障", totals.Intercepted, totals.Errors, share)})
			} else {
				fields = append(fields, AlertNotifyField{Label: "拦截占比", Value: fmt.Sprintf(
					"%d / %d 条错误（%s%%）是拦截，其余为普通错误", totals.Intercepted, totals.Errors, share)})
			}
		}
		fields = append(fields, AlertNotifyField{Label: "指标", Value: metric})
		if request, _ := opsAlertRequestMetric(rule.MetricType); request && !d.windowStart.IsZero() && d.windowEnd.After(d.windowStart) {
			fields = append(fields, AlertNotifyField{Label: "统计窗口", Value: fmt.Sprintf("%s ~ %s（%s）",
				d.windowStart.In(time.Local).Format("15:04"), d.windowEnd.In(time.Local).Format("15:04"), formatOpsAlertDuration(d.windowEnd.Sub(d.windowStart)))})
		}
		fields = append(fields, AlertNotifyField{Label: "触发时间", Value: formatAlertNotifyLocalTime(event.FiredAt)})
	}
	if description := strings.TrimSpace(rule.Description); description != "" {
		fields = append(fields, AlertNotifyField{Label: "描述", Value: description})
	}
	if d.platform != "" {
		fields = append(fields, AlertNotifyField{Label: "平台", Value: d.platform})
	}
	if d.groupID != nil && *d.groupID > 0 {
		scope := AlertNotifyGroup{GroupID: *d.groupID}
		for _, group := range groups {
			if group.GroupID == *d.groupID {
				scope.GroupName = group.GroupName
			}
		}
		fields = append(fields, AlertNotifyField{Label: "规则分组", Value: alertNotifyGroupLabel(scope)})
	}
	fields = append(fields, AlertNotifyField{Label: "事件 ID", Value: strconv.FormatInt(event.ID, 10)})
	s.alertNotifier.Dispatch(AlertNotification{
		Event: AlertNotifyEventOps, Status: d.status, Severity: opsEmailSeverityForOps(rule.Severity),
		Title: name, Summary: summary, Fields: fields, Groups: groups, ErrorTotals: totals, Cause: cause, OccurredAt: d.at.UTC(),
		Source: AlertNotifySource{Type: "ops_alert", ID: strconv.FormatInt(event.ID, 10)},
	})
}

func (s *OpsAlertEvaluatorService) opsAlertGroupContext(rule *OpsAlertRule, d opsAlertDispatch) (upstreamOnly, collect bool) {
	if s.opsRepo == nil || d.windowStart.IsZero() || !d.windowEnd.After(d.windowStart) {
		return false, false
	}
	if checker, ok := s.alertNotifier.(interface{ HasEnabledChannel(string) bool }); ok && !checker.HasEnabledChannel(AlertNotifyEventOps) {
		return false, false
	}
	request, upstreamOnly := opsAlertRequestMetric(rule.MetricType)
	return upstreamOnly, request || (d.groupID != nil && *d.groupID > 0)
}

// collectOpsAlertGroups is best effort: a failed lookup only drops the extra context.
func (s *OpsAlertEvaluatorService) collectOpsAlertGroups(ctx context.Context, rule *OpsAlertRule, d opsAlertDispatch, upstreamOnly bool, classifiers []compiledOpsAlertErrorClassifier) ([]AlertNotifyGroup, *AlertNotifyErrorTotals) {
	stats, err := s.opsRepo.ListAlertGroupErrorStats(ctx, &OpsDashboardFilter{
		StartTime: d.windowStart, EndTime: d.windowEnd, Platform: d.platform, GroupID: d.groupID, QueryMode: OpsQueryModeRaw,
	}, upstreamOnly, opsAlertNotifyStatGroups)
	if err != nil {
		logger.LegacyPrintf("service.ops_alert_evaluator", "[OpsAlertEvaluator] group error stats failed (rule=%d): %v", rule.ID, err)
		return nil, nil
	}
	var totals *AlertNotifyErrorTotals
	groups := make([]AlertNotifyGroup, 0, min(len(stats), opsAlertNotifyGroupLimit))
	for _, stat := range stats {
		if stat == nil {
			continue
		}
		errorsCount, intercepted := stat.ErrorCount, stat.InterceptedErrors
		if upstreamOnly {
			errorsCount, intercepted = stat.UpstreamErrors, stat.InterceptedUpstream
		}
		if totals == nil {
			totals = &AlertNotifyErrorTotals{}
		}
		totals.Errors += errorsCount
		totals.Intercepted += intercepted
		if len(groups) >= opsAlertNotifyGroupLimit {
			continue
		}
		group := AlertNotifyGroup{
			GroupID: stat.GroupID, GroupName: stat.GroupName, Errors: errorsCount, Intercepted: intercepted,
			Requests: stat.SuccessCount + stat.ErrorCount,
		}
		if group.Requests > 0 {
			group.ErrorRate = math.Round(float64(errorsCount)*10000/float64(group.Requests)) / 100
		}
		group.RecentErrors = s.recentOpsAlertErrors(ctx, rule, d, stat.GroupID, upstreamOnly, classifiers)
		groups = append(groups, group)
	}
	if totals != nil && totals.Errors <= 0 {
		totals = nil
	}
	return groups, totals
}

func (s *OpsAlertEvaluatorService) recentOpsAlertErrors(ctx context.Context, rule *OpsAlertRule, d opsAlertDispatch, groupID int64, upstreamOnly bool, classifiers []compiledOpsAlertErrorClassifier) []AlertNotifyErrorRecord {
	start, end := d.windowStart, d.windowEnd
	filter := &OpsErrorLogFilter{
		StartTime: &start, EndTime: &end, Platform: d.platform, ExcludeCountTokens: true,
		View: "errors", Page: 1, PageSize: opsAlertNotifyRecordLimit,
	}
	if groupID > 0 {
		filter.GroupID = &groupID
	} else {
		filter.NoGroup = true
	}
	if upstreamOnly {
		filter.Owner = "provider"
	}
	list, err := s.opsRepo.ListErrorLogs(ctx, filter)
	if err != nil {
		logger.LegacyPrintf("service.ops_alert_evaluator", "[OpsAlertEvaluator] recent errors failed (rule=%d group=%d): %v", rule.ID, groupID, err)
		return nil
	}
	if list == nil {
		return nil
	}
	var records []AlertNotifyErrorRecord
	for _, item := range list.Errors {
		if item == nil {
			continue
		}
		model := item.RequestedModel
		if model == "" {
			model = item.Model
		}
		record := AlertNotifyErrorRecord{
			ID: item.ID, OccurredAt: item.CreatedAt, StatusCode: item.StatusCode, Phase: item.Phase, Owner: item.Owner,
			Platform: item.Platform, Model: model, AccountName: item.AccountName,
			Message:     truncateScheduledQuestionText(strings.Join(strings.Fields(item.Message), " "), 500),
			RequestID:   item.RequestID,
			Intercepted: IsOpsInterceptedError(item.Type, item.Message),
		}
		if classifier := matchOpsAlertError(classifiers, item.Type, item.Message, item.StatusCode, item.Phase); classifier != nil {
			record.ClassifierName = classifier.Name
			record.ClassifierSeverity = classifier.Severity
			record.ClassifierDescription = classifier.Description
			record.Intercepted = record.Intercepted || classifier.IsIntercept
		}
		records = append(records, record)
	}
	return records
}

func buildQuotaAlertNotification(account *Account, dim quotaDim, siteName string, now time.Time) AlertNotification {
	dimension := map[string]string{quotaDimDaily: "日限额", quotaDimWeekly: "周限额", quotaDimTotal: "总限额"}[dim.name]
	threshold := fmt.Sprintf("$%.2f", dim.threshold)
	if dim.thresholdType == thresholdTypePercentage {
		threshold = fmt.Sprintf("%g%%", dim.threshold)
	}
	accountID := strconv.FormatInt(account.ID, 10)
	return AlertNotification{
		Event: AlertNotifyEventQuota, Status: OpsAlertStatusFiring, Severity: "warning",
		Title: "账号配额告警", Summary: account.Name + "的" + dimension + "已达到告警阈值。",
		Fields: []AlertNotifyField{
			{Label: "账号 ID", Value: accountID}, {Label: "账号名称", Value: account.Name},
			{Label: "平台", Value: account.Platform}, {Label: "维度", Value: dimension},
			{Label: "已用", Value: fmt.Sprintf("$%.2f", dim.currentUsed)},
			{Label: "上限", Value: fmt.Sprintf("$%.2f", dim.limit)},
			{Label: "剩余", Value: fmt.Sprintf("$%.2f", math.Max(0, dim.limit-dim.currentUsed))},
			{Label: "剩余阈值", Value: threshold},
		},
		OccurredAt: now.UTC(), SiteName: siteName, Source: AlertNotifySource{Type: "account_quota", ID: accountID + "-" + dim.name},
	}
}
