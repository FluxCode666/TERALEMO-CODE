package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SettingKeyVirtualPools = "virtual_pool_registrations"
	VirtualPoolExtraKey    = "virtual_pool_id"
)

var virtualPoolIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// Where a pool's write token comes from. TokenSourceInvalid marks a stored token that can no
// longer be decrypted (e.g. the encryption key was rotated) and has to be entered again.
const (
	VirtualPoolTokenSourcePool       = "pool"
	VirtualPoolTokenSourceDeployment = "deployment"
	VirtualPoolTokenSourceInvalid    = "invalid"
)

// VirtualPoolRegistration represents an admin-registered virtual account pool.
// WriteToken is input-only: a non-empty value replaces the stored token, an empty value keeps it.
// Tokens are persisted encrypted and never returned; TokenSource tells admins whether one is set.
type VirtualPoolRegistration struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	BaseURL     string `json:"base_url,omitempty"`
	WriteToken  string `json:"write_token,omitempty"`
	TokenSource string `json:"token_source,omitempty"`

	resolvedToken  string
	encryptedToken string
}

// storedVirtualPoolRegistration is the persisted shape; only the ciphertext reaches the database.
type storedVirtualPoolRegistration struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Enabled             bool   `json:"enabled"`
	BaseURL             string `json:"base_url,omitempty"`
	WriteTokenEncrypted string `json:"write_token_encrypted,omitempty"`
}

// VirtualPoolAccountBindingReader checks whether any active account is still bound to a pool.
type VirtualPoolAccountBindingReader interface {
	FindByExtraField(ctx context.Context, key string, value any) ([]Account, error)
}

// ValidateVirtualPoolID validates the canonical pool identifier format.
func ValidateVirtualPoolID(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || !virtualPoolIDPattern.MatchString(trimmed) {
		return infraerrors.BadRequest(
			"VIRTUAL_POOL_INVALID_ID",
			"virtual pool id must be 1-128 chars starting with alphanumeric and containing only letters, digits, '.', '_' or '-'",
		)
	}
	return nil
}

