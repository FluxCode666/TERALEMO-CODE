//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type virtualPoolFixtureAccountRepo struct{ service.AccountRepository }

func (*virtualPoolFixtureAccountRepo) SetError(context.Context, int64, string) error { return nil }

type virtualPoolFixtureUpstream struct {
	respond func(int64) *http.Response
	calls   []int64
}

func (u *virtualPoolFixtureUpstream) Do(request *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	return u.DoWithTLS(request, proxy, accountID, concurrency, nil)
}

func (u *virtualPoolFixtureUpstream) DoWithTLS(_ *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	return u.respond(accountID), nil
}

func TestGatewayMessagesVirtualPoolFinalEvents(t *testing.T) {
	const (
		responseBody = `{"id":"synthetic-message","model":"claude-sonnet-4-5","usage":{"input_tokens":7,"output_tokens":2,"cache_creation_input_tokens":3,"cache_read_input_tokens":4}}`
		streamBody   = `data: {"type":"message_start","message":{"usage":{"input_tokens":7,"cache_creation_input_tokens":3,"cache_read_input_tokens":4}}}` + "\n\n"
		errorBody    = `{"type":"error","error":{"type":"invalid_request_error","message":"synthetic rejection"}}`
	)
	for _, tc := range []struct {
		name         string
		failover     bool
		stream       bool
		upstreamCode int
		upstreamID   string
		upstreamBody string
		wantStatus   string
		disabled     bool
		unbound      bool
		normal       bool
		blockedPool  bool
	}{
		{name: "success after failover", failover: true, upstreamCode: http.StatusOK, upstreamID: "final-third-party-id", upstreamBody: responseBody, wantStatus: "success"},
		{name: "interrupted stream", stream: true, upstreamCode: http.StatusOK, upstreamID: "final-stream-id", upstreamBody: streamBody, wantStatus: "interrupted"},
		{name: "stream terminal error", stream: true, upstreamCode: http.StatusOK, upstreamID: "final-stream-error-id", upstreamBody: streamBody + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", wantStatus: "interrupted"},
		{name: "normal forward terminal error", normal: true, stream: true, upstreamCode: http.StatusOK, upstreamID: "normal-error-id", upstreamBody: streamBody + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", wantStatus: "interrupted"},
		{name: "failure without usage or ID", upstreamCode: http.StatusBadRequest, upstreamBody: errorBody, wantStatus: "failed"},
		{name: "reporter disabled", upstreamCode: http.StatusOK, upstreamBody: responseBody, disabled: true},
		{name: "final account unbound", failover: true, upstreamCode: http.StatusOK, upstreamBody: responseBody, unbound: true},
		{name: "healthy upstream with blocked pool", upstreamCode: http.StatusOK, upstreamBody: responseBody, blockedPool: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := make(chan map[string]any, 3)
			poolEntered := make(chan struct{}, 3)
			releasePool := make(chan struct{})
			pool := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if tc.blockedPool {
					poolEntered <- struct{}{}
					select {
					case <-releasePool:
					case <-request.Context().Done():
					}
					return
				}
				var event map[string]any
				if err := json.NewDecoder(request.Body).Decode(&event); err != nil {
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				events <- event
			}))
			defer pool.Close()
			defer close(releasePool)
			fixture := &virtualPoolFixtureUpstream{respond: func(accountID int64) *http.Response {
				status, body, id := tc.upstreamCode, tc.upstreamBody, tc.upstreamID
				if tc.failover && accountID == 101 {
					status, body, id = http.StatusServiceUnavailable, errorBody, "discarded-attempt-id"
				}
				headers := http.Header{}
				if id != "" {
					headers.Set("Request-Id", id)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: headers}
			}}
			group := &service.Group{ID: 201, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true}
			account := func(id int64, priority int, poolID string) *service.Account {
				return &service.Account{ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials:   map[string]any{"api_key": "synthetic-fixture", "base_url": "https://fixture.invalid", "custom_error_codes_enabled": true, "custom_error_codes": []any{float64(503)}},
					Extra:         map[string]any{"virtual_pool_id": poolID, "anthropic_passthrough": !tc.normal},
					AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: group.ID}},
				}
			}
			accounts := []*service.Account{account(102, 2, "final-pool")}
			if tc.unbound {
				delete(accounts[0].Extra, "virtual_pool_id")
			}
			if tc.failover {
				accounts = append(accounts, account(101, 1, "first-pool"))
			}
			h, cleanup := newTestGatewayHandlerWithUpstream(t, group, accounts, fixture)
			defer cleanup()
			h.virtualPoolReporter = service.NewVirtualPoolReporter(&config.Config{Gateway: config.GatewayConfig{VirtualPool: config.VirtualPoolConfig{
				Enabled: !tc.disabled, BaseURL: pool.URL, WriteToken: "synthetic-writer",
			}}})
			defer h.virtualPoolReporter.Stop()
			apiKey := &service.APIKey{ID: 301, UserID: 401, GroupID: &group.ID, Group: group, User: &service.User{ID: 401}}
			router := gin.New()
			router.POST("/v1/messages", middleware.RequestLogger(), middleware.ClientRequestID(), func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 401, Concurrency: 1})
				h.Messages(c)
			})
			stream := "false"
			if tc.stream {
				stream = "true"
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":20,"stream":`+stream+`,"messages":[{"role":"user","content":"synthetic-request-not-for-reporting"}]}`))
			request.Header.Set("X-Claude-Code-Session-Id", "synthetic-session-not-for-reporting")
			response := httptest.NewRecorder()
			if tc.blockedPool {
				handlerDone := make(chan struct{})
				go func() {
					router.ServeHTTP(response, request)
					close(handlerDone)
				}()
				select {
				case <-poolEntered:
				case <-time.After(time.Second):
					t.Fatal("report was not delivered to the local pool")
				}
				select {
				case <-handlerDone:
				case <-time.After(time.Second):
					t.Fatal("Claude response waited for the blocked virtual pool")
				}
				require.Equal(t, http.StatusOK, response.Code)
				require.Equal(t, responseBody, response.Body.String())
				return
			}
			router.ServeHTTP(response, request)
			if tc.failover {
				require.Equal(t, []int64{101, 102}, fixture.calls)
				require.Equal(t, responseBody, response.Body.String())
			}
			if tc.stream {
				require.Contains(t, response.Body.String(), "message_start")
			}
			if tc.disabled || tc.unbound {
				require.Equal(t, responseBody, response.Body.String())
				require.Never(t, func() bool { return len(events) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
				return
			}
			select {
			case event := <-events:
				require.Equal(t, "final-pool", event["pool_id"])
				require.Equal(t, tc.wantStatus, event["status"])
				require.Equal(t, response.Header().Get("X-Client-Request-Id"), event["sub2api_client_request_id"])
				require.Equal(t, response.Header().Get("X-Request-Id"), event["sub2api_request_id"])
				require.Equal(t, float64(response.Code), event["status_code"])
				require.NotEmpty(t, event["session_key"])
				if tc.upstreamID != "" {
					require.Equal(t, tc.upstreamID, event["upstream_request_id"])
					require.Equal(t, float64(7), event["usage"].(map[string]any)["input_tokens"])
				} else {
					require.Nil(t, event["upstream_request_id"])
					require.Nil(t, event["usage"])
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no virtual pool event")
			}
			require.Never(t, func() bool { return len(events) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
		})
	}
}

type gatewayDynamicSettingRepoStub struct {
	values map[string]string
}

func (r *gatewayDynamicSettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	if v, ok := r.values[key]; ok {
		return &service.Setting{Key: key, Value: v}, nil
	}
	return nil, service.ErrSettingNotFound
}

func (r *gatewayDynamicSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *gatewayDynamicSettingRepoStub) Set(_ context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}

func (r *gatewayDynamicSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *gatewayDynamicSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		_ = r.Set(context.Background(), k, v)
	}
	return nil
}

func (r *gatewayDynamicSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *gatewayDynamicSettingRepoStub) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func TestGatewayMessagesVirtualPoolDynamicHotReload(t *testing.T) {
	const responseBody = `{"id":"synthetic-message","model":"claude-sonnet-4-5","usage":{"input_tokens":9,"output_tokens":4,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`

	pool1Events := make(chan map[string]any, 4)
	pool1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&event))
		pool1Events <- event
		w.WriteHeader(http.StatusOK)
	}))
	defer pool1.Close()

	pool2Events := make(chan map[string]any, 4)
	pool2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&event))
		pool2Events <- event
		w.WriteHeader(http.StatusOK)
	}))
	defer pool2.Close()

	fixture := &virtualPoolFixtureUpstream{respond: func(int64) *http.Response {
		headers := http.Header{}
		headers.Set("Request-Id", "upstream-hot-reload-id")
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(responseBody)),
			Header:     headers,
		}
	}}

	group := &service.Group{ID: 301, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true}
	account := &service.Account{
		ID: 401, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 1, Concurrency: 1,
		Credentials:   map[string]any{"api_key": "synthetic-fixture", "base_url": "https://fixture.invalid"},
		Extra:         map[string]any{service.VirtualPoolExtraKey: "hot-pool", "anthropic_passthrough": true},
		AccountGroups: []service.AccountGroup{{AccountID: 401, GroupID: group.ID}},
	}

	settingRepo := &gatewayDynamicSettingRepoStub{values: map[string]string{}}
	settingSvc := service.NewSettingService(settingRepo, &config.Config{})
	reporter := service.ProvideVirtualPoolReporter(&config.Config{
		Gateway: config.GatewayConfig{
			VirtualPool: config.VirtualPoolConfig{
				Enabled:    false, // default off in static config; dynamically activated via SettingService
				WriteToken: "hot-reload-writer",
			},
		},
	}, settingSvc)
	require.NotNil(t, reporter)
	defer reporter.Stop()

	h, cleanup := newTestGatewayHandlerWithUpstream(t, group, []*service.Account{account}, fixture)
	defer cleanup()
	h.virtualPoolReporter = reporter

	apiKey := &service.APIKey{ID: 501, UserID: 601, GroupID: &group.ID, Group: group, User: &service.User{ID: 601}}
	router := gin.New()
	router.POST("/v1/messages", middleware.RequestLogger(), middleware.ClientRequestID(), func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 601, Concurrency: 1})
		h.Messages(c)
	})

	sendMessage := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"hello"}]}`))
		req.Header.Set("X-Claude-Code-Session-Id", "hot-reload-session")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, responseBody, rec.Body.String())
		// User-facing gateway response must never leak virtual pool fields or headers.
		require.NotContains(t, strings.ToLower(rec.Body.String()), "virtual_pool")
		for k := range rec.Header() {
			require.NotContains(t, strings.ToLower(k), "virtual-pool")
			require.NotContains(t, strings.ToLower(k), "virtual_pool")
		}
		return rec
	}

	// 1. No registered pools yet -> zero events emitted.
	sendMessage()
	require.Never(t, func() bool { return len(pool1Events) > 0 || len(pool2Events) > 0 }, 100*time.Millisecond, 10*time.Millisecond)

	// 2. Register and enable pool pointing at pool1 -> next request immediately delivers to pool1.
	_, err := settingSvc.SaveVirtualPoolRegistrations(context.Background(), []service.VirtualPoolRegistration{
		{ID: "hot-pool", Name: "Hot Pool", BaseURL: pool1.URL, Enabled: true},
	})
	require.NoError(t, err)

	rec1 := sendMessage()
	select {
	case ev := <-pool1Events:
		require.Equal(t, "hot-pool", ev["pool_id"])
		require.Equal(t, rec1.Header().Get("X-Client-Request-Id"), ev["sub2api_client_request_id"])
		require.Equal(t, "upstream-hot-reload-id", ev["upstream_request_id"])
	case <-time.After(2 * time.Second):
		t.Fatal("expected immediate virtual pool event on pool1 after runtime enable")
	}

	// 3. Hot-update pool base_url to pool2 -> next request immediately delivers to pool2.
	_, err = settingSvc.SaveVirtualPoolRegistrations(context.Background(), []service.VirtualPoolRegistration{
		{ID: "hot-pool", Name: "Hot Pool", BaseURL: pool2.URL, Enabled: true},
	})
	require.NoError(t, err)

	rec2 := sendMessage()
	select {
	case ev := <-pool2Events:
		require.Equal(t, "hot-pool", ev["pool_id"])
		require.Equal(t, rec2.Header().Get("X-Client-Request-Id"), ev["sub2api_client_request_id"])
	case <-time.After(2 * time.Second):
		t.Fatal("expected immediate virtual pool event on pool2 after base_url hot update")
	}

	// 4. Disable pool -> next request immediately stops reporting without restart.
	_, err = settingSvc.SaveVirtualPoolRegistrations(context.Background(), []service.VirtualPoolRegistration{
		{ID: "hot-pool", Name: "Hot Pool", BaseURL: pool2.URL, Enabled: false},
	})
	require.NoError(t, err)

	sendMessage()
	require.Never(t, func() bool { return len(pool1Events) > 0 || len(pool2Events) > 0 }, 100*time.Millisecond, 10*time.Millisecond)
}
