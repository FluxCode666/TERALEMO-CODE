//go:build unit

package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func clientStatsRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"user_agent", "fingerprint", "device_id",
		"requests", "users", "api_keys",
		"input_tokens", "output_tokens", "cache_tokens", "total_tokens",
		"cost", "actual_cost", "account_cost", "last_seen",
	})
}

func TestGetClientStats_GroupByUA(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	lastSeen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	mock.ExpectQuery(regexp.QuoteMeta("COALESCE(ul.user_agent, '') AS user_agent") + `(?s).*` +
		regexp.QuoteMeta("GROUP BY 1 ORDER BY requests DESC, last_seen DESC LIMIT 50")).
		WithArgs().
		WillReturnRows(clientStatsRows().AddRow(
			"claude-cli/2.1.7", nil, "", int64(12), int64(2), int64(3),
			int64(100), int64(20), int64(5), int64(125), 1.5, 1.2, 1.0, lastSeen,
		))

	items, err := repo.GetClientStats(context.Background(), usagestats.UsageLogFilters{}, "ua", "", 0)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "claude-cli/2.1.7", items[0].UserAgent)
	require.Equal(t, int64(12), items[0].Requests)
	require.Equal(t, int64(2), items[0].Users)
	require.Equal(t, int64(3), items[0].APIKeys)
	require.Equal(t, int64(125), items[0].TotalTokens)
	require.Equal(t, 1.2, items[0].ActualCost)
	require.Equal(t, lastSeen, items[0].LastSeen)
	require.Nil(t, items[0].Fingerprint)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetClientStats_GroupByFingerprintJoinsDictionary(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	lastSeen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fpJSON := []byte(`{"sdk_lang":"js","os":"MacOS","x_app":"cli","device_id":"dev-1"}`)

	mock.ExpectQuery(`LEFT JOIN client_fingerprints cf ON cf\.id = ul\.client_fingerprint_id.*` +
		regexp.QuoteMeta("GROUP BY 1, 2 ORDER BY total_tokens DESC, last_seen DESC LIMIT 10")).
		WithArgs().
		WillReturnRows(clientStatsRows().AddRow(
			"claude-cli/2.1.7", fpJSON, "", int64(1), int64(1), int64(1),
			int64(1), int64(1), int64(0), int64(2), 0.1, 0.1, 0.1, lastSeen,
		))

	items, err := repo.GetClientStats(context.Background(), usagestats.UsageLogFilters{}, service.ClientStatsGroupByFingerprint, "total_tokens", 10)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NotNil(t, items[0].Fingerprint)
	require.Equal(t, "js", items[0].Fingerprint.SDKLang)
	require.Equal(t, "MacOS", items[0].Fingerprint.OS)
	require.Equal(t, "cli", items[0].Fingerprint.XApp)
	require.Equal(t, "dev-1", items[0].Fingerprint.DeviceID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetClientStats_GroupByDevice(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}

	mock.ExpectQuery(regexp.QuoteMeta("COALESCE(cf.fingerprint->>'device_id', '') AS device_id") + `(?s).*` +
		regexp.QuoteMeta("GROUP BY 3 ORDER BY requests DESC, last_seen DESC LIMIT 200")).
		WithArgs().
		WillReturnRows(clientStatsRows().AddRow(
			"", nil, "dev-1", int64(5), int64(1), int64(1),
			int64(0), int64(0), int64(0), int64(0), 0.0, 0.0, 0.0, time.Now().UTC(),
		))

	items, err := repo.GetClientStats(context.Background(), usagestats.UsageLogFilters{}, service.ClientStatsGroupByDevice, "bogus", 999)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "dev-1", items[0].DeviceID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetClientStats_AppliesSharedFilters(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rt := int16(service.RequestTypeStream)

	mock.ExpectQuery(`(?s)FROM usage_logs ul LEFT JOIN client_fingerprints cf ON cf\.id = ul\.client_fingerprint_id\s+WHERE .*`).
		WithArgs(
			int64(7),             // user_id
			int64(8),             // api_key_id
			int64(9),             // account_id
			int64(10),            // group_id
			"claude-opus-4-6",    // model
			rt,                   // request_type
			"anthropic",          // platform
			"(^|[/.:@])(claude)", // model_family
			start,                // created_at >=
			end,                  // created_at <
		).
		WillReturnRows(clientStatsRows())

	_, err := repo.GetClientStats(context.Background(), usagestats.UsageLogFilters{
		UserID:            7,
		APIKeyID:          8,
		AccountID:         9,
		GroupID:           10,
		Model:             "claude-opus-4-6",
		ModelFilterSource: usagestats.ModelSourceRequested,
		RequestType:       &rt,
		Platform:          "anthropic",
		ModelFamily:       "claude",
		StartTime:         &start,
		EndTime:           &end,
	}, service.ClientStatsGroupByFingerprint, "requests", 50)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// 字典写入失败（含事务已开启时）不得影响用量行写入，且不得进入调用方事务。
func TestCreate_FingerprintWriteFailureDoesNotBlockUsageLog(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUsageLogRepositoryWithSQL(nil, db)
	repo.db = nil // 走 createSingle
	createdAt := time.Now().UTC()
	mock.ExpectExec("INSERT INTO client_fingerprints").WillReturnError(errors.New("boom"))
	mock.ExpectQuery("INSERT INTO usage_logs").
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(1), createdAt))

	log := &service.UsageLog{UserID: 1, APIKeyID: 2, AccountID: 3, RequestID: "fp-fail", Model: "m",
		ClientFingerprint: &service.ClientFingerprint{XApp: "cli"}, CreatedAt: createdAt}
	inserted, err := repo.Create(context.Background(), log)
	require.NoError(t, err)
	require.True(t, inserted)
	require.NotNil(t, log.ClientFingerprintID)
	require.Zero(t, repo.knownFingerprints.ItemCount(), "failed write must be retried next time")
	require.NoError(t, mock.ExpectationsWereMet())
}
