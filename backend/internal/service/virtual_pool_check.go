package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Outcomes of a virtual pool connection test. Everything but VirtualPoolCheckOK means
// events for the pool are currently not recorded.
const (
	VirtualPoolCheckOK             = "ok"
	VirtualPoolCheckDisabled       = "pool_disabled"
	VirtualPoolCheckMissingBaseURL = "missing_base_url"
	VirtualPoolCheckMissingToken   = "missing_token"
	VirtualPoolCheckInvalidToken   = "invalid_token"
	VirtualPoolCheckUnreachable    = "unreachable"
	VirtualPoolCheckUnauthorized   = "unauthorized"
	VirtualPoolCheckPoolMismatch   = "pool_mismatch"
	VirtualPoolCheckUnsupported    = "unsupported"
	VirtualPoolCheckUnexpected     = "unexpected_response"
)

// VirtualPoolCheckResult is the admin-facing result of a connection test.
type VirtualPoolCheckResult struct {
	OK                bool       `json:"ok"`
	Code              string     `json:"code"`
	StatusCode        int        `json:"status_code,omitempty"`
	LatencyMs         int64      `json:"latency_ms"`
	ExpectedPoolID    string     `json:"expected_pool_id,omitempty"`
	BoundAccounts     int        `json:"bound_accounts"`
	AvailableAccounts int        `json:"available_accounts"`
	EventsTotal       int64      `json:"events_total"`
	LastEventAt       *time.Time `json:"last_event_at,omitempty"`
}

// CheckVirtualPool tests the saved registration with the same address, token and pool ID the
// reporter uses. The pool service's check endpoint records no event and charges no quota.
func (s *SettingService) CheckVirtualPool(ctx context.Context, id string) (*VirtualPoolCheckResult, error) {
	pools, err := s.GetVirtualPoolRegistrations(ctx)
	if err != nil {
		return nil, err
	}
	var pool *VirtualPoolRegistration
	for i := range pools {
		if pools[i].ID == strings.TrimSpace(id) {
			pool = &pools[i]
			break
		}
	}
	if pool == nil {
		return nil, infraerrors.NotFound("VIRTUAL_POOL_NOT_FOUND", fmt.Sprintf("virtual pool %q is not registered", id))
	}
	result := &VirtualPoolCheckResult{}
	if s.virtualPoolAccountReader != nil {
		accounts, err := s.virtualPoolAccountReader.FindByExtraField(ctx, VirtualPoolExtraKey, pool.ID)
		if err != nil {
			return nil, fmt.Errorf("count virtual pool bindings: %w", err)
		}
		result.BoundAccounts = len(accounts)
	}
	s.probeVirtualPool(ctx, pool, result)
	if result.Code == VirtualPoolCheckOK && !pool.Enabled {
		result.Code = VirtualPoolCheckDisabled
	}
	result.OK = result.Code == VirtualPoolCheckOK
	return result, nil
}

func (s *SettingService) probeVirtualPool(ctx context.Context, pool *VirtualPoolRegistration, result *VirtualPoolCheckResult) {
	baseURL := pool.BaseURL
	if baseURL == "" && s.cfg != nil {
		baseURL = s.cfg.Gateway.VirtualPool.BaseURL
	}
	endpoint, err := parseVirtualPoolURL(baseURL, "events/v1/check")
	if err != nil {
		result.Code = VirtualPoolCheckMissingBaseURL
		return
	}
	if pool.TokenSource == VirtualPoolTokenSourceInvalid {
		result.Code = VirtualPoolCheckInvalidToken
		return
	}
	if pool.resolvedToken == "" {
		result.Code = VirtualPoolCheckMissingToken
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?pool_id="+url.QueryEscape(pool.ID), nil)
	if err != nil {
		result.Code = VirtualPoolCheckMissingBaseURL
		return
	}
	req.Header.Set("Authorization", "Bearer "+pool.resolvedToken)
	start := time.Now()
	resp, err := newVirtualPoolHTTPClient().Do(req)
	result.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		result.Code = VirtualPoolCheckUnreachable
		return
	}
	defer func() { _ = resp.Body.Close() }()
	result.StatusCode = resp.StatusCode
	var body struct {
		OK                bool       `json:"ok"`
		Error             string     `json:"error"`
		PoolID            string     `json:"pool_id"`
		ExpectedPoolID    string     `json:"expected_pool_id"`
		AvailableAccounts int        `json:"available_accounts"`
		EventsTotal       int64      `json:"events_total"`
		LastEventAt       *time.Time `json:"last_event_at"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		result.Code = VirtualPoolCheckUnauthorized
	case resp.StatusCode == http.StatusNotFound && decodeErr == nil && body.Error == "unknown_pool":
		result.Code = VirtualPoolCheckPoolMismatch
		result.ExpectedPoolID = body.ExpectedPoolID
	case resp.StatusCode == http.StatusNotFound:
		result.Code = VirtualPoolCheckUnsupported
	case resp.StatusCode == http.StatusOK && decodeErr == nil && body.OK && body.PoolID == pool.ID:
		result.Code = VirtualPoolCheckOK
		result.AvailableAccounts = body.AvailableAccounts
		result.EventsTotal = body.EventsTotal
		result.LastEventAt = body.LastEventAt
	default:
		result.Code = VirtualPoolCheckUnexpected
	}
}
