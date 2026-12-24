//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageLog_PlatformAndModelFamilyFilters(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)

	user := mustCreateUser(t, client, &service.User{Email: "platform-family@test.com"})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-platform-family", Name: "platform-family"})
	openaiAccount := mustCreateAccount(t, client, &service.Account{Name: "pf-openai", Platform: service.PlatformOpenAI})
	claudeAccount := mustCreateAccount(t, client, &service.Account{Name: "pf-claude", Platform: service.PlatformAnthropic})
	openaiGroup := mustCreateGroup(t, client, &service.Group{Name: "pf-openai", Platform: service.PlatformOpenAI})
	compositeGroup := mustCreateGroup(t, client, &service.Group{Name: "pf-composite", Platform: service.PlatformComposite})

	now := time.Now().UTC()
	for i, row := range []struct {
		accountID int64
		groupID   *int64
		requested string
		model     string
	}{
		{openaiAccount.ID, &openaiGroup.ID, "gpt-5.4", "gpt-5.4"},
		// 分组平台优先于账号平台；请求模型优先于计费模型。
		{claudeAccount.ID, &openaiGroup.ID, "claude-opus-4-6", "gpt-5.4"},
		// 组合分组取账号平台。
		{claudeAccount.ID, &compositeGroup.ID, "us.anthropic.claude-opus-4-6-v1", "claude-opus-4-6"},
		// 无分组取账号平台。
		{openaiAccount.ID, nil, "Custom-Model", "Custom-Model"},
	} {
		_, err := repo.Create(ctx, &service.UsageLog{
			UserID: user.ID, APIKeyID: apiKey.ID, AccountID: row.accountID, GroupID: row.groupID,
			RequestID: fmt.Sprintf("pf-%d", i), RequestedModel: row.requested, Model: row.model,
			InputTokens: 1, OutputTokens: 1, CreatedAt: now,
		})
		require.NoError(t, err)
	}

	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	for _, tt := range []struct {
		platform, family string
		want             int64
	}{
		{"", "", 4},
		{service.PlatformOpenAI, "", 3},
		{service.PlatformAnthropic, "", 1},
		{service.PlatformComposite, "", 0},
		{"", "gpt", 1},
		{"", "claude", 2},
		{"", "other", 1},
		{service.PlatformOpenAI, "claude", 1},
		{"", "unknown", 0},
	} {
		t.Run(tt.platform+"/"+tt.family, func(t *testing.T) {
			filters := usagestats.UsageLogFilters{
				UserID: user.ID, Platform: tt.platform, ModelFamily: tt.family,
				ModelFilterSource: usagestats.ModelSourceRequested, StartTime: &start, EndTime: &end, ExactTotal: true,
			}
			logs, page, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, filters)
			require.NoError(t, err)
			require.Len(t, logs, int(tt.want))
			require.Equal(t, tt.want, page.Total)

			stats, err := repo.GetStatsWithFilters(ctx, filters)
			require.NoError(t, err)
			require.Equal(t, tt.want, stats.TotalRequests)

			var trendTotal, modelTotal, groupTotal, userTotal int64
			trend, err := repo.GetUsageTrendWithUsageFilters(ctx, start, end, "hour", filters)
			require.NoError(t, err)
			for _, row := range trend {
				trendTotal += row.Requests
			}
			models, err := repo.GetModelStatsWithUsageFiltersBySource(ctx, start, end, filters, usagestats.ModelSourceUpstream)
			require.NoError(t, err)
			for _, row := range models {
				modelTotal += row.Requests
			}
			groups, err := repo.GetGroupStatsWithUsageFilters(ctx, start, end, filters)
			require.NoError(t, err)
			for _, row := range groups {
				groupTotal += row.Requests
			}
			users, err := repo.GetUserBreakdownStats(ctx, start, end, usagestats.UserBreakdownDimension{
				UserID: user.ID, Platform: tt.platform, ModelFamily: tt.family,
			}, 10)
			require.NoError(t, err)
			for _, row := range users {
				userTotal += row.Requests
			}
			require.Equal(t, []int64{tt.want, tt.want, tt.want, tt.want}, []int64{trendTotal, modelTotal, groupTotal, userTotal})
		})
	}

	platform, family := service.PlatformOpenAI, "claude"
	cleanup := &usageCleanupRepository{client: client, sql: tx}
	deleted, err := cleanup.DeleteUsageLogsBatch(ctx, service.UsageCleanupFilters{
		StartTime: start, EndTime: end, UserID: &user.ID, Platform: &platform, ModelFamily: &family,
	}, 100)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)
	stats, err := repo.GetStatsWithFilters(ctx, usagestats.UsageLogFilters{UserID: user.ID})
	require.NoError(t, err)
	require.Equal(t, int64(3), stats.TotalRequests)
}
