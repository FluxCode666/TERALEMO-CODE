package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// GetClientStats 按 UA / 完整指纹 / 设备聚合下游客户端用量，筛选条件与用量列表一致。
func (r *usageLogRepository) GetClientStats(ctx context.Context, filters UsageLogFilters, groupBy, sortBy string, limit int) (results []service.ClientStatsItem, err error) {
	conditions, args := buildClientStatsConditions(filters)
	where := buildWhere(conditions)

	join := ""
	userAgentExpr := "COALESCE(ul.user_agent, '')"
	fingerprintExpr := "NULL::jsonb"
	deviceIDExpr := "''::text"
	groupByClause := "1"
	switch groupBy {
	case service.ClientStatsGroupByFingerprint:
		join = " LEFT JOIN client_fingerprints cf ON cf.id = ul.client_fingerprint_id"
		fingerprintExpr = "cf.fingerprint"
		groupByClause = "1, 2"
	case service.ClientStatsGroupByDevice:
		join = " LEFT JOIN client_fingerprints cf ON cf.id = ul.client_fingerprint_id"
		userAgentExpr = "''::text"
		deviceIDExpr = "COALESCE(cf.fingerprint->>'device_id', '')"
		groupByClause = "3"
	}

	query := fmt.Sprintf(`
		SELECT
			%s AS user_agent,
			%s AS fingerprint,
			%s AS device_id,
			COUNT(*) AS requests,
			COUNT(DISTINCT ul.user_id) AS users,
			COUNT(DISTINCT ul.api_key_id) AS api_keys,
			COALESCE(SUM(ul.input_tokens), 0) AS input_tokens,
			COALESCE(SUM(ul.output_tokens), 0) AS output_tokens,
			COALESCE(SUM(ul.cache_creation_tokens + ul.cache_read_tokens), 0) AS cache_tokens,
			COALESCE(SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens), 0) AS total_tokens,
			COALESCE(SUM(ul.total_cost), 0) AS cost,
			COALESCE(SUM(ul.actual_cost), 0) AS actual_cost,
			COALESCE(SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1)), 0) AS account_cost,
			MAX(ul.created_at) AS last_seen
		FROM usage_logs ul%s
		%s
		GROUP BY %s
	`, userAgentExpr, fingerprintExpr, deviceIDExpr, join, where, groupByClause)

	orderBy := "requests"
	switch sortBy {
	case "requests", "users", "api_keys", "input_tokens", "output_tokens", "cache_tokens", "total_tokens", "cost", "actual_cost", "account_cost":
		orderBy = sortBy
	}
	query += " ORDER BY " + orderBy + " DESC, last_seen DESC"
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query += fmt.Sprintf(" LIMIT %d", limit)

	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = closeErr
			results = nil
		}
	}()

	results = make([]service.ClientStatsItem, 0)
	for rows.Next() {
		var (
			row            service.ClientStatsItem
			rawFingerprint []byte
		)
		if err := rows.Scan(
			&row.UserAgent,
			&rawFingerprint,
			&row.DeviceID,
			&row.Requests,
			&row.Users,
			&row.APIKeys,
			&row.InputTokens,
			&row.OutputTokens,
			&row.CacheTokens,
			&row.TotalTokens,
			&row.Cost,
			&row.ActualCost,
			&row.AccountCost,
			&row.LastSeen,
		); err != nil {
			return nil, err
		}
		if len(rawFingerprint) > 0 {
			var fp service.ClientFingerprint
			if err := json.Unmarshal(rawFingerprint, &fp); err == nil {
				row.Fingerprint = &fp
			}
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// buildClientStatsConditions 复用用量列表的筛选口径（全部作用于 ul 别名）。
func buildClientStatsConditions(filters UsageLogFilters) ([]string, []any) {
	conditions := make([]string, 0, 12)
	args := make([]any, 0, 12)
	conditions, args = appendEnterpriseUsageWhereConditions(conditions, args, filters, "ul")
	for _, v := range []struct {
		column string
		value  int64
	}{
		{"user_id", filters.UserID},
		{"api_key_id", filters.APIKeyID},
		{"account_id", filters.AccountID},
		{"group_id", filters.GroupID},
	} {
		if v.value > 0 {
			conditions = append(conditions, fmt.Sprintf("ul.%s = $%d", v.column, len(args)+1))
			args = append(args, v.value)
		}
	}
	if requestID := strings.TrimSpace(filters.RequestID); requestID != "" {
		conditions = append(conditions, fmt.Sprintf("ul.request_id = $%d", len(args)+1))
		args = append(args, requestID)
	}
	if strings.TrimSpace(filters.Model) != "" {
		modelExpr := resolveModelDimensionExpressionWithAlias(filters.ModelFilterSource, "ul")
		conditions = append(conditions, fmt.Sprintf("%s = $%d", modelExpr, len(args)+1))
		args = append(args, filters.Model)
	}
	if filters.RequestType != nil {
		condition, conditionArgs := buildRequestTypeFilterConditionWithAlias(len(args)+1, *filters.RequestType, "ul")
		conditions = append(conditions, condition)
		args = append(args, conditionArgs...)
	} else if filters.Stream != nil {
		conditions = append(conditions, fmt.Sprintf("ul.stream = $%d", len(args)+1))
		args = append(args, *filters.Stream)
	}
	conditions, args = appendNativeCompactionV2WhereCondition(conditions, args, filters.NativeCompactionV2, "ul")
	if filters.BillingType != nil {
		conditions = append(conditions, fmt.Sprintf("ul.billing_type = $%d", len(args)+1))
		args = append(args, int16(*filters.BillingType))
	}
	conditions, args = appendUsageLogBillingModeWhereConditionWithAlias(conditions, args, filters.BillingMode, "ul")
	conditions, args = appendUsageLogPlatformAndFamilyConditions(conditions, args, filters.Platform, filters.ModelFamily, "ul")
	if filters.UpstreamModelMismatch != nil {
		conditions = append(conditions, upstreamModelMismatchCondition("ul.upstream_model_mismatch", *filters.UpstreamModelMismatch))
	}
	if filters.StartTime != nil {
		conditions = append(conditions, fmt.Sprintf("ul.created_at >= $%d", len(args)+1))
		args = append(args, *filters.StartTime)
	}
	if filters.EndTime != nil {
		conditions = append(conditions, fmt.Sprintf("ul.created_at < $%d", len(args)+1))
		args = append(args, *filters.EndTime)
	}
	return conditions, args
}