// ValidateVirtualPoolBaseURL validates an optional per-pool base URL.
// Empty string is allowed and falls back to gateway.virtual_pool.base_url at runtime.
func ValidateVirtualPoolBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if _, err := ParseVirtualPoolEndpoint(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

// ParseVirtualPoolEndpoint validates a virtual pool base URL and returns its usage event endpoint.
func ParseVirtualPoolEndpoint(rawBaseURL string) (string, error) {
	return parseVirtualPoolURL(rawBaseURL, "events/v1/usage")
}

func parseVirtualPoolURL(rawBaseURL, path string) (string, error) {
	trimmed := strings.TrimSpace(rawBaseURL)
	if trimmed == "" {
		return "", infraerrors.BadRequest("VIRTUAL_POOL_INVALID_BASE_URL", "virtual pool base_url is required")
	}
	base, err := url.Parse(trimmed)
	if err != nil ||
		base.Hostname() == "" ||
		(base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil ||
		base.RawQuery != "" ||
		base.ForceQuery ||
		base.Fragment != "" {
		return "", infraerrors.BadRequest(
			"VIRTUAL_POOL_INVALID_BASE_URL",
			"virtual pool base_url must be a valid http or https URL without credentials, query, or fragment",
		)
	}
	return base.JoinPath(path).String(), nil
}

func cloneVirtualPoolRegistrations(pools []VirtualPoolRegistration) []VirtualPoolRegistration {
	if len(pools) == 0 {
		return []VirtualPoolRegistration{}
	}
	cloned := make([]VirtualPoolRegistration, len(pools))
	copy(cloned, pools)
	return cloned
}

// SetVirtualPoolAccountBindingReader injects an account lookup reader used for delete protection.
func (s *SettingService) SetVirtualPoolAccountBindingReader(reader VirtualPoolAccountBindingReader) {
	if s == nil {
		return
	}
	s.virtualPoolAccountReader = reader
}

// SetVirtualPoolTokenEncryptor injects the encryptor protecting per-pool write tokens at rest.
func (s *SettingService) SetVirtualPoolTokenEncryptor(encryptor SecretEncryptor) {
	if s == nil {
		return
	}
	s.virtualPoolTokenEncryptor = encryptor
}

func validVirtualPoolToken(token string) bool {
	return token != "" && len(token) <= 512 && !strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' })
}

func (s *SettingService) deploymentVirtualPoolToken() string {
	if s == nil || s.cfg == nil {
		return ""
	}
	token := strings.TrimSpace(s.cfg.Gateway.VirtualPool.WriteToken)
	if !validVirtualPoolToken(token) {
		return ""
	}
	return token
}

// resolveVirtualPoolToken fills the effective token: the pool's own one, else the deployment default.
func (s *SettingService) resolveVirtualPoolToken(pool *VirtualPoolRegistration) {
	pool.WriteToken, pool.resolvedToken, pool.TokenSource = "", "", ""
	if pool.encryptedToken != "" {
		if s.virtualPoolTokenEncryptor != nil {
			if token, err := s.virtualPoolTokenEncryptor.Decrypt(pool.encryptedToken); err == nil && validVirtualPoolToken(token) {
				pool.resolvedToken, pool.TokenSource = token, VirtualPoolTokenSourcePool
				return
			}
		}
		pool.TokenSource = VirtualPoolTokenSourceInvalid
		return
	}
	if token := s.deploymentVirtualPoolToken(); token != "" {
		pool.resolvedToken, pool.TokenSource = token, VirtualPoolTokenSourceDeployment
	}
}

func (s *SettingService) encryptVirtualPoolToken(token string) (string, error) {
	if !validVirtualPoolToken(token) {
		return "", infraerrors.BadRequest("VIRTUAL_POOL_INVALID_TOKEN", "write_token must be 1-512 printable characters without spaces")
	}
	// An auto-generated key changes on restart, which would silently make the stored token unreadable.
	if s.virtualPoolTokenEncryptor == nil || !s.IsTotpEncryptionKeyConfigured() {
		return "", infraerrors.BadRequest("VIRTUAL_POOL_ENCRYPTION_KEY_REQUIRED",
			"a fixed TOTP_ENCRYPTION_KEY must be configured before write tokens can be stored")
	}
	encrypted, err := s.virtualPoolTokenEncryptor.Encrypt(token)
	if err != nil {
		return "", fmt.Errorf("encrypt virtual pool write token: %w", err)
	}
	return encrypted, nil
}

// SubscribeVirtualPoolRegistrations registers a synchronous callback invoked immediately after
// virtual pool registrations are persisted. Used by VirtualPoolReporter for zero-delay hot reload.
func (s *SettingService) SubscribeVirtualPoolRegistrations(listener func([]VirtualPoolRegistration)) (unsubscribe func()) {
	if s == nil || listener == nil {
		return func() {}
	}
	s.virtualPoolListenersMu.Lock()
	s.virtualPoolListeners = append(s.virtualPoolListeners, listener)
	idx := len(s.virtualPoolListeners) - 1
	s.virtualPoolListenersMu.Unlock()
	return func() {
		s.virtualPoolListenersMu.Lock()
		defer s.virtualPoolListenersMu.Unlock()
		if idx < 0 || idx >= len(s.virtualPoolListeners) {
			return
		}
		s.virtualPoolListeners[idx] = nil
	}
}

func (s *SettingService) notifyVirtualPoolListeners(pools []VirtualPoolRegistration) {
	if s == nil {
		return
	}
	s.virtualPoolListenersMu.Lock()
	listeners := make([]func([]VirtualPoolRegistration), 0, len(s.virtualPoolListeners))
	for _, l := range s.virtualPoolListeners {
		if l != nil {
			listeners = append(listeners, l)
		}
	}
	s.virtualPoolListenersMu.Unlock()
	for _, l := range listeners {
		snapshot := cloneVirtualPoolRegistrations(pools)
		func(fn func([]VirtualPoolRegistration)) {
			defer func() {
				if recovered := recover(); recovered != nil {
					_ = recovered
				}
			}()
			fn(snapshot)
		}(l)
	}
}

func (s *SettingService) GetVirtualPoolRegistrations(ctx context.Context) ([]VirtualPoolRegistration, error) {
	if s == nil || s.settingRepo == nil {
		return []VirtualPoolRegistration{}, nil
	}
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyVirtualPools)
	if err != nil && err != ErrSettingNotFound {
		return nil, fmt.Errorf("get virtual pool registrations: %w", err)
	}
	if strings.TrimSpace(raw) == "" {
		return []VirtualPoolRegistration{}, nil
	}
	var stored []storedVirtualPoolRegistration
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return nil, fmt.Errorf("decode virtual pool registrations: %w", err)
	}
	pools := make([]VirtualPoolRegistration, 0, len(stored))
	for _, item := range stored {
		pool := VirtualPoolRegistration{
			ID: item.ID, Name: item.Name, Enabled: item.Enabled, BaseURL: item.BaseURL,
			encryptedToken: item.WriteTokenEncrypted,
		}
		s.resolveVirtualPoolToken(&pool)
		pools = append(pools, pool)
	}
	sort.Slice(pools, func(i, j int) bool { return pools[i].ID < pools[j].ID })
	return pools, nil
}

