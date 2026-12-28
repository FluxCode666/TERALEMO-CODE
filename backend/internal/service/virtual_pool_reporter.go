package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	virtualPoolWarmupTimeout     = 2 * time.Second
	virtualPoolFallbackSyncEvery = 30 * time.Second
	virtualPoolFallbackSyncLimit = 200 * time.Millisecond
)

type virtualPoolUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	// Portion of CacheCreationInputTokens written with the 1-hour TTL, which is priced higher.
	CacheCreation1hInputTokens int `json:"cache_creation_1h_input_tokens,omitempty"`
}

type virtualPoolEvent struct {
	EventID                string            `json:"event_id"`
	PoolID                 string            `json:"pool_id"`
	Sub2APIClientRequestID string            `json:"sub2api_client_request_id"`
	Sub2APIRequestID       *string           `json:"sub2api_request_id"`
	UpstreamRequestID      *string           `json:"upstream_request_id"`
	SessionKey             *string           `json:"session_key"`
	Model                  *string           `json:"model"`
	StartedAt              *time.Time        `json:"started_at"`
	EndedAt                time.Time         `json:"ended_at"`
	StatusCode             *int              `json:"status_code"`
	Status                 string            `json:"status"`
	Usage                  *virtualPoolUsage `json:"usage"`

	// Internal delivery routing state; must never be serialized into the payload.
	endpoint   string
	writeToken string
}

type resolvedVirtualPool struct {
	id         string
	endpoint   string
	writeToken string
}

type virtualPoolSnapshot struct {
	pools map[string]resolvedVirtualPool
}

type VirtualPoolReporter struct {
	queue           chan virtualPoolEvent
	endpoint        string
	defaultEndpoint string
	writeToken      string
	sessionSecret   []byte
	client          *http.Client
	cancel          context.CancelFunc
	done            chan struct{}
	stopOnce        sync.Once
	stopped         atomic.Bool
	dropped         atomic.Uint64

	dynamicMode  bool
	poolSnapshot atomic.Value // *virtualPoolSnapshot
	lastSkipped  atomic.Value // string; repeats of the same skip list are not logged again
	unsubscribe  func()
	syncReader   func(context.Context) ([]VirtualPoolRegistration, error)
}

func resolveVirtualPoolSessionSecret(rawSecret, token string) ([]byte, bool) {
	secret := []byte(strings.TrimSpace(rawSecret))
	if len(secret) > 0 && string(secret) == token {
		logger.L().Warn("virtual_pool.reporter_session_secret_matches_write_token")
		return nil, false
	}
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			logger.L().Warn("virtual_pool.reporter_session_key_unavailable")
			return nil, false
		}
	}
	return secret, true
}

func newVirtualPoolHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// NewVirtualPoolReporter constructs a static reporter from gateway.virtual_pool config.
// Kept compatible with existing static unit tests and callers that do not pass SettingService.
func NewVirtualPoolReporter(cfg *config.Config) *VirtualPoolReporter {
	if cfg == nil || !cfg.Gateway.VirtualPool.Enabled {
		return nil
	}
	settings := cfg.Gateway.VirtualPool
	endpoint, err := ParseVirtualPoolEndpoint(settings.BaseURL)
	token := strings.TrimSpace(settings.WriteToken)
	if err != nil || token == "" || strings.ContainsAny(token, " \t\r\n") {
		logger.L().Warn("virtual_pool.reporter_invalid_configuration")
		return nil
	}
	secret, ok := resolveVirtualPoolSessionSecret(settings.SessionKeySecret, token)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	reporter := &VirtualPoolReporter{
		queue:           make(chan virtualPoolEvent, 256),
		endpoint:        endpoint,
		defaultEndpoint: endpoint,
		writeToken:      token,
		sessionSecret:   secret,
		cancel:          cancel,
		done:            make(chan struct{}),
		client:          newVirtualPoolHTTPClient(),
	}
	go reporter.run(ctx)
	return reporter
}

