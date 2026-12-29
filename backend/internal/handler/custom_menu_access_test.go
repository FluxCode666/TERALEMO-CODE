//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const customMenuAccessFixture = `[
	{"id":"all","label":"All","url":"md:all","visibility":"user","sort_order":0},
	{"id":"vip","label":"VIP","url":"md:vip","visibility":"selected_users","allowed_user_ids":[7,8],"sort_order":1},
	{"id":"ops","label":"Ops","url":"md:ops","visibility":"admin","sort_order":2},
	{"id":"shared-a","label":"A","url":"md:shared","visibility":"selected_users","allowed_user_ids":[7],"sort_order":3},
	{"id":"shared-b","label":"B","url":"md:shared","visibility":"selected_users","allowed_user_ids":[9],"sort_order":4},
	{"id":"odd","label":"Odd","url":"md:odd","visibility":"unknown","sort_order":5}
]`

type customMenuSettingRepoStub struct {
	service.SettingRepository
}

func (customMenuSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if key == service.SettingKeyCustomMenuItems {
		return customMenuAccessFixture, nil
	}
	return "", service.ErrSettingNotFound
}

func (customMenuSettingRepoStub) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{service.SettingKeyCustomMenuItems: customMenuAccessFixture}, nil
}

func menuItemIDs(items []dto.CustomMenuItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestPublicSettingsNeverExposeRestrictedMenuItems(t *testing.T) {
	require.Equal(t, []string{"all"}, menuItemIDs(dto.ParseUserVisibleMenuItems(customMenuAccessFixture)))

	// 首页 HTML 注入走另一条过滤路径，同样不能泄露。
	svc := service.NewSettingService(customMenuSettingRepoStub{}, &config.Config{})
	injected, err := svc.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	raw, err := json.Marshal(injected)
	require.NoError(t, err)
	var payload struct {
		Items []dto.CustomMenuItem `json:"custom_menu_items"`
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.Equal(t, []string{"all"}, menuItemIDs(payload.Items))
	require.NotContains(t, string(raw), "allowed_user_ids")
}

func TestGetCurrentUserReturnsOnlyGrantedMenuItems(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name   string
		userID int64
		role   string
		want   []string
	}{
		{"granted user", 7, service.RoleUser, []string{"vip", "shared-a"}},
		{"other user", 10, service.RoleUser, []string{}},
		{"admin uses admin settings instead", 7, service.RoleAdmin, []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &userHandlerRepoStub{user: &service.User{ID: tt.userID, Email: "u@example.com", Role: tt.role, Status: service.StatusActive}}
			h := &AuthHandler{
				userService: service.NewUserService(repo, nil, nil, nil),
				settingSvc:  service.NewSettingService(customMenuSettingRepoStub{}, &config.Config{}),
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: tt.userID})

			h.GetCurrentUser(c)

			require.Equal(t, http.StatusOK, rec.Code)
			require.NotContains(t, rec.Body.String(), "allowed_user_ids")
			var body struct {
				Data struct {
					Items []dto.CustomMenuItem `json:"custom_menu_items"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, tt.want, menuItemIDs(body.Data.Items))
		})
	}
}

func TestPageContentFollowsMenuVisibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dataDir := t.TempDir()
	h := NewPageHandler(dataDir, service.NewSettingService(customMenuSettingRepoStub{}, &config.Config{}))
	for _, slug := range []string{"all", "vip", "ops", "shared", "odd", "unlisted"} {
		require.NoError(t, os.WriteFile(filepath.Join(dataDir, "pages", slug+".md"), []byte("# "+slug), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "pages", slug), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dataDir, "pages", slug, "a.png"), []byte("png"), 0o600))
	}

	request := func(path string, userID int64, role string) int {
		router := gin.New()
		router.Use(func(c *gin.Context) {
			if userID > 0 {
				c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
				c.Set(string(middleware2.ContextKeyUserRole), role)
			}
		})
		router.GET("/pages/:slug", h.GetPageContent)
		router.GET("/pages/:slug/images/*filename", h.ServePageImage)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}

	const ok, denied = http.StatusOK, http.StatusNotFound
	for _, tt := range []struct {
		slug                         string
		user7, user9, user10, admin1 int
		image                        int
	}{
		{"all", ok, ok, ok, ok, ok},
		{"vip", ok, denied, denied, ok, denied},
		{"ops", denied, denied, denied, ok, denied},
		{"shared", ok, ok, denied, ok, denied},
		{"odd", denied, denied, denied, ok, denied},
		{"unlisted", denied, denied, denied, denied, denied},
	} {
		t.Run(tt.slug, func(t *testing.T) {
			require.Equal(t, tt.user7, request("/pages/"+tt.slug, 7, service.RoleUser))
			require.Equal(t, tt.user9, request("/pages/"+tt.slug, 9, service.RoleUser))
			require.Equal(t, tt.user10, request("/pages/"+tt.slug, 10, service.RoleUser))
			require.Equal(t, tt.admin1, request("/pages/"+tt.slug, 1, service.RoleAdmin))
			require.Equal(t, tt.image, request("/pages/"+tt.slug+"/images/a.png", 0, ""))
		})
	}
}