// GetEnabledVirtualPoolRegistrations returns only enabled virtual pool registrations.
func (s *SettingService) GetEnabledVirtualPoolRegistrations(ctx context.Context) ([]VirtualPoolRegistration, error) {
	pools, err := s.GetVirtualPoolRegistrations(ctx)
	if err != nil {
		return nil, err
	}
	enabled := make([]VirtualPoolRegistration, 0, len(pools))
	for _, pool := range pools {
		if pool.Enabled {
			enabled = append(enabled, pool)
		}
	}
	return enabled, nil
}

func (s *SettingService) SaveVirtualPoolRegistrations(ctx context.Context, pools []VirtualPoolRegistration) ([]VirtualPoolRegistration, error) {
	if s == nil || s.settingRepo == nil {
		return nil, infraerrors.ServiceUnavailable("SETTING_SERVICE_UNAVAILABLE", "setting service is not initialized")
	}
	seen := make(map[string]struct{}, len(pools))
	normalized := make([]VirtualPoolRegistration, 0, len(pools))
	for _, p := range pools {
		p.ID = strings.TrimSpace(p.ID)
		p.Name = strings.TrimSpace(p.Name)
		if err := ValidateVirtualPoolID(p.ID); err != nil {
			return nil, err
		}
		if p.Name == "" || len(p.Name) > 256 {
			return nil, infraerrors.BadRequest("VIRTUAL_POOL_INVALID_NAME", "virtual pool name is required and must be <= 256 bytes")
		}
		baseURL, err := ValidateVirtualPoolBaseURL(p.BaseURL)
		if err != nil {
			return nil, err
		}
		p.BaseURL = baseURL
		if _, dup := seen[p.ID]; dup {
			return nil, infraerrors.BadRequest("VIRTUAL_POOL_DUPLICATE_ID", fmt.Sprintf("duplicate virtual pool id: %s", p.ID))
		}
		seen[p.ID] = struct{}{}
		normalized = append(normalized, p)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].ID < normalized[j].ID })

	// Delete protection: reject removing any pool that still has active account bindings.
	existingPools, err := s.GetVirtualPoolRegistrations(ctx)
	if err != nil {
		return nil, err
	}
	existingTokens := make(map[string]string, len(existingPools))
	for _, existing := range existingPools {
		existingTokens[existing.ID] = existing.encryptedToken
	}
	if len(existingPools) > 0 && s.virtualPoolAccountReader != nil {
		for _, existing := range existingPools {
			if _, stillPresent := seen[existing.ID]; stillPresent {
				continue
			}
			accounts, findErr := s.virtualPoolAccountReader.FindByExtraField(ctx, VirtualPoolExtraKey, existing.ID)
			if findErr != nil {
				return nil, fmt.Errorf("check virtual pool bindings for %s: %w", existing.ID, findErr)
			}
			boundCount := 0
			for _, acc := range accounts {
				if strings.TrimSpace(acc.GetExtraString(VirtualPoolExtraKey)) == existing.ID {
					boundCount++
				}
			}
			if boundCount > 0 {
				return nil, infraerrors.Conflict(
					"VIRTUAL_POOL_IN_USE",
					fmt.Sprintf("virtual pool %q is still bound to %d account(s); unbind accounts before deleting", existing.ID, boundCount),
				)
			}
		}
	}

	stored := make([]storedVirtualPoolRegistration, 0, len(normalized))
	for i := range normalized {
		pool := &normalized[i]
		pool.encryptedToken = existingTokens[pool.ID]
		if token := strings.TrimSpace(pool.WriteToken); token != "" {
			if pool.encryptedToken, err = s.encryptVirtualPoolToken(token); err != nil {
				return nil, err
			}
		}
		s.resolveVirtualPoolToken(pool)
		stored = append(stored, storedVirtualPoolRegistration{
			ID: pool.ID, Name: pool.Name, Enabled: pool.Enabled, BaseURL: pool.BaseURL,
			WriteTokenEncrypted: pool.encryptedToken,
		})
	}

	data, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := s.settingRepo.Set(ctx, SettingKeyVirtualPools, string(data)); err != nil {
		return nil, err
	}
	s.notifyVirtualPoolListeners(normalized)
	if s.onUpdate != nil {
		s.onUpdate()
	}
	s.notifyChannelMonitorRuntimeListeners()
	return normalized, nil
}