// NewDynamicVirtualPoolReporter constructs a reporter backed by SettingService's dynamic
// virtual pool registrations. It always starts, so admins can register pools together with
// their write tokens at runtime; Begin returns nil until an enabled, fully configured pool
// exists. gateway.virtual_pool.base_url / write_token act as defaults for pools without their own.
func NewDynamicVirtualPoolReporter(cfg *config.Config, settingService *SettingService) *VirtualPoolReporter {
	if settingService == nil {
		return NewVirtualPoolReporter(cfg)
	}
	if cfg == nil {
		return nil
	}
	settings := cfg.Gateway.VirtualPool
	token := strings.TrimSpace(settings.WriteToken)
	if token != "" && !validVirtualPoolToken(token) {
		logger.L().Warn("virtual_pool.reporter_invalid_default_write_token")
		token = ""
	}
	var defaultEndpoint string
	if strings.TrimSpace(settings.BaseURL) != "" {
		parsed, err := ParseVirtualPoolEndpoint(settings.BaseURL)
		if err != nil {
			logger.L().Warn("virtual_pool.reporter_invalid_default_base_url")
		} else {
			defaultEndpoint = parsed
		}
	}
	secret, ok := resolveVirtualPoolSessionSecret(settings.SessionKeySecret, token)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	reporter := &VirtualPoolReporter{
		queue:           make(chan virtualPoolEvent, 256),
		endpoint:        defaultEndpoint,
		defaultEndpoint: defaultEndpoint,
		writeToken:      token,
		sessionSecret:   secret,
		cancel:          cancel,
		done:            make(chan struct{}),
		client:          newVirtualPoolHTTPClient(),
		dynamicMode:     true,
		syncReader:      settingService.GetVirtualPoolRegistrations,
	}
	reporter.poolSnapshot.Store(&virtualPoolSnapshot{pools: map[string]resolvedVirtualPool{}})
	reporter.unsubscribe = settingService.SubscribeVirtualPoolRegistrations(reporter.UpdatePools)

	// Warm up persisted registrations synchronously so the very first request sees current state.
	warmCtx, warmCancel := context.WithTimeout(context.Background(), virtualPoolWarmupTimeout)
	if pools, err := settingService.GetVirtualPoolRegistrations(warmCtx); err == nil {
		reporter.UpdatePools(pools)
	} else {
		logger.L().Warn("virtual_pool.reporter_initial_load_failed", zap.Error(err))
	}
	warmCancel()

	go reporter.run(ctx)
	return reporter
}

// ProvideVirtualPoolReporter is the Wire provider wiring dynamic pool settings into VirtualPoolReporter.
func ProvideVirtualPoolReporter(cfg *config.Config, settingService *SettingService) *VirtualPoolReporter {
	return NewDynamicVirtualPoolReporter(cfg, settingService)
}

// UpdatePools atomically publishes a new immutable pool routing snapshot.
// Invoked synchronously on SettingService.SaveVirtualPoolRegistrations so the next request
// immediately observes additions, edits, base_url changes, enable/disable flips, and deletions.
func (r *VirtualPoolReporter) UpdatePools(pools []VirtualPoolRegistration) {
	if r == nil {
		return
	}
	resolved := make(map[string]resolvedVirtualPool, len(pools))
	var skipped []string
	for _, pool := range pools {
		if !pool.Enabled {
			continue
		}
		id := strings.TrimSpace(pool.ID)
		if id == "" {
			continue
		}
		endpoint := r.defaultEndpoint
		if rawURL := strings.TrimSpace(pool.BaseURL); rawURL != "" {
			parsed, err := ParseVirtualPoolEndpoint(rawURL)
			if err != nil {
				skipped = append(skipped, id+":invalid_base_url")
				continue
			}
			endpoint = parsed
		}
		if endpoint == "" {
			skipped = append(skipped, id+":missing_base_url")
			continue
		}
		writeToken := pool.resolvedToken
		if writeToken == "" && pool.TokenSource != VirtualPoolTokenSourceInvalid {
			writeToken = r.writeToken
		}
		if writeToken == "" {
			skipped = append(skipped, id+":missing_write_token")
			continue
		}
		resolved[id] = resolvedVirtualPool{id: id, endpoint: endpoint, writeToken: writeToken}
	}
	// Enabled but unusable pools drop every event, so make them visible. This also runs on the
	// periodic sync; only log when the list changes.
	summary := strings.Join(skipped, ",")
	if previous, _ := r.lastSkipped.Swap(summary).(string); summary != "" && summary != previous {
		logger.L().Warn("virtual_pool.reporter_pools_not_reporting", zap.Strings("pools", skipped))
	}
	r.poolSnapshot.Store(&virtualPoolSnapshot{pools: resolved})
}

