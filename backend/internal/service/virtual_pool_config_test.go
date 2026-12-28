package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type memoryVirtualPoolSettingRepo struct {
	mu     sync.RWMutex
	values map[string]string
}

func newMemoryVirtualPoolSettingRepo() *memoryVirtualPoolSettingRepo {
	return &memoryVirtualPoolSettingRepo{values: map[string]string{}}
}

func (r *memoryVirtualPoolSettingRepo) Get(_ context.Context, key string) (*Setting, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.values[key]
	if !ok {
		return nil, ErrSettingNotFound
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *memoryVirtualPoolSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *memoryVirtualPoolSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key] = value
	return nil
}

func (r *memoryVirtualPoolSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *memoryVirtualPoolSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *memoryVirtualPoolSettingRepo) GetAll(_ context.Context) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *memoryVirtualPoolSettingRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

type virtualPoolAccountRepoStub struct {
	AccountRepository
	mu              sync.Mutex
	nextID          int64
	accounts        map[int64]*Account
	findExtraErr    error
	lastExtraUpdate map[string]any
	lastBulkUpdate  AccountBulkUpdate
}

func newVirtualPoolAccountRepoStub() *virtualPoolAccountRepoStub {
	return &virtualPoolAccountRepoStub{
		nextID:   1,
		accounts: map[int64]*Account{},
	}
}

func (r *virtualPoolAccountRepoStub) Create(_ context.Context, account *Account) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if account.ID == 0 {
		account.ID = r.nextID
		r.nextID++
	}
	cloned := *account
	cloned.Extra = cloneExtraMap(account.Extra)
	r.accounts[account.ID] = &cloned
	return nil
}

func (r *virtualPoolAccountRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	cloned := *acc
	cloned.Extra = cloneExtraMap(acc.Extra)
	return &cloned, nil
}

func (r *virtualPoolAccountRepoStub) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		if acc, ok := r.accounts[id]; ok {
			cloned := *acc
			cloned.Extra = cloneExtraMap(acc.Extra)
			out = append(out, &cloned)
		}
	}
	return out, nil
}

func (r *virtualPoolAccountRepoStub) Update(_ context.Context, account *Account) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cloned := *account
	cloned.Extra = cloneExtraMap(account.Extra)
	r.accounts[account.ID] = &cloned
	return nil
}

func (r *virtualPoolAccountRepoStub) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return ErrAccountNotFound
	}
	r.lastExtraUpdate = cloneExtraMap(updates)
	if acc.Extra == nil {
		acc.Extra = map[string]any{}
	}
	for k, v := range updates {
		if k == VirtualPoolExtraKey {
			if s, ok := v.(string); ok && s == "" {
				delete(acc.Extra, k)
				continue
			}
			if v == nil {
				delete(acc.Extra, k)
				continue
			}
		}
		acc.Extra[k] = v
	}
	return nil
}

func (r *virtualPoolAccountRepoStub) BulkUpdate(_ context.Context, ids []int64, updates AccountBulkUpdate) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastBulkUpdate = updates
	var count int64
	for _, id := range ids {
		acc, ok := r.accounts[id]
		if !ok {
			continue
		}
		if acc.Extra == nil {
			acc.Extra = map[string]any{}
		}
		for k, v := range updates.Extra {
			if k == VirtualPoolExtraKey {
				if s, ok := v.(string); ok && s == "" {
					delete(acc.Extra, k)
					continue
				}
				if v == nil {
					delete(acc.Extra, k)
					continue
				}
			}
			acc.Extra[k] = v
		}
		count++
	}
	return count, nil
}

func (r *virtualPoolAccountRepoStub) FindByExtraField(_ context.Context, key string, value any) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.findExtraErr != nil {
		return nil, r.findExtraErr
	}
	var out []Account
	for _, acc := range r.accounts {
		if acc.Extra != nil && acc.Extra[key] == value {
			cloned := *acc
			cloned.Extra = cloneExtraMap(acc.Extra)
			out = append(out, cloned)
		}
	}
	return out, nil
}

func (r *virtualPoolAccountRepoStub) BindGroups(context.Context, int64, []int64) error { return nil }

func cloneExtraMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestVirtualPoolRegistrations_ValidationPersistenceAndDeleteProtection(t *testing.T) {
	ctx := context.Background()
	settingRepo := newMemoryVirtualPoolSettingRepo()
	accountRepo := newVirtualPoolAccountRepoStub()
	settingSvc := NewSettingService(settingRepo, &config.Config{})
	settingSvc.SetVirtualPoolAccountBindingReader(accountRepo)

	// Unconfigured defaults to empty.
	initial, err := settingSvc.GetVirtualPoolRegistrations(ctx)
	require.NoError(t, err)
	require.Empty(t, initial)

	// Validation rejects malformed ID, empty name, invalid base_url, and duplicate IDs.
	for _, bad := range [][]VirtualPoolRegistration{
		{{ID: "bad id", Name: "Pool", Enabled: true}},
		{{ID: "-bad-start", Name: "Pool", Enabled: true}},
		{{ID: "pool-a", Name: "   ", Enabled: true}},
		{{ID: "pool-a", Name: "Pool", BaseURL: "ftp://127.0.0.1:8788", Enabled: true}},
		{{ID: "pool-a", Name: "Pool", BaseURL: "http://user:pass@127.0.0.1:8788", Enabled: true}},
		{{ID: "pool-a", Name: "Pool", BaseURL: "http://127.0.0.1:8788?foo=bar", Enabled: true}},
		{{ID: "pool-a", Name: "A", Enabled: true}, {ID: " pool-a ", Name: "B", Enabled: false}},
	} {
		_, err := settingSvc.SaveVirtualPoolRegistrations(ctx, bad)
		require.Error(t, err)
		var appErr *infraerrors.ApplicationError
		require.True(t, errors.As(err, &appErr))
		require.Equal(t, int32(http.StatusBadRequest), appErr.Code)
	}

	// Valid save normalizes, sorts by ID, and persists.
	saved, err := settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: " pool-b ", Name: " Pool B ", BaseURL: " http://127.0.0.1:8789 ", Enabled: false},
		{ID: "pool-a", Name: "Pool A", BaseURL: "http://127.0.0.1:8788", Enabled: true},
	})
	require.NoError(t, err)
	require.Equal(t, []VirtualPoolRegistration{
		{ID: "pool-a", Name: "Pool A", BaseURL: "http://127.0.0.1:8788", Enabled: true},
		{ID: "pool-b", Name: "Pool B", BaseURL: "http://127.0.0.1:8789", Enabled: false},
	}, saved)

	enabledOnly, err := settingSvc.GetEnabledVirtualPoolRegistrations(ctx)
	require.NoError(t, err)
	require.Len(t, enabledOnly, 1)
	require.Equal(t, "pool-a", enabledOnly[0].ID)

	// Bind two accounts to pool-a; deleting pool-a must be rejected with 409 Conflict.
	require.NoError(t, accountRepo.Create(ctx, &Account{Platform: PlatformAnthropic, Extra: map[string]any{VirtualPoolExtraKey: "pool-a"}}))
	require.NoError(t, accountRepo.Create(ctx, &Account{Platform: PlatformAnthropic, Extra: map[string]any{VirtualPoolExtraKey: "pool-a"}}))

	var notified bool
	unsub := settingSvc.SubscribeVirtualPoolRegistrations(func([]VirtualPoolRegistration) { notified = true })
	defer unsub()

	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-b", Name: "Pool B", BaseURL: "http://127.0.0.1:8789", Enabled: false},
	})
	require.Error(t, err)
	var conflictErr *infraerrors.ApplicationError
	require.True(t, errors.As(err, &conflictErr))
	require.Equal(t, int32(http.StatusConflict), conflictErr.Code)
	require.Equal(t, "VIRTUAL_POOL_IN_USE", conflictErr.Reason)
	require.Contains(t, conflictErr.Message, "2 account(s)")
	require.False(t, notified)

	// Disabling a bound pool is allowed (delete protection only blocks removal).
	saved, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-a", Name: "Pool A", BaseURL: "http://127.0.0.1:8788", Enabled: false},
		{ID: "pool-b", Name: "Pool B", BaseURL: "http://127.0.0.1:8789", Enabled: false},
	})
	require.NoError(t, err)
	require.True(t, notified)
	require.False(t, saved[0].Enabled)

	// Fail-closed when binding reader errors during deletion.
	accountRepo.findExtraErr = errors.New("db temporarily unavailable")
	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-a", Name: "Pool A", BaseURL: "http://127.0.0.1:8788", Enabled: false},
	})
	require.Error(t, err)
	accountRepo.findExtraErr = nil

	// Unbind accounts from pool-a, then deleting pool-a succeeds.
	require.NoError(t, accountRepo.UpdateExtra(ctx, 1, map[string]any{VirtualPoolExtraKey: ""}))
	require.NoError(t, accountRepo.UpdateExtra(ctx, 2, map[string]any{VirtualPoolExtraKey: ""}))
	saved, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-b", Name: "Pool B", BaseURL: "http://127.0.0.1:8789", Enabled: false},
	})
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.Equal(t, "pool-b", saved[0].ID)
}

