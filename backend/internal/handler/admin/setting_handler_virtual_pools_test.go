package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type virtualPoolSettingHandlerRepoStub struct {
	values map[string]string
}

func (s *virtualPoolSettingHandlerRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	if v, ok := s.values[key]; ok {
		return &service.Setting{Key: key, Value: v}, nil
	}
	return nil, service.ErrSettingNotFound
}

func (s *virtualPoolSettingHandlerRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := s.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (s *virtualPoolSettingHandlerRepoStub) Set(_ context.Context, key, value string) error {
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

func (s *virtualPoolSettingHandlerRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (s *virtualPoolSettingHandlerRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		_ = s.Set(context.Background(), k, v)
	}
	return nil
}

func (s *virtualPoolSettingHandlerRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}

func (s *virtualPoolSettingHandlerRepoStub) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

type virtualPoolBindingReaderStub struct {
	boundByPool map[string][]service.Account
}

func (r *virtualPoolBindingReaderStub) FindByExtraField(_ context.Context, key string, value any) ([]service.Account, error) {
	if key != service.VirtualPoolExtraKey {
		return nil, nil
	}
	poolID, _ := value.(string)
	return r.boundByPool[poolID], nil
}

func TestSettingHandler_VirtualPoolsCRUDValidationAndDeleteProtection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &virtualPoolSettingHandlerRepoStub{values: map[string]string{}}
	bindingReader := &virtualPoolBindingReaderStub{boundByPool: map[string][]service.Account{}}
	settingSvc := service.NewSettingService(repo, &config.Config{})
	settingSvc.SetVirtualPoolAccountBindingReader(bindingReader)
	h := NewSettingHandler(settingSvc, nil, nil, nil, nil, nil, nil)

	router := gin.New()
	router.GET("/api/v1/admin/settings/virtual-pools", h.GetVirtualPools)
	router.PUT("/api/v1/admin/settings/virtual-pools", h.UpdateVirtualPools)

	// Initially empty array.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/virtual-pools", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var listResp struct {
		Code int                               `json:"code"`
		Data []service.VirtualPoolRegistration `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listResp))
	require.Equal(t, 0, listResp.Code)
	require.Empty(t, listResp.Data)

	// Reject null body.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/virtual-pools", bytes.NewBufferString("null")))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Save two pools (one enabled, one disabled).
	payload := `[{"id":"pool-b","name":"Pool B","enabled":false,"base_url":"http://127.0.0.1:8789"},{"id":"pool-a","name":"Pool A","enabled":true,"base_url":"http://127.0.0.1:8788"}]`
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/virtual-pools", bytes.NewBufferString(payload)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "write_token")

	// Query enabled_only=true returns only pool-a.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/virtual-pools?enabled_only=true", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listResp))
	require.Len(t, listResp.Data, 1)
	require.Equal(t, "pool-a", listResp.Data[0].ID)

	// Delete protection returns 409 Conflict when an account is still bound.
	bindingReader.boundByPool["pool-a"] = []service.Account{
		{ID: 10, Platform: service.PlatformAnthropic, Extra: map[string]any{service.VirtualPoolExtraKey: "pool-a"}},
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/virtual-pools", bytes.NewBufferString(`[{"id":"pool-b","name":"Pool B","enabled":false}]`)))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "VIRTUAL_POOL_IN_USE")

	// After unbinding, deletion succeeds with 200 OK.
	delete(bindingReader.boundByPool, "pool-a")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/virtual-pools", bytes.NewBufferString(`[{"id":"pool-b","name":"Pool B","enabled":false}]`)))
	require.Equal(t, http.StatusOK, rec.Code)
}
