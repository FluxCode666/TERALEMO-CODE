package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestVirtualPoolExtra_SchedulerOutboxAndClearSemantics(t *testing.T) {
	require.True(t, shouldEnqueueSchedulerOutboxForExtraUpdates(map[string]any{
		service.VirtualPoolExtraKey: "pool-a",
	}))
	require.True(t, virtualPoolBindingClearRequested(map[string]any{
		service.VirtualPoolExtraKey: "",
	}))
	require.True(t, virtualPoolBindingClearRequested(map[string]any{
		service.VirtualPoolExtraKey: "   ",
	}))
	require.True(t, virtualPoolBindingClearRequested(map[string]any{
		service.VirtualPoolExtraKey: nil,
	}))
	require.False(t, virtualPoolBindingClearRequested(map[string]any{
		service.VirtualPoolExtraKey: "pool-a",
	}))
	require.False(t, virtualPoolBindingClearRequested(map[string]any{
		"other": "value",
	}))
}
