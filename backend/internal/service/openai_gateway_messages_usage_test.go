//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

func TestCopyOpenAIUsageFromResponsesUsageTrustsCanonicalCacheCreationValue(t *testing.T) {
	usage := &apicompat.ResponsesUsage{
		InputTokens:              20,
		OutputTokens:             2,
		CacheCreationInputTokens: 0,
		InputTokensDetails: &apicompat.ResponsesInputTokensDetails{
			CachedTokens:     3,
			CacheWriteTokens: 19,
		},
	}

	got := copyOpenAIUsageFromResponsesUsage(usage)

	require.Equal(t, 20, got.InputTokens)
	require.Equal(t, 3, got.CacheReadInputTokens)
	require.Zero(t, got.CacheCreationInputTokens)
}

func TestCopyOpenAIUsageFromResponsesUsageBillsIndependentReasoning(t *testing.T) {
	payload := []byte(`{"input_tokens":100,"output_tokens":5,"total_tokens":108,"output_tokens_details":{"reasoning_tokens":3}}`)
	var usage apicompat.ResponsesUsage
	require.NoError(t, json.Unmarshal(payload, &usage))
	require.Equal(t, 8, copyOpenAIUsageFromResponsesUsage(&usage).OutputTokens)
}
