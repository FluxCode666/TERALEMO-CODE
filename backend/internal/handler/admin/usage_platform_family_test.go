package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type platformFamilyRepoStub struct {
	service.UsageLogRepository
	seen [][2]string
}

func (s *platformFamilyRepoStub) record(platform, family string) {
	s.seen = append(s.seen, [2]string{platform, family})
}

func (s *platformFamilyRepoStub) ListWithFilters(_ context.Context, _ pagination.PaginationParams, f usagestats.UsageLogFilters) ([]service.UsageLog, *pagination.PaginationResult, error) {
	s.record(f.Platform, f.ModelFamily)
	return nil, &pagination.PaginationResult{}, nil
}

func (s *platformFamilyRepoStub) GetStatsWithFilters(_ context.Context, f usagestats.UsageLogFilters) (*usagestats.UsageStats, error) {
	s.record(f.Platform, f.ModelFamily)
	return &usagestats.UsageStats{}, nil
}

func (s *platformFamilyRepoStub) GetUsageTrendWithUsageFilters(_ context.Context, _, _ time.Time, _ string, f usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	s.record(f.Platform, f.ModelFamily)
	return nil, nil
}

func (s *platformFamilyRepoStub) GetModelStatsWithUsageFiltersBySource(_ context.Context, _, _ time.Time, f usagestats.UsageLogFilters, _ string) ([]usagestats.ModelStat, error) {
	s.record(f.Platform, f.ModelFamily)
	return nil, nil
}

func (s *platformFamilyRepoStub) GetGroupStatsWithUsageFilters(_ context.Context, _, _ time.Time, f usagestats.UsageLogFilters) ([]usagestats.GroupStat, error) {
	s.record(f.Platform, f.ModelFamily)
	return nil, nil
}

func (s *platformFamilyRepoStub) GetUserBreakdownStats(_ context.Context, _, _ time.Time, dim usagestats.UserBreakdownDimension, _ int) ([]usagestats.UserBreakdownItem, error) {
	s.record(dim.Platform, dim.ModelFamily)
	return nil, nil
}

func TestUsageEndpointsPlatformAndModelFamily(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &platformFamilyRepoStub{}
	usage := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	dashboard := NewDashboardHandler(service.NewDashboardService(repo, nil, nil, nil), nil)
	for name, tt := range map[string]struct {
		handler gin.HandlerFunc
		extra   string
		calls   int
	}{
		"list":      {usage.List, "", 1},
		"stats":     {usage.Stats, "", 1},
		"trend":     {dashboard.GetUsageTrend, "", 1},
		"models":    {dashboard.GetModelStats, "", 1},
		"groups":    {dashboard.GetGroupStats, "", 1},
		"breakdown": {dashboard.GetUserBreakdown, "", 1},
		"snapshot":  {dashboard.GetSnapshotV2, "&granularity=hour&include_stats=false&include_model_stats=false&include_group_stats=false", 1},
	} {
		t.Run(name, func(t *testing.T) {
			router := gin.New()
			router.GET("/", tt.handler)
			request := func(query string) int {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?start_date=2031-01-01&end_date=2031-01-02"+tt.extra+query, nil))
				return rec.Code
			}
			// 不同取值必须各自回源，不得命中彼此的缓存。
			repo.seen = nil
			require.Equal(t, http.StatusOK, request("&platform=openai&model_family=gpt"))
			require.Equal(t, http.StatusOK, request("&platform=gemini&model_family=gpt"))
			require.Equal(t, http.StatusOK, request("&platform=gemini&model_family=other"))
			require.Equal(t, [][2]string{{"openai", "gpt"}, {"gemini", "gpt"}, {"gemini", "other"}}, repo.seen)

			require.Equal(t, http.StatusBadRequest, request("&platform=nope"))
			require.Equal(t, http.StatusBadRequest, request("&model_family=nope"))
		})
	}
}

func TestCreateCleanupTaskPlatformAndModelFamily(t *testing.T) {
	repo := &cleanupRepoStub{}
	cfg := &config.Config{UsageCleanup: config.UsageCleanupConfig{Enabled: true, MaxRangeDays: 31}}
	router := setupCleanupRouter(service.NewUsageCleanupService(repo, nil, nil, cfg), 7)
	create := func(filter string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage/cleanup-tasks",
			bytes.NewBufferString(`{"start_date":"2026-01-01","end_date":"2026-01-02",`+filter+`}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	require.Equal(t, http.StatusOK, create(`"platform":"openai","model_family":"gpt"`))
	require.Len(t, repo.created, 1)
	require.Equal(t, "openai", *repo.created[0].Filters.Platform)
	require.Equal(t, "gpt", *repo.created[0].Filters.ModelFamily)

	require.Equal(t, http.StatusBadRequest, create(`"platform":"nope"`))
	require.Equal(t, http.StatusBadRequest, create(`"model_family":"nope"`))
	require.Len(t, repo.created, 1)
}
