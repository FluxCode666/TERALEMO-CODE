package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPlatformAndFamilyFiltersBypassPreaggregatedTrend(t *testing.T) {
	for _, filters := range []usagestats.UsageLogFilters{{Platform: "openai"}, {ModelFamily: "gpt"}} {
		require.False(t, shouldUsePreaggregatedTrend("day", 0, 0, 0, 0, "", nil, nil, nil, "", nil, nil, filters))
	}
}

func TestBuildUsageCleanupWherePlatformAndFamily(t *testing.T) {
	platform, family, unknown := "openai", "gpt", "unknown"
	where, args := buildUsageCleanupWhere(service.UsageCleanupFilters{Platform: &platform, ModelFamily: &family})
	require.Contains(t, where, "FROM accounts WHERE platform = $1")
	require.Contains(t, where, "~ $2")
	require.Len(t, args, 2)

	where, args = buildUsageCleanupWhere(service.UsageCleanupFilters{ModelFamily: &unknown})
	require.Equal(t, "FALSE", where)
	require.Empty(t, args)
}

func TestBuildOpsErrorLogsWhereModelFamily(t *testing.T) {
	where, args := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{ModelFamily: "claude"})
	require.Contains(t, where, "LOWER(COALESCE(e.requested_model, e.model, '')) ~ $1")
	require.Len(t, args, 1)
}
