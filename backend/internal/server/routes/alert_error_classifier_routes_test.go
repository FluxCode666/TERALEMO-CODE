//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type alertClassifierRouteRepo struct {
	service.OpsRepository
	rule *service.OpsAlertErrorClassifier
	ids  []int64
}

func (repo *alertClassifierRouteRepo) ListAlertErrorClassifiers(context.Context) ([]*service.OpsAlertErrorClassifier, error) {
	classifiers := []*service.OpsAlertErrorClassifier{}
	if repo.rule != nil {
		classifiers = append(classifiers, repo.rule)
	}
	return classifiers, nil
}

func (repo *alertClassifierRouteRepo) CreateAlertErrorClassifier(_ context.Context, rule *service.OpsAlertErrorClassifier) (*service.OpsAlertErrorClassifier, error) {
	rule.ID = 19
	repo.rule = rule
	return rule, nil
}

func (repo *alertClassifierRouteRepo) UpdateAlertErrorClassifier(_ context.Context, rule *service.OpsAlertErrorClassifier) (*service.OpsAlertErrorClassifier, error) {
	repo.rule = rule
	return rule, nil
}

func (repo *alertClassifierRouteRepo) DeleteAlertErrorClassifier(_ context.Context, id int64) error {
	if repo.rule == nil || repo.rule.ID != id {
		return infraerrors.NotFound("ALERT_ERROR_CLASSIFIER_NOT_FOUND", "classifier not found")
	}
	repo.rule = nil
	return nil
}

func (repo *alertClassifierRouteRepo) ReorderAlertErrorClassifiers(_ context.Context, ids []int64) error {
	repo.ids = ids
	return nil
}

func TestAlertErrorClassifierRoutesContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	repo := &alertClassifierRouteRepo{}
	registerAlertErrorClassifierRoutes(router.Group("/api/v1/admin"), &handler.Handlers{Admin: &handler.AdminHandlers{
		AlertErrorClassifier: admin.NewAlertErrorClassifierHandler(service.NewOpsAlertErrorClassifierService(repo)),
	}})
	request := func(method, suffix, body string, status int) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(method, "/api/v1/admin/alert-error-classifiers"+suffix, strings.NewReader(body)))
		require.Equal(t, status, recorder.Code, recorder.Body.String())
		if status != http.StatusOK {
			return ""
		}
		var output struct{ Data json.RawMessage }
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &output))
		return string(output.Data)
	}
	require.JSONEq(t, `{"classifiers":[]}`, request(http.MethodGet, "", "", http.StatusOK))
	request(http.MethodPost, "", `{"name":"blank","severity":"P1"}`, http.StatusBadRequest)
	require.Contains(t, request(http.MethodPost, "", `{"name":" throttle ","severity":"p1","enabled":true,"match_status_codes":[429]}`, http.StatusOK), `"name":"throttle"`)
	request(http.MethodPut, "/oops", `{}`, http.StatusBadRequest)
	require.Contains(t, request(http.MethodPut, "/19", `{"name":"throttle","severity":"P0","enabled":true,"match_status_codes":[429]}`, http.StatusOK), `"severity":"P0"`)
	require.Contains(t, request(http.MethodPut, "/reorder", `{"ids":[19]}`, http.StatusOK), `"classifiers":[{`)
	require.Equal(t, []int64{19}, repo.ids)
	request(http.MethodPost, "/test", `{"message":"`+strings.Repeat("x", 512<<10)+`"}`, http.StatusBadRequest)
	require.Contains(t, request(http.MethodPost, "/test", `{"status_code":429}`, http.StatusOK), `"matched":true`)
	require.JSONEq(t, `{"matched":false,"classifier":null,"checked":1}`, request(http.MethodPost, "/test", `{"status_code":500}`, http.StatusOK))
	require.JSONEq(t, `{"success":true}`, request(http.MethodDelete, "/19", "", http.StatusOK))
	request(http.MethodDelete, "/19", "", http.StatusNotFound)
}
