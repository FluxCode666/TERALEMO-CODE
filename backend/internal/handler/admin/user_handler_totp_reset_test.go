package admin

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type totpResetUserRepoStub struct {
	service.UserRepository
	users    map[int64]*service.User
	disabled []int64
}

func (r *totpResetUserRepoStub) GetByID(_ context.Context, id int64) (*service.User, error) {
	user, ok := r.users[id]
	if !ok {
		return nil, service.ErrUserNotFound
	}
	clone := *user
	return &clone, nil
}

func (r *totpResetUserRepoStub) DisableTotp(_ context.Context, id int64) error {
	r.disabled = append(r.disabled, id)
	return nil
}

func (r *totpResetUserRepoStub) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

type totpResetCacheStub struct {
	service.TotpCache
	granted bool
}

func (c *totpResetCacheStub) HasStepUpGrant(context.Context, int64, string) (bool, error) {
	return c.granted, nil
}
func (c *totpResetCacheStub) DeleteSetupSession(context.Context, int64) error  { return nil }
func (c *totpResetCacheStub) ClearVerifyAttempts(context.Context, int64) error { return nil }

type totpResetRevokerStub struct{ revoked []int64 }

func (r *totpResetRevokerStub) RevokeAllUserTokens(_ context.Context, id int64) error {
	r.revoked = append(r.revoked, id)
	return nil
}

func setupTotpResetRouter(t *testing.T, authMethod string, granted bool) (*gin.Engine, *totpResetUserRepoStub, *totpResetRevokerStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &totpResetUserRepoStub{users: map[int64]*service.User{
		1: {ID: 1, Role: service.RoleAdmin, TotpEnabled: true},
		2: {ID: 2, Role: service.RoleUser, TotpEnabled: true},
		3: {ID: 3, Role: service.RoleUser},
	}}
	revoker := &totpResetRevokerStub{}
	totpSvc := service.NewTotpService(repo, nil, &totpResetCacheStub{granted: granted}, nil, nil, nil)
	// settingService 为 nil：接口不得依赖 step-up 开关，必须始终校验。
	h := NewUserHandler(newStubAdminService(), nil, nil, nil, totpSvc, service.NewUserService(repo, nil, nil, nil), nil)
	h.SetSessionRevoker(revoker)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("auth_method", authMethod)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	})
	router.POST("/api/v1/admin/users/:id/totp/reset", h.ResetTotp)
	return router, repo, revoker
}

func TestResetTotpClearsTargetAfterStepUp(t *testing.T) {
	router, repo, revoker := setupTotpResetRouter(t, service.AuditAuthMethodJWT, true)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/admin/users/2/totp/reset", nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{2}, repo.disabled)
	require.Equal(t, []int64{2}, revoker.revoked)
}

func TestResetTotpRejections(t *testing.T) {
	tests := []struct {
		name, authMethod, target string
		granted                  bool
		status                   int
		reason                   string
	}{
		{"needs step-up", service.AuditAuthMethodJWT, "2", false, http.StatusForbidden, "STEP_UP_REQUIRED"},
		{"admin api key", service.AuditAuthMethodAdminAPIKey, "2", true, http.StatusForbidden, "STEP_UP_ADMIN_API_KEY_FORBIDDEN"},
		{"self", service.AuditAuthMethodJWT, "1", true, http.StatusBadRequest, "TOTP_RESET_SELF"},
		{"not bound", service.AuditAuthMethodJWT, "3", true, http.StatusBadRequest, "TOTP_NOT_SETUP"},
		{"unknown user", service.AuditAuthMethodJWT, "99", true, http.StatusNotFound, ""},
		{"invalid id", service.AuditAuthMethodJWT, "abc", true, http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router, repo, revoker := setupTotpResetRouter(t, tt.authMethod, tt.granted)

			rec := doJSON(t, router, http.MethodPost, "/api/v1/admin/users/"+tt.target+"/totp/reset", nil)

			require.Equal(t, tt.status, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tt.reason)
			require.Empty(t, repo.disabled)
			require.Empty(t, revoker.revoked)
		})
	}
}
