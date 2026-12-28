package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// virtualPoolTestEncryptor is a reversible stand-in; key simulates rotating the encryption key.
type virtualPoolTestEncryptor struct{ key string }

func (e *virtualPoolTestEncryptor) Encrypt(plain string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(e.key + "|" + plain)), nil
}

func (e *virtualPoolTestEncryptor) Decrypt(cipher string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(cipher)
	if err != nil {
		return "", err
	}
	plain, ok := strings.CutPrefix(string(raw), e.key+"|")
	if !ok {
		return "", errors.New("wrong key")
	}
	return plain, nil
}

func newVirtualPoolTokenFixture(cfg *config.Config) (*SettingService, *memoryVirtualPoolSettingRepo, *virtualPoolTestEncryptor) {
	cfg.Totp.EncryptionKeyConfigured = true
	repo := newMemoryVirtualPoolSettingRepo()
	encryptor := &virtualPoolTestEncryptor{key: "k1"}
	svc := NewSettingService(repo, cfg)
	svc.SetVirtualPoolTokenEncryptor(encryptor)
	return svc, repo, encryptor
}

func requireVirtualPoolReason(t *testing.T, err error, reason string) {
	t.Helper()
	var appErr *infraerrors.ApplicationError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, reason, appErr.Reason)
}

func TestVirtualPoolWriteToken_EncryptedNeverReturnedAndKeptOnEdit(t *testing.T) {
	ctx := context.Background()
	svc, repo, encryptor := newVirtualPoolTokenFixture(&config.Config{})

	saved, err := svc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-a", Name: "A", BaseURL: "http://127.0.0.1:8788", Enabled: true, WriteToken: " synthetic-writer "},
	})
	require.NoError(t, err)
	require.Equal(t, VirtualPoolTokenSourcePool, saved[0].TokenSource)
	response, err := json.Marshal(saved)
	require.NoError(t, err)
	require.NotContains(t, string(response), "synthetic-writer")
	require.NotContains(t, string(response), "encrypted")
	require.NotContains(t, repo.values[SettingKeyVirtualPools], "synthetic-writer")

	// Editing other fields without a token keeps the stored one.
	saved, err = svc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-a", Name: "Renamed", BaseURL: "http://127.0.0.1:8788", Enabled: true},
	})
	require.NoError(t, err)
	require.Equal(t, "synthetic-writer", saved[0].resolvedToken)

	for _, bad := range []string{"has space", "line\nbreak", strings.Repeat("x", 513)} {
		_, err = svc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{{ID: "pool-a", Name: "A", WriteToken: bad}})
		requireVirtualPoolReason(t, err, "VIRTUAL_POOL_INVALID_TOKEN")
	}

	// A rotated key must surface as invalid instead of falling back to another token.
	encryptor.key = "k2"
	pools, err := svc.GetVirtualPoolRegistrations(ctx)
	require.NoError(t, err)
	require.Equal(t, VirtualPoolTokenSourceInvalid, pools[0].TokenSource)
	require.Empty(t, pools[0].resolvedToken)
}

func TestVirtualPoolWriteToken_RequiresFixedEncryptionKey(t *testing.T) {
	cfg := &config.Config{}
	svc, _, _ := newVirtualPoolTokenFixture(cfg)
	cfg.Totp.EncryptionKeyConfigured = false
	_, err := svc.SaveVirtualPoolRegistrations(context.Background(), []VirtualPoolRegistration{{ID: "pool-a", Name: "A", WriteToken: "synthetic-writer"}})
	requireVirtualPoolReason(t, err, "VIRTUAL_POOL_ENCRYPTION_KEY_REQUIRED")
}

