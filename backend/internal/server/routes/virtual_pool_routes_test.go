//go:build unit

package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type virtualPoolRouteSettingRepo struct {
	values map[string]string
}

func (r *virtualPoolRouteSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}
func (r *virtualPoolRouteSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}
func (r *virtualPoolRouteSettingRepo) Set(_ context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}
func (r *virtualPoolRouteSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (r *virtualPoolRouteSettingRepo) SetMultiple(context.Context, map[string]string) error {
	return nil
}
func (r *virtualPoolRouteSettingRepo) GetAll(context.Context) (map[string]string, error) {
	return map[string]string{}, nil
}
func (r *virtualPoolRouteSettingRepo) Delete(context.Context, string) error { return nil }

func TestVirtualPoolAdminRoutes_RequireAdminAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &virtualPoolRouteSettingRepo{values: map[string]string{}}
	settingSvc := service.NewSettingService(repo, &config.Config{})
	settingHandler := admin.NewSettingHandler(settingSvc, nil, nil, nil, nil, nil, nil)

	adminAuth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		if c.GetHeader("X-Test-Role") != "admin" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin required"})
			return
		}
		c.Next()
	})
	noopAudit := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })

	router := gin.New()
	v1 := router.Group("/api/v1")
	adminGroup := v1.Group("/admin")
	adminGroup.Use(gin.HandlerFunc(adminAuth))
	adminGroup.Use(gin.HandlerFunc(noopAudit))
	registerSettingsRoutes(adminGroup, &handler.Handlers{
		Admin: &handler.AdminHandlers{
			Setting: settingHandler,
		},
	})

	// Non-admin user cannot read or write virtual pool config.
	for _, tc := range []struct {
		method string
		body   string
	}{
		{http.MethodGet, ""},
		{http.MethodPut, `[{"id":"pool-1","name":"Pool 1","enabled":true}]`},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "/api/v1/admin/settings/virtual-pools", strings.NewReader(tc.body))
		req.Header.Set("X-Test-Role", "user")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code)
	}

	// Admin user can persist and read back.
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/virtual-pools", strings.NewReader(`[{"id":"pool-1","name":"Pool 1","enabled":true,"base_url":"http://127.0.0.1:8788"}]`))
	putReq.Header.Set("X-Test-Role", "admin")
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)
	require.Contains(t, putRec.Body.String(), `"id":"pool-1"`)

	// Connection test is admin-only as well.
	for role, want := range map[string]int{"user": http.StatusForbidden, "admin": http.StatusOK} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/virtual-pools/pool-1/test", nil)
		req.Header.Set("X-Test-Role", role)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code)
		if role == "admin" {
			require.Contains(t, rec.Body.String(), `"code":"missing_token"`)
		}
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/virtual-pools", nil)
	getReq.Header.Set("X-Test-Role", "admin")
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)
	require.Contains(t, getRec.Body.String(), `"id":"pool-1"`)
}
