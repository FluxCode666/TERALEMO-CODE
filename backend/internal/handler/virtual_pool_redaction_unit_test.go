//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPublicSettingsAndSSRInjection_RedactVirtualPoolConfiguration(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &gatewayDynamicSettingRepoStub{values: map[string]string{}}
	settingSvc := service.NewSettingService(repo, &config.Config{})
	_, err := settingSvc.SaveVirtualPoolRegistrations(context.Background(), []service.VirtualPoolRegistration{
		{
			ID:      "secret-virtual-pool",
			Name:    "虚拟号池-模拟额度-虚拟消耗",
			BaseURL: "http://127.0.0.1:8788",
			Enabled: true,
		},
	})
	require.NoError(t, err)

	forbidden := []string{
		"virtual_pool",
		"virtual_pool_id",
		"virtual_pool_registrations",
		"secret-virtual-pool",
		"虚拟号池",
		"模拟额度",
		"虚拟消耗",
	}

	// 1. GET /api/v1/settings/public
	h := NewSettingHandler(settingSvc, "test-version")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/settings/public", nil)
	h.GetPublicSettings(c)
	require.Equal(t, http.StatusOK, rec.Code)

	publicBody := strings.ToLower(rec.Body.String())
	for _, token := range forbidden {
		require.NotContains(t, publicBody, strings.ToLower(token), "public settings leaked %q", token)
	}

	// 2. SSR HTML injection payload
	injected, err := settingSvc.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	injectedBytes, err := json.Marshal(injected)
	require.NoError(t, err)
	injectedBody := strings.ToLower(string(injectedBytes))
	for _, token := range forbidden {
		require.NotContains(t, injectedBody, strings.ToLower(token), "SSR injection leaked %q", token)
	}
}