func TestDynamicVirtualPoolReporter_TokenHotReloadWithoutDeploymentConfig(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newVirtualPoolTokenFixture(&config.Config{})
	type received struct {
		auth  string
		usage map[string]any
	}
	events := make(chan received, 4)
	pool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Usage map[string]any `json:"usage"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		events <- received{r.Header.Get("Authorization"), body.Usage}
	}))
	defer pool.Close()

	reporter := ProvideVirtualPoolReporter(&config.Config{}, svc)
	require.NotNil(t, reporter)
	t.Cleanup(reporter.Stop)
	account := &Account{Platform: PlatformAnthropic, Extra: map[string]any{VirtualPoolExtraKey: "pool-a"}}
	save := func(token string) {
		_, err := svc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{{ID: "pool-a", Name: "A", BaseURL: pool.URL, Enabled: true, WriteToken: token}})
		require.NoError(t, err)
	}
	save("")
	require.Nil(t, reporter.Begin(account, false), "an enabled pool without a token must not report")

	for _, token := range []string{"writer-1", "writer-2"} {
		save(token)
		attempt := reporter.Begin(account, false)
		require.NotNil(t, attempt)
		observeVirtualPoolResponse(WithVirtualPoolAttempt(ctx, attempt), account, &http.Response{StatusCode: http.StatusOK})
		require.True(t, reporter.Enqueue(attempt, "client", "", "", "claude-test", 1, time.Now(), http.StatusOK,
			&ForwardResult{Usage: ClaudeUsage{InputTokens: 1, CacheCreationInputTokens: 10, CacheCreation5mTokens: 4, CacheCreation1hTokens: 6}}, nil))
		select {
		case got := <-events:
			require.Equal(t, "Bearer "+token, got.auth)
			require.Equal(t, float64(10), got.usage["cache_creation_input_tokens"])
			require.Equal(t, float64(6), got.usage["cache_creation_1h_input_tokens"])
		case <-time.After(2 * time.Second):
			t.Fatal("event was not delivered")
		}
	}
}

func TestCheckVirtualPool(t *testing.T) {
	ctx := context.Background()
	svc, _, encryptor := newVirtualPoolTokenFixture(&config.Config{})
	accounts := newVirtualPoolAccountRepoStub()
	svc.SetVirtualPoolAccountBindingReader(accounts)
	require.NoError(t, accounts.Create(ctx, &Account{Platform: PlatformAnthropic, Extra: map[string]any{VirtualPoolExtraKey: "pool-a"}}))

	status, body := http.StatusOK, ""
	pool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/events/v1/check" || r.URL.Query().Get("pool_id") != "pool-a" || r.Header.Get("Authorization") != "Bearer synthetic-writer" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer pool.Close()
	save := func(baseURL, token string, enabled bool) {
		_, err := svc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{{ID: "pool-a", Name: "A", BaseURL: baseURL, Enabled: enabled, WriteToken: token}})
		require.NoError(t, err)
	}
	check := func() *VirtualPoolCheckResult {
		result, err := svc.CheckVirtualPool(ctx, "pool-a")
		require.NoError(t, err)
		require.Equal(t, result.Code == VirtualPoolCheckOK, result.OK)
		require.Equal(t, 1, result.BoundAccounts)
		return result
	}

	_, err := svc.CheckVirtualPool(ctx, "missing")
	requireVirtualPoolReason(t, err, "VIRTUAL_POOL_NOT_FOUND")
	save("", "", true)
	require.Equal(t, VirtualPoolCheckMissingBaseURL, check().Code)
	save(pool.URL, "", true)
	require.Equal(t, VirtualPoolCheckMissingToken, check().Code)
	save(pool.URL, "synthetic-writer", true)

	okBody := `{"ok":true,"pool_id":"pool-a","available_accounts":2,"events_total":7,"last_event_at":"2026-12-29T00:00:00.000Z"}`
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusOK, okBody, VirtualPoolCheckOK},
		{http.StatusUnauthorized, `{"error":"unauthorized"}`, VirtualPoolCheckUnauthorized},
		{http.StatusNotFound, `{"error":"unknown_pool","expected_pool_id":"pool-claude-a"}`, VirtualPoolCheckPoolMismatch},
		{http.StatusNotFound, `{"error":"not_found"}`, VirtualPoolCheckUnsupported},
		{http.StatusOK, `<html></html>`, VirtualPoolCheckUnexpected},
		{http.StatusFound, ``, VirtualPoolCheckUnexpected},
	} {
		status, body = tc.status, tc.body
		result := check()
		require.Equal(t, tc.want, result.Code)
		if tc.want == VirtualPoolCheckOK {
			require.Equal(t, 2, result.AvailableAccounts)
			require.Equal(t, int64(7), result.EventsTotal)
			require.NotNil(t, result.LastEventAt)
		}
		if tc.want == VirtualPoolCheckPoolMismatch {
			require.Equal(t, "pool-claude-a", result.ExpectedPoolID)
		}
	}

	status, body = http.StatusOK, okBody
	save(pool.URL, "", false)
	require.Equal(t, VirtualPoolCheckDisabled, check().Code)
	encryptor.key = "rotated"
	require.Equal(t, VirtualPoolCheckInvalidToken, check().Code)
	encryptor.key = "k1"
	pool.Close()
	require.Equal(t, VirtualPoolCheckUnreachable, check().Code)
}
