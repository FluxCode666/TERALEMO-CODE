//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthSnapshotGroupAntigravityCLIOnlyRoundtrip(t *testing.T) {
	groupID := int64(61)
	apiKey := &APIKey{
		ID: 93, UserID: 41, GroupID: &groupID, Key: "sk-agy-roundtrip", Status: StatusActive,
		User: &User{ID: 41, Status: StatusActive},
		Group: &Group{
			ID: groupID, Name: "agy-roundtrip", Platform: PlatformGemini, Status: StatusActive,
			Hydrated: true, AntigravityCLIOnly: true,
		},
	}
	svc := &APIKeyService{}

	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.Equal(t, PlatformGemini, materialized.Group.Platform)
	require.True(t, materialized.Group.AntigravityCLIOnly)
}
