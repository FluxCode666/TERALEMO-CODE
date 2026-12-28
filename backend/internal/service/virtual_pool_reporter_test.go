package service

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
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestVirtualPoolReporterRetryReusesFinalEvent(t *testing.T) {
	received := make(chan []byte, 3)
	pool := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/events/v1/usage" || request.Header.Get("Authorization") != "Bearer test-writer" {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(received) == 0 {
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
		received <- body
	}))
	defer pool.Close()
	reporter := NewVirtualPoolReporter(&config.Config{Gateway: config.GatewayConfig{VirtualPool: config.VirtualPoolConfig{
		Enabled: true, BaseURL: pool.URL, WriteToken: "test-writer",
	}}})
	require.NotNil(t, reporter)
	t.Cleanup(reporter.Stop)

	account := &Account{Platform: PlatformAnthropic, Extra: map[string]any{"virtual_pool_id": "test-pool"}}
	attempt := reporter.Begin(account, true)
	ctx := WithVirtualPoolAttempt(context.Background(), attempt)
	headers := http.Header{}
	headers.Set("request-id", "test-third-party-id")
	headers.Set("Set-Cookie", "synthetic-not-for-reporting")
	observeVirtualPoolResponse(ctx, account, &http.Response{Header: headers})
	start := time.Now().UTC()
	require.True(t, reporter.Enqueue(attempt, "client-test", "local-test", "test-session", "claude-test", 42, start, http.StatusOK,
		&ForwardResult{Stream: true, Usage: ClaudeUsage{InputTokens: 11, OutputTokens: 3, CacheCreationInputTokens: 5, CacheReadInputTokens: 7}}, io.ErrUnexpectedEOF))
	require.Eventually(t, func() bool { return len(received) == 2 }, 3*time.Second, 10*time.Millisecond)
	first, second := <-received, <-received
	require.Equal(t, first, second)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(first, &payload))
	require.Len(t, payload, 12)
	eventID, ok := payload["event_id"].(string)
	require.True(t, ok)
	_, err := uuid.Parse(eventID)
	require.NoError(t, err)
	require.Equal(t, "test-pool", payload["pool_id"])
	require.Equal(t, "client-test", payload["sub2api_client_request_id"])
	require.Equal(t, "local-test", payload["sub2api_request_id"])
	require.Equal(t, "test-third-party-id", payload["upstream_request_id"])
	require.Equal(t, "interrupted", payload["status"])
	require.Equal(t, map[string]any{"input_tokens": float64(11), "output_tokens": float64(3), "cache_creation_input_tokens": float64(5), "cache_read_input_tokens": float64(7)}, payload["usage"])
	require.NotContains(t, string(first), "test-session")
	require.NotContains(t, string(first), "synthetic-not-for-reporting")
}

func TestVirtualPoolReporterOptInAndFinalAttempt(t *testing.T) {
	var disabled *VirtualPoolReporter
	require.Nil(t, NewVirtualPoolReporter(&config.Config{}))
	require.Nil(t, disabled.Begin(&Account{Platform: PlatformAnthropic}, false))
	reporter := &VirtualPoolReporter{queue: make(chan virtualPoolEvent, 1), sessionSecret: []byte("synthetic-test-secret")}
	bound := &Account{Platform: PlatformAnthropic, Extra: map[string]any{"virtual_pool_id": "pool"}}
	require.Nil(t, reporter.Begin(&Account{Platform: PlatformAnthropic}, false))
	require.Nil(t, reporter.Begin(&Account{Platform: PlatformOpenAI, Extra: bound.Extra}, false))
	require.Nil(t, reporter.Begin(&Account{Platform: PlatformAnthropic, Extra: map[string]any{"virtual_pool_id": 1}}, false))
	attempt := reporter.Begin(bound, false)
	ctx := WithVirtualPoolAttempt(context.Background(), attempt)
	headers := http.Header{}
	headers.Set("x-request-id", "earlier-attempt")
	observeVirtualPoolResponse(ctx, bound, &http.Response{Header: headers})
	observeVirtualPoolResponse(ctx, bound, nil)
	start := time.Now()
	require.False(t, reporter.Enqueue(reporter.Begin(&Account{Platform: PlatformAnthropic}, false), "client", "", "", "", 1, start, 0, nil, io.EOF))
	require.True(t, reporter.Enqueue(attempt, "client", "", "", "claude-test", 1, start, http.StatusBadGateway, nil, io.EOF))
	require.False(t, reporter.Enqueue(attempt, "client", "", "", "claude-test", 1, start, http.StatusBadGateway, nil, io.EOF))
	event := <-reporter.queue
	require.Equal(t, "failed", event.Status)
	require.Nil(t, event.Usage)
	require.Nil(t, event.UpstreamRequestID)
	require.Nil(t, event.Sub2APIRequestID)
	require.Nil(t, event.SessionKey)
}

func TestVirtualPoolSessionIsolation(t *testing.T) {
	first := &VirtualPoolReporter{sessionSecret: []byte("first-synthetic-instance")}
	second := &VirtualPoolReporter{sessionSecret: []byte("second-synthetic-instance")}
	key := first.sessionKey(12, "native-session")
	require.NotEmpty(t, key)
	require.Equal(t, key, first.sessionKey(12, "native-session"))
	require.NotEqual(t, key, first.sessionKey(34, "native-session"))
	require.NotEqual(t, key, second.sessionKey(12, "native-session"))
	require.Empty(t, first.sessionKey(12, ""))
	require.Empty(t, first.sessionKey(12, strings.Repeat("a", 256)))
}

func TestVirtualPoolSessionKeyPersistsWithConfiguredSecret(t *testing.T) {
	create := func(secret, token string) *VirtualPoolReporter {
		reporter := NewVirtualPoolReporter(&config.Config{Gateway: config.GatewayConfig{VirtualPool: config.VirtualPoolConfig{
			Enabled: true, BaseURL: "http://127.0.0.1:8788", WriteToken: token, SessionKeySecret: secret,
		}}})
		t.Cleanup(reporter.Stop)
		return reporter
	}
	before := create("stable-synthetic-session-key", "synthetic-old-writer")
	after := create("stable-synthetic-session-key", "synthetic-new-writer")
	other := create("another-synthetic-session-key", "synthetic-old-writer")
	require.NotNil(t, before)
	require.NotNil(t, after)
	require.NotNil(t, other)
	key := before.sessionKey(42, "native-session")
	require.NotEmpty(t, key)
	require.Equal(t, key, after.sessionKey(42, "native-session"))
	require.NotEqual(t, key, other.sessionKey(42, "native-session"))
	require.Nil(t, create("synthetic-writer", "synthetic-writer"))
}

func TestVirtualPoolReporterQueueFullDoesNotBlock(t *testing.T) {
	reporter := &VirtualPoolReporter{queue: make(chan virtualPoolEvent, 1)}
	account := &Account{Platform: PlatformAnthropic, Extra: map[string]any{"virtual_pool_id": "test-pool"}}
	submit := func() bool {
		attempt := reporter.Begin(account, false)
		observeVirtualPoolResponse(WithVirtualPoolAttempt(context.Background(), attempt), account, nil)
		return reporter.Enqueue(attempt, "client", "", "", "claude-test", 1, time.Now(), 0, nil, io.EOF)
	}
	require.True(t, submit())
	done := make(chan bool, 1)
	go func() { done <- submit() }()
	select {
	case accepted := <-done:
		require.False(t, accepted)
	case <-time.After(time.Second):
		t.Fatal("enqueue blocked on a full queue")
	}
	require.Equal(t, uint64(1), reporter.dropped.Load())
}