func (r *VirtualPoolReporter) Stop() {
	if r == nil || r.cancel == nil {
		return
	}
	r.stopOnce.Do(func() {
		if r.unsubscribe != nil {
			r.unsubscribe()
		}
		r.stopped.Store(true)
		r.cancel()
		<-r.done
	})
}

type VirtualPoolAttempt struct {
	poolID            string
	endpoint          string
	writeToken        string
	stream            bool
	sent              bool
	finalized         bool
	upstreamRequestID string
	statusCode        int
	partialUsage      *ClaudeUsage
	interrupted       bool
}

func (r *VirtualPoolReporter) Begin(account *Account, stream bool) *VirtualPoolAttempt {
	if r == nil || account == nil || account.Platform != PlatformAnthropic {
		return nil
	}
	poolID := sanitizeSessionID(account.GetExtraString(VirtualPoolExtraKey))
	if poolID == "" {
		return nil
	}
	endpoint, writeToken := r.endpoint, r.writeToken
	if r.dynamicMode {
		snap, _ := r.poolSnapshot.Load().(*virtualPoolSnapshot)
		if snap == nil {
			return nil
		}
		resolved, ok := snap.pools[poolID]
		if !ok || resolved.endpoint == "" {
			return nil
		}
		endpoint, writeToken = resolved.endpoint, resolved.writeToken
	}
	return &VirtualPoolAttempt{poolID: poolID, endpoint: endpoint, writeToken: writeToken, stream: stream}
}

type virtualPoolAttemptKey struct{}

func WithVirtualPoolAttempt(ctx context.Context, attempt *VirtualPoolAttempt) context.Context {
	if attempt == nil {
		return ctx
	}
	return context.WithValue(ctx, virtualPoolAttemptKey{}, attempt)
}

func virtualPoolAttemptFromContext(ctx context.Context) *VirtualPoolAttempt {
	attempt, _ := ctx.Value(virtualPoolAttemptKey{}).(*VirtualPoolAttempt)
	return attempt
}

func observeVirtualPoolResponse(ctx context.Context, account *Account, response *http.Response) {
	attempt := virtualPoolAttemptFromContext(ctx)
	if attempt == nil {
		return
	}
	attempt.sent = true
	attempt.upstreamRequestID = ""
	attempt.statusCode = 0
	if response == nil {
		return
	}
	attempt.statusCode = response.StatusCode
	if UpstreamRequestIDHeaderName(account) != "" {
		attempt.upstreamRequestID = sanitizeSessionID(UpstreamRequestIDFromHeaders(account, response.Header))
		return
	}
	for _, name := range []string{"request-id", "x-request-id", "x-amzn-requestid"} {
		if value := sanitizeSessionID(response.Header.Get(name)); value != "" {
			attempt.upstreamRequestID = value
			return
		}
	}
}

func observeVirtualPoolStreamInterruption(ctx context.Context, usage *ClaudeUsage) {
	attempt := virtualPoolAttemptFromContext(ctx)
	if attempt != nil {
		attempt.interrupted = true
		if usage != nil {
			snapshot := *usage
			attempt.partialUsage = &snapshot
		}
	}
}

func (r *VirtualPoolReporter) sessionKey(callerID int64, signal string) string {
	signal = sanitizeSessionID(signal)
	if callerID <= 0 || signal == "" {
		return ""
	}
	mac := hmac.New(sha256.New, r.sessionSecret)
	_, _ = mac.Write([]byte(strconv.FormatInt(callerID, 10) + ":" + signal))
	return hex.EncodeToString(mac.Sum(nil))
}

func optionalVirtualPoolString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func virtualPoolTokens(usage ClaudeUsage) *virtualPoolUsage {
	cacheCreation := max(0, usage.CacheCreationInputTokens)
	if cacheCreation == 0 {
		cacheCreation = max(0, usage.CacheCreation5mTokens) + max(0, usage.CacheCreation1hTokens)
	}
	values := virtualPoolUsage{
		InputTokens:                max(0, usage.InputTokens),
		OutputTokens:               max(0, usage.OutputTokens),
		CacheCreationInputTokens:   cacheCreation,
		CacheReadInputTokens:       max(0, usage.CacheReadInputTokens),
		CacheCreation1hInputTokens: min(cacheCreation, max(0, usage.CacheCreation1hTokens)),
	}
	if values == (virtualPoolUsage{}) {
		return nil
	}
	return &values
}