func TestAdminAccountVirtualPoolBinding_ValidationSwitchDuplicateAndUnbind(t *testing.T) {
	ctx := context.Background()
	settingRepo := newMemoryVirtualPoolSettingRepo()
	accountRepo := newVirtualPoolAccountRepoStub()
	settingSvc := NewSettingService(settingRepo, &config.Config{})
	settingSvc.SetVirtualPoolAccountBindingReader(accountRepo)
	adminSvc := &adminServiceImpl{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}

	_, err := settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-enabled-1", Name: "Enabled 1", BaseURL: "http://127.0.0.1:8788", Enabled: true},
		{ID: "pool-enabled-2", Name: "Enabled 2", BaseURL: "http://127.0.0.1:8789", Enabled: true},
		{ID: "pool-disabled", Name: "Disabled", BaseURL: "http://127.0.0.1:8790", Enabled: false},
	})
	require.NoError(t, err)

	// Reject non-anthropic platform binding.
	_, err = adminSvc.CreateAccount(ctx, &CreateAccountInput{
		Name: "openai-acc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true,
		Extra: map[string]any{VirtualPoolExtraKey: "pool-enabled-1"},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "anthropic")

	// Reject unknown pool, disabled pool, and non-string value on create.
	for _, badVal := range []any{"missing-pool", "pool-disabled", 123, "bad id"} {
		_, err = adminSvc.CreateAccount(ctx, &CreateAccountInput{
			Name: "claude-bad", Platform: PlatformAnthropic, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true,
			Extra: map[string]any{VirtualPoolExtraKey: badVal},
		})
		require.Error(t, err)
	}

	// Empty binding on create removes the key cleanly.
	unbound, err := adminSvc.CreateAccount(ctx, &CreateAccountInput{
		Name: "claude-unbound", Platform: PlatformAnthropic, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true,
		Extra: map[string]any{VirtualPoolExtraKey: "   "},
	})
	require.NoError(t, err)
	require.NotContains(t, unbound.Extra, VirtualPoolExtraKey)

	// Valid binding on create.
	bound, err := adminSvc.CreateAccount(ctx, &CreateAccountInput{
		Name: "claude-bound", Platform: PlatformAnthropic, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true,
		Extra: map[string]any{VirtualPoolExtraKey: " pool-enabled-1 "},
	})
	require.NoError(t, err)
	require.Equal(t, "pool-enabled-1", bound.GetExtraString(VirtualPoolExtraKey))

	// Switch to another enabled pool.
	switched, err := adminSvc.UpdateAccount(ctx, bound.ID, &UpdateAccountInput{
		Extra: map[string]any{VirtualPoolExtraKey: "pool-enabled-2"},
	})
	require.NoError(t, err)
	require.Equal(t, "pool-enabled-2", switched.GetExtraString(VirtualPoolExtraKey))

	// Disable pool-enabled-2; idempotent save preserving existing binding still succeeds when editing unrelated fields.
	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-enabled-1", Name: "Enabled 1", BaseURL: "http://127.0.0.1:8788", Enabled: true},
		{ID: "pool-enabled-2", Name: "Enabled 2", BaseURL: "http://127.0.0.1:8789", Enabled: false},
		{ID: "pool-disabled", Name: "Disabled", BaseURL: "http://127.0.0.1:8790", Enabled: false},
	})
	require.NoError(t, err)

	idempotent, err := adminSvc.UpdateAccount(ctx, bound.ID, &UpdateAccountInput{
		Name:  "claude-bound-renamed",
		Extra: map[string]any{VirtualPoolExtraKey: "pool-enabled-2"},
	})
	require.NoError(t, err)
	require.Equal(t, "claude-bound-renamed", idempotent.Name)
	require.Equal(t, "pool-enabled-2", idempotent.GetExtraString(VirtualPoolExtraKey))

	// Switching to a different disabled pool must be rejected.
	_, err = adminSvc.UpdateAccount(ctx, bound.ID, &UpdateAccountInput{
		Extra: map[string]any{VirtualPoolExtraKey: "pool-disabled"},
	})
	require.Error(t, err)

	// Unbinding via empty string removes the key.
	cleared, err := adminSvc.UpdateAccount(ctx, bound.ID, &UpdateAccountInput{
		Extra: map[string]any{VirtualPoolExtraKey: ""},
	})
	require.NoError(t, err)
	require.NotContains(t, cleared.Extra, VirtualPoolExtraKey)

	// UpdateAccountExtra validates and supports bind + unbind.
	require.Error(t, adminSvc.UpdateAccountExtra(ctx, bound.ID, map[string]any{VirtualPoolExtraKey: "pool-disabled"}))
	require.NoError(t, adminSvc.UpdateAccountExtra(ctx, bound.ID, map[string]any{VirtualPoolExtraKey: "pool-enabled-1"}))
	reloaded, err := accountRepo.GetByID(ctx, bound.ID)
	require.NoError(t, err)
	require.Equal(t, "pool-enabled-1", reloaded.GetExtraString(VirtualPoolExtraKey))
	require.NoError(t, adminSvc.UpdateAccountExtra(ctx, bound.ID, map[string]any{VirtualPoolExtraKey: ""}))
	reloaded, err = accountRepo.GetByID(ctx, bound.ID)
	require.NoError(t, err)
	require.NotContains(t, reloaded.Extra, VirtualPoolExtraKey)

	// BulkUpdateAccounts rejects mixed non-anthropic target or disabled pool, allows valid Claude batch bind & clear.
	openaiAcc, err := adminSvc.CreateAccount(ctx, &CreateAccountInput{
		Name: "openai-plain", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true,
	})
	require.NoError(t, err)
	_, err = adminSvc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{bound.ID, openaiAcc.ID},
		Extra:      map[string]any{VirtualPoolExtraKey: "pool-enabled-1"},
	})
	require.Error(t, err)

	_, err = adminSvc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{bound.ID, unbound.ID},
		Extra:      map[string]any{VirtualPoolExtraKey: "pool-enabled-1"},
	})
	require.NoError(t, err)
	acc1, _ := accountRepo.GetByID(ctx, bound.ID)
	acc2, _ := accountRepo.GetByID(ctx, unbound.ID)
	require.Equal(t, "pool-enabled-1", acc1.GetExtraString(VirtualPoolExtraKey))
	require.Equal(t, "pool-enabled-1", acc2.GetExtraString(VirtualPoolExtraKey))

	_, err = adminSvc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{bound.ID, unbound.ID},
		Extra:      map[string]any{VirtualPoolExtraKey: ""},
	})
	require.NoError(t, err)
	acc1, _ = accountRepo.GetByID(ctx, bound.ID)
	acc2, _ = accountRepo.GetByID(ctx, unbound.ID)
	require.NotContains(t, acc1.Extra, VirtualPoolExtraKey)
	require.NotContains(t, acc2.Extra, VirtualPoolExtraKey)
}

