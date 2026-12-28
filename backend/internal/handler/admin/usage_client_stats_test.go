//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type clientStatsRepoStub struct {
	service.UsageLogRepository
	filters usagestats.UsageLogFilters
	groupBy string
	sortBy  string
	limit   int
	calls   int
	items   []service.ClientStatsItem
}

func (s *clientStatsRepoStub) GetClientStats(_ context.Context, f usagestats.UsageLogFilters, groupBy, sortBy string, limit int) ([]service.ClientStatsItem, error) {
	s.calls++
	s.filters = f
	s.groupBy = groupBy
	s.sortBy = sortBy
	s.limit = limit
	return s.items, nil
}

func newClientStatsRouter(repo *clientStatsRepoStub) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	r := gin.New()
	r.GET("/", h.ClientStats)
	return r
}

func TestClientStats_DefaultsAndFilterForwarding(t *testing.T) {
	repo := &clientStatsRepoStub{items: []service.ClientStatsItem{{
		UserAgent: "claude-cli/2.1.7", Requests: 3, Users: 1, TotalTokens: 100, LastSeen: time.Now().UTC(),
	}}}
	router := newClientStatsRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/?start_date=2026-12-01&end_date=2026-12-01&user_id=7&api_key_id=8&account_id=9&group_id=10&model=claude-opus-4-6&request_type=stream&billing_type=0&billing_mode=token&platform=anthropic&model_family=claude&sort_by=total_tokens&limit=100", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, repo.calls)
	require.Equal(t, service.ClientStatsGroupByUA, repo.groupBy)
	require.Equal(t, "total_tokens", repo.sortBy)
	require.Equal(t, 100, repo.limit)
	require.Equal(t, int64(7), repo.filters.UserID)
	require.Equal(t, int64(8), repo.filters.APIKeyID)
	require.Equal(t, int64(9), repo.filters.AccountID)
	require.Equal(t, int64(10), repo.filters.GroupID)
	require.Equal(t, "claude-opus-4-6", repo.filters.Model)
	require.NotNil(t, repo.filters.RequestType)
	require.Equal(t, int16(service.RequestTypeStream), *repo.filters.RequestType)
	require.NotNil(t, repo.filters.BillingType)
	require.Equal(t, int8(0), *repo.filters.BillingType)
	require.Equal(t, "token", repo.filters.BillingMode)
	require.Equal(t, "anthropic", repo.filters.Platform)
	require.Equal(t, "claude", repo.filters.ModelFamily)
	require.NotNil(t, repo.filters.StartTime)
	require.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local), *repo.filters.StartTime)
	require.NotNil(t, repo.filters.EndTime)
	require.Equal(t, time.Date(2026, 12, 2, 0, 0, 0, 0, time.Local), *repo.filters.EndTime)

	var envelope struct {
		Data struct {
			Items   []service.ClientStatsItem `json:"items"`
			GroupBy string                    `json:"group_by"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	body := envelope.Data
	require.Len(t, body.Items, 1)
	require.Equal(t, "claude-cli/2.1.7", body.Items[0].UserAgent)
	require.Equal(t, "ua", body.GroupBy)
}

func TestClientStats_RejectsInvalidGroupBy(t *testing.T) {
	repo := &clientStatsRepoStub{}
	router := newClientStatsRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?start_date=2026-12-01&end_date=2026-12-01&group_by=unknown", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 0, repo.calls)
}

func TestClientStats_RequiresDateRange(t *testing.T) {
	repo := &clientStatsRepoStub{}
	rec := httptest.NewRecorder()
	newClientStatsRouter(repo).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?start_date=2026-12-01", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Zero(t, repo.calls)
}