func (r *VirtualPoolReporter) Enqueue(attempt *VirtualPoolAttempt, clientRequestID, requestID, signal, model string, callerID int64, startedAt time.Time, statusCode int, result *ForwardResult, forwardErr error) bool {
	if r == nil || attempt == nil || !attempt.sent || attempt.finalized || r.stopped.Load() || clientRequestID == "" {
		return false
	}
	attempt.finalized = true
	endpoint := attempt.endpoint
	if endpoint == "" {
		endpoint = r.endpoint
	}
	event := virtualPoolEvent{
		EventID: uuid.NewString(), PoolID: attempt.poolID, Sub2APIClientRequestID: clientRequestID,
		Sub2APIRequestID: optionalVirtualPoolString(requestID), UpstreamRequestID: optionalVirtualPoolString(attempt.upstreamRequestID),
		SessionKey: optionalVirtualPoolString(r.sessionKey(callerID, signal)), Model: optionalVirtualPoolString(sanitizeSessionID(model)),
		EndedAt: time.Now().UTC(), Status: "failed",
		endpoint: endpoint, writeToken: attempt.writeToken,
	}
	if !startedAt.IsZero() {
		start := startedAt.UTC()
		event.StartedAt = &start
	}
	if statusCode == 0 {
		statusCode = attempt.statusCode
	}
	if statusCode >= 100 && statusCode <= 599 {
		event.StatusCode = &statusCode
	}
	if result != nil {
		event.Usage = virtualPoolTokens(result.Usage)
	} else if attempt.partialUsage != nil {
		event.Usage = virtualPoolTokens(*attempt.partialUsage)
	}
	if attempt.interrupted || (result != nil && result.ClientDisconnect) ||
		(attempt.stream && forwardErr != nil && event.Usage != nil) {
		event.Status = "interrupted"
	} else if forwardErr == nil && result != nil {
		event.Status = "success"
	}
	select {
	case r.queue <- event:
		return true
	default:
		if dropped := r.dropped.Add(1); dropped&(dropped-1) == 0 {
			logger.L().Warn("virtual_pool.reporter_queue_full", zap.Uint64("dropped_total", dropped))
		}
		return false
	}
}

func (r *VirtualPoolReporter) run(ctx context.Context) {
	defer close(r.done)
	var fallbackTicker *time.Ticker
	var fallbackC <-chan time.Time
	if r.dynamicMode && r.syncReader != nil {
		fallbackTicker = time.NewTicker(virtualPoolFallbackSyncEvery)
		defer fallbackTicker.Stop()
		fallbackC = fallbackTicker.C
	}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case event := <-r.queue:
			r.send(ctx, event)
		case <-fallbackC:
			syncCtx, cancel := context.WithTimeout(ctx, virtualPoolFallbackSyncLimit)
			if pools, err := r.syncReader(syncCtx); err == nil {
				r.UpdatePools(pools)
			}
			cancel()
		}
	}
}

func (r *VirtualPoolReporter) send(ctx context.Context, event virtualPoolEvent) {
	endpoint := event.endpoint
	if endpoint == "" {
		endpoint = r.endpoint
	}
	if endpoint == "" {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		logger.L().Warn("virtual_pool.reporter_encode_failed")
		return
	}
	statusCode := 0
	for requestNumber := 0; requestNumber < 3 && ctx.Err() == nil; requestNumber++ {
		if requestNumber > 0 && sleepWithContext(ctx, time.Duration(requestNumber)*150*time.Millisecond) != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			break
		}
		req.Header.Set("Authorization", "Bearer "+event.writeToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := r.client.Do(req)
		if err != nil {
			statusCode = 0
			continue
		}
		statusCode = resp.StatusCode
		_ = resp.Body.Close()
		if statusCode == http.StatusOK {
			return
		}
		if statusCode != http.StatusRequestTimeout && statusCode != http.StatusTooManyRequests && statusCode < 500 {
			break
		}
	}
	if ctx.Err() == nil {
		logger.L().Warn("virtual_pool.reporter_delivery_failed", zap.String("event_id", event.EventID), zap.String("pool_id", event.PoolID), zap.Int("status_code", statusCode))
	}
}
