//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageLog_ClientFingerprintPersistenceAndStats(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)

	user := mustCreateUser(t, client, &service.User{Email: "client-stats@test.com"})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-client-stats", Name: "client-stats"})
	account := mustCreateAccount(t, client, &service.Account{Name: "cs-anthropic", Platform: service.PlatformAnthropic})
	group := mustCreateGroup(t, client, &service.Group{Name: "cs-group", Platform: service.PlatformAnthropic})

	now := time.Now().UTC().Truncate(time.Second)
	// 两个指纹的 ID 必须一正一负，确保负 ID 也能正确关联。
	claudeFP := &service.ClientFingerprint{
		SDKLang: "js", SDKVersion: "0.60.0", OS: "MacOS", Arch: "arm64",
		XApp: "cli", ClientVersion: "2.1.7", DeviceID: "dev-aaaa",
	}
	codexFP := &service.ClientFingerprint{Originator: "codex_cli_rs", OS: "Linux", DeviceID: "dev-bbbb"}
	claudeUA := "claude-cli/2.1.7 (external, cli)"
	codexUA := "codex_cli_rs/0.88.0"

	rows := []struct {
		requestID string
		ua        *string
		fp        *service.ClientFingerprint
		in, out   int
		cost      float64
		createdAt time.Time
	}{
		{"cs-1", &claudeUA, claudeFP, 10, 5, 0.8, now.Add(-2 * time.Hour)},
		{"cs-2", &claudeUA, claudeFP, 20, 10, 0.2, now.Add(-1 * time.Hour)},
		{"cs-3", &codexUA, codexFP, 5, 5, 0.5, now},
		{"cs-4", &codexUA, nil, 1, 1, 0.1, now},
	}
	for _, r := range rows {
		_, err := repo.Create(ctx, &service.UsageLog{
			UserID: user.ID, APIKeyID: apiKey.ID, AccountID: account.ID, GroupID: &group.ID,
			RequestID: r.requestID, Model: "claude-opus-4-6", RequestedModel: "claude-opus-4-6",
			UserAgent: r.ua, ClientFingerprint: r.fp,
			InputTokens: r.in, OutputTokens: r.out,
			TotalCost: r.cost, ActualCost: r.cost, RateMultiplier: 1,
			CreatedAt: r.createdAt,
		})
		require.NoError(t, err)
	}

	claudeID, _, err := claudeFP.Encode()
	require.NoError(t, err)
	codexID, _, err := codexFP.Encode()
	require.NoError(t, err)
	require.NotEqual(t, claudeID < 0, codexID < 0, "fixture must cover both ID signs")

	// 同一指纹只写一行字典。
	var dictionaryRows int
	require.NoError(t, scanSingleRow(ctx, tx.Client(), `SELECT COUNT(*) FROM client_fingerprints`, nil, &dictionaryRows))
	require.Equal(t, 2, dictionaryRows)

	start, end := now.Add(-24*time.Hour), now.Add(time.Hour)
	filters := usagestats.UsageLogFilters{UserID: user.ID, StartTime: &start, EndTime: &end}

	t.Run("group by ua", func(t *testing.T) {
		items, err := repo.GetClientStats(ctx, filters, service.ClientStatsGroupByUA, "requests", 50)
		require.NoError(t, err)
		require.Len(t, items, 2)
		byUA := map[string]service.ClientStatsItem{}
		for _, item := range items {
			byUA[item.UserAgent] = item
		}

		claude := byUA[claudeUA]
		require.Equal(t, int64(2), claude.Requests)
		require.Equal(t, int64(1), claude.Users)
		require.Equal(t, int64(45), claude.TotalTokens)
		require.InDelta(t, 1.0, claude.ActualCost, 1e-9)
		require.True(t, claude.LastSeen.Equal(now.Add(-1*time.Hour)))
		require.Nil(t, claude.Fingerprint)

		codex := byUA[codexUA]
		require.Equal(t, int64(2), codex.Requests)
		require.Equal(t, int64(12), codex.TotalTokens)
	})

	t.Run("group by fingerprint", func(t *testing.T) {
		items, err := repo.GetClientStats(ctx, filters, service.ClientStatsGroupByFingerprint, "requests", 50)
		require.NoError(t, err)
		require.Len(t, items, 3)

		var claude *service.ClientStatsItem
		var noFP *service.ClientStatsItem
		for i := range items {
			switch items[i].UserAgent {
			case claudeUA:
				claude = &items[i]
			case codexUA:
				if items[i].Fingerprint == nil {
					noFP = &items[i]
				}
			}
		}
		require.NotNil(t, claude)
		require.NotNil(t, claude.Fingerprint)
		require.Equal(t, "js", claude.Fingerprint.SDKLang)
		require.Equal(t, "MacOS", claude.Fingerprint.OS)
		require.Equal(t, "dev-aaaa", claude.Fingerprint.DeviceID)
		require.Equal(t, int64(2), claude.Requests)
		require.NotNil(t, noFP, "rows without fingerprint must form their own group")
		require.Nil(t, noFP.Fingerprint)
		require.Equal(t, int64(1), noFP.Requests)

	})

	t.Run("group by device", func(t *testing.T) {
		items, err := repo.GetClientStats(ctx, filters, service.ClientStatsGroupByDevice, "requests", 50)
		require.NoError(t, err)
		require.Len(t, items, 3)
		byDevice := map[string]int64{}
		for _, item := range items {
			byDevice[item.DeviceID] = item.Requests
		}
		require.Equal(t, int64(2), byDevice["dev-aaaa"])
		require.Equal(t, int64(1), byDevice["dev-bbbb"])
		require.Equal(t, int64(1), byDevice[""])
	})

	t.Run("usage list hydrates fingerprint", func(t *testing.T) {
		f := filters
		f.ExactTotal = true
		logs, _, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, f)
		require.NoError(t, err)
		require.Len(t, logs, 4)
		for _, log := range logs {
			switch log.RequestID {
			case "cs-1", "cs-2":
				require.Equal(t, claudeFP, log.ClientFingerprint)
			case "cs-3":
				require.Equal(t, codexFP, log.ClientFingerprint)
			default:
				require.Nil(t, log.ClientFingerprint)
			}
		}
	})
}
