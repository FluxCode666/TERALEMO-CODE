//go:build unit

package repository

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestListAlertGroupErrorStatsQueryAndArgs(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 17, 6, 34, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	groupID := int64(5)

	mock.ExpectQuery(`error_type = ANY\(\$5\) OR LOWER\(COALESCE\(error_message, ''\)\) LIKE ANY\(\$6\)(?s:.*)WHERE e\.upstream_excl > 0`).
		WithArgs(start, end, groupID, "openai", sqlmock.AnyArg(), sqlmock.AnyArg(), start, end, groupID, "openai", 3).
		WillReturnRows(sqlmock.NewRows([]string{"gid", "name", "error_sla", "upstream_excl", "success", "si", "ui"}).
			AddRow(int64(5), "企业分组", int64(2), int64(1), int64(7), int64(1), int64(1)))
	stats, err := repo.ListAlertGroupErrorStats(t.Context(), &service.OpsDashboardFilter{
		StartTime: start, EndTime: end, GroupID: &groupID, Platform: "OpenAI",
	}, true, 0)
	require.NoError(t, err)
	require.Equal(t, []*service.OpsAlertGroupErrorStat{{GroupID: 5, GroupName: "企业分组", ErrorCount: 2, UpstreamErrors: 1, SuccessCount: 7,
		InterceptedErrors: 1, InterceptedUpstream: 1}}, stats)
	require.NoError(t, mock.ExpectationsWereMet())

	mock.ExpectQuery(regexp.QuoteMeta("ORDER BY e.error_sla DESC")).
		WithArgs(start, end, sqlmock.AnyArg(), sqlmock.AnyArg(), start, end, 2).
		WillReturnRows(sqlmock.NewRows([]string{"gid", "name", "error_sla", "upstream_excl", "success", "si", "ui"}))
	stats, err = repo.ListAlertGroupErrorStats(t.Context(), &service.OpsDashboardFilter{StartTime: start, EndTime: end}, false, 2)
	require.NoError(t, err)
	require.Empty(t, stats)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBuildOpsErrorLogsWhereNoGroup(t *testing.T) {
	groupID := int64(5)
	where, _ := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{NoGroup: true})
	require.Contains(t, where, "e.group_id IS NULL")
	where, args := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{NoGroup: true, GroupID: &groupID})
	require.False(t, strings.Contains(where, "IS NULL"))
	require.Contains(t, args, groupID)
}
