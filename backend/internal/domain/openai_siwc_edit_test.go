package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSIWCOrdinaryEditPreservesGrantAndRemovesStaleJournal(t *testing.T) {
	current := map[string]any{
		"auth_mode": "siwc", "access_token": "rotated-at", "refresh_token": "rotated-rt",
		"client_id": "new-client", "siwc_subject": "current-subject", "_token_version": int64(42),
		"siwc_host_id": "new-host", "email": "current@example.test",
	}
	stale := map[string]any{
		"auth_mode": "siwc", "access_token": "old-at", "refresh_token": "old-rt",
		"client_id": "old-client", "siwc_subject": "old-subject", "_token_version": int64(1),
		"_siwc_refresh": map[string]any{"state": "intent"}, "earliest_refresh_at": "old-schedule",
		"base_url": "https://fixture.example/v1",
	}
	merged := MergeSIWCOrdinaryEditCredentials(current, stale)
	for key, value := range current {
		require.Equal(t, value, merged[key], key)
	}
	require.Equal(t, "https://fixture.example/v1", merged["base_url"])
	require.NotContains(t, merged, "_siwc_refresh")
	require.NotContains(t, merged, "earliest_refresh_at")
	require.Equal(t, "old-rt", stale["refresh_token"], "input must not be mutated")
}

func TestSIWCOrdinaryEditPreservesPendingRotationReceipt(t *testing.T) {
	journal := map[string]any{"operation_id": "rotation", "state": "receipt", "receipt": "sealed"}
	current := map[string]any{"auth_mode": "siwc", "refresh_token": "current-rt", "_siwc_refresh": journal}
	merged := MergeSIWCOrdinaryEditCredentials(current, map[string]any{"auth_mode": "codex"})
	require.Equal(t, "siwc", merged["auth_mode"])
	require.Equal(t, journal, merged["_siwc_refresh"])
	require.Equal(t, "current-rt", merged["refresh_token"])
}