// ValidateVirtualPoolBindingValue validates an account's virtual_pool_id value for a given platform.
// It allows unbinding (empty string), idempotently retaining an existing binding during unrelated
// account edits, and binding/switching to any currently registered and enabled pool on Anthropic accounts.
func ValidateVirtualPoolBindingValue(
	ctx context.Context,
	settingService *SettingService,
	platform string,
	raw any,
	existingPoolID string,
) (normalized string, clearBinding bool, err error) {
	if raw == nil {
		return "", true, nil
	}
	strVal, ok := raw.(string)
	if !ok {
		return "", false, infraerrors.BadRequest("VIRTUAL_POOL_INVALID_ID", "virtual_pool_id must be a string")
	}
	trimmed := strings.TrimSpace(strVal)
	if trimmed == "" {
		return "", true, nil
	}
	if platform != PlatformAnthropic {
		return "", false, infraerrors.BadRequest(
			"VIRTUAL_POOL_UNSUPPORTED_PLATFORM",
			"virtual_pool_id is only supported for anthropic accounts",
		)
	}
	if err := ValidateVirtualPoolID(trimmed); err != nil {
		return "", false, err
	}
	// Duplicate/idempotent save of the account's current binding stays allowed even if
	// the pool was later disabled, so admins can still edit unrelated fields on the account.
	if existing := strings.TrimSpace(existingPoolID); existing != "" && trimmed == existing {
		return trimmed, false, nil
	}
	if settingService == nil {
		return "", false, infraerrors.BadRequest(
			"VIRTUAL_POOL_NOT_FOUND",
			fmt.Sprintf("virtual pool %q is not registered", trimmed),
		)
	}
	pools, err := settingService.GetVirtualPoolRegistrations(ctx)
	if err != nil {
		return "", false, err
	}
	for _, pool := range pools {
		if pool.ID == trimmed {
			if !pool.Enabled {
				return "", false, infraerrors.BadRequest(
					"VIRTUAL_POOL_DISABLED",
					fmt.Sprintf("virtual pool %q is disabled", trimmed),
				)
			}
			return trimmed, false, nil
		}
	}
	return "", false, infraerrors.BadRequest(
		"VIRTUAL_POOL_NOT_FOUND",
		fmt.Sprintf("virtual pool %q is not registered", trimmed),
	)
}

// NormalizeAndValidateVirtualPoolExtra normalizes and validates extra.virtual_pool_id on create/update.
func NormalizeAndValidateVirtualPoolExtra(
	ctx context.Context,
	settingService *SettingService,
	platform string,
	extra map[string]any,
	existingPoolID string,
) (map[string]any, error) {
	if extra == nil {
		return nil, nil
	}
	raw, exists := extra[VirtualPoolExtraKey]
	if !exists {
		return extra, nil
	}
	normalized, clearBinding, err := ValidateVirtualPoolBindingValue(ctx, settingService, platform, raw, existingPoolID)
	if err != nil {
		return nil, err
	}
	next := make(map[string]any, len(extra))
	for k, v := range extra {
		next[k] = v
	}
	if clearBinding {
		delete(next, VirtualPoolExtraKey)
	} else {
		next[VirtualPoolExtraKey] = normalized
	}
	return next, nil
}
