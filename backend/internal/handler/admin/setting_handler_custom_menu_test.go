package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUpdateSettingsCustomMenuVisibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tooMany := make([]int64, 501)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	tooManyJSON, err := json.Marshal(tooMany)
	require.NoError(t, err)

	for _, tt := range []struct {
		name, visibility, userIDs string
		status                    int
		want                      []int64
	}{
		{"selected users are deduplicated", "selected_users", `[8,7,8]`, http.StatusOK, []int64{7, 8}},
		{"switching to everyone drops the allowlist", "user", `[7]`, http.StatusOK, nil},
		{"switching to admin drops the allowlist", "admin", `[7]`, http.StatusOK, nil},
		{"empty selection", "selected_users", `[]`, http.StatusBadRequest, nil},
		{"invalid user id", "selected_users", `[0,7]`, http.StatusBadRequest, nil},
		{"too many users", "selected_users", string(tooManyJSON), http.StatusBadRequest, nil},
		{"unknown visibility", "everyone", `[]`, http.StatusBadRequest, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &settingHandlerRepoStub{values: map[string]string{}}
			h := NewSettingHandler(service.NewSettingService(repo, &config.Config{}), nil, nil, nil, nil, nil, nil)
			body := fmt.Sprintf(`{"custom_menu_items":[{"id":"docs","label":"Docs","url":"https://example.com","visibility":%q,"allowed_user_ids":%s}]}`, tt.visibility, tt.userIDs)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(body))
			c.Request.Header.Set("Content-Type", "application/json")

			h.UpdateSettings(c)

			require.Equal(t, tt.status, rec.Code, rec.Body.String())
			if tt.status != http.StatusOK {
				require.Empty(t, repo.lastUpdates)
				return
			}
			items := dto.ParseCustomMenuItems(repo.values[service.SettingKeyCustomMenuItems])
			require.Len(t, items, 1)
			require.Equal(t, tt.want, items[0].AllowedUserIDs)
		})
	}
}