func TestDynamicVirtualPoolReporter_HotReloadBaseURLAndDefaultOff(t *testing.T) {
	ctx := context.Background()
	settingRepo := newMemoryVirtualPoolSettingRepo()
	settingSvc := NewSettingService(settingRepo, &config.Config{})

	serverAEvents := make(chan map[string]any, 4)
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/events/v1/usage", r.URL.Path)
		require.Equal(t, "Bearer dynamic-writer", r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(body, &payload))
		serverAEvents <- payload
		w.WriteHeader(http.StatusOK)
	}))
	defer serverA.Close()

	serverBEvents := make(chan map[string]any, 4)
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/events/v1/usage", r.URL.Path)
		require.Equal(t, "Bearer dynamic-writer", r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(body, &payload))
		serverBEvents <- payload
		w.WriteHeader(http.StatusOK)
	}))
	defer serverB.Close()

	// No write token anywhere -> the reporter runs but an enabled pool stays inactive.
	tokenless := ProvideVirtualPoolReporter(&config.Config{}, settingSvc)
	require.NotNil(t, tokenless)
	t.Cleanup(tokenless.Stop)

	// Static Enabled=false with write token: default off until admin enables a pool.
	reporter := ProvideVirtualPoolReporter(&config.Config{
		Gateway: config.GatewayConfig{
			VirtualPool: config.VirtualPoolConfig{
				Enabled:    false,
				BaseURL:    serverA.URL,
				WriteToken: "dynamic-writer",
			},
		},
	}, settingSvc)
	require.NotNil(t, reporter)
	t.Cleanup(reporter.Stop)

	account := &Account{Platform: PlatformAnthropic, Extra: map[string]any{VirtualPoolExtraKey: "pool-live"}}
	// Unregistered pool -> inactive immediately.
	require.Nil(t, reporter.Begin(account, false))

	// Register pool without explicit base_url -> immediately falls back to default serverA without restart or sleep.
	_, err := settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-live", Name: "Live Pool", Enabled: true},
	})
	require.NoError(t, err)

	attempt1 := reporter.Begin(account, false)
	require.NotNil(t, attempt1)
	observeVirtualPoolResponse(WithVirtualPoolAttempt(ctx, attempt1), account, &http.Response{StatusCode: http.StatusOK})
	require.True(t, reporter.Enqueue(attempt1, "client-1", "req-1", "sess-1", "claude-sonnet-4-5", 7, time.Now(), http.StatusOK,
		&ForwardResult{Usage: ClaudeUsage{InputTokens: 10, OutputTokens: 5}}, nil))

	select {
	case ev := <-serverAEvents:
		require.Len(t, ev, 12)
		require.Equal(t, "pool-live", ev["pool_id"])
		require.Equal(t, "client-1", ev["sub2api_client_request_id"])
		require.NotContains(t, ev, "endpoint")
	case <-time.After(2 * time.Second):
		t.Fatal("expected event on fallback server A immediately after registration")
	}

	// Hot-switch pool base_url to server B -> next request immediately routes to server B.
	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-live", Name: "Live Pool", BaseURL: serverB.URL, Enabled: true},
	})
	require.NoError(t, err)

	attempt2 := reporter.Begin(account, false)
	require.NotNil(t, attempt2)
	observeVirtualPoolResponse(WithVirtualPoolAttempt(ctx, attempt2), account, &http.Response{StatusCode: http.StatusOK})
	require.True(t, reporter.Enqueue(attempt2, "client-2", "req-2", "sess-1", "claude-sonnet-4-5", 7, time.Now(), http.StatusOK,
		&ForwardResult{Usage: ClaudeUsage{InputTokens: 3, OutputTokens: 2}}, nil))

	select {
	case ev := <-serverBEvents:
		require.Equal(t, "pool-live", ev["pool_id"])
		require.Equal(t, "client-2", ev["sub2api_client_request_id"])
	case <-time.After(2 * time.Second):
		t.Fatal("expected event on updated server B immediately after base_url change")
	}

	// Disable pool -> next request immediately skips reporting.
	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-live", Name: "Live Pool", BaseURL: serverB.URL, Enabled: false},
	})
	require.NoError(t, err)
	require.Nil(t, reporter.Begin(account, false))

	// Cold start warm-up loads already-persisted enabled pools immediately before first request.
	_, err = settingSvc.SaveVirtualPoolRegistrations(ctx, []VirtualPoolRegistration{
		{ID: "pool-live", Name: "Live Pool", BaseURL: serverB.URL, Enabled: true},
	})
	require.NoError(t, err)
	warmReporter := ProvideVirtualPoolReporter(&config.Config{
		Gateway: config.GatewayConfig{
			VirtualPool: config.VirtualPoolConfig{
				Enabled:    false,
				WriteToken: "dynamic-writer",
			},
		},
	}, settingSvc)
	require.NotNil(t, warmReporter)
	t.Cleanup(warmReporter.Stop)
	require.NotNil(t, warmReporter.Begin(account, false))
}
