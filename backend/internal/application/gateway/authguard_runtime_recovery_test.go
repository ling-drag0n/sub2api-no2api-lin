package gateway

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func authGuardRuntimeAccount(id, tokenVersion int64) *domain.Account {
	credentials := map[string]any{}
	if tokenVersion > 0 {
		credentials["_token_version"] = tokenVersion
	}
	return &domain.Account{
		ID:          id,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: credentials,
	}
}

func TestAuthGuardRuntimeRecoveryClearsOnlyOlderAuthBlock(t *testing.T) {
	nodeA := &OpenAIGatewayService{}
	nodeB := &OpenAIGatewayService{}
	oldSnapshot := authGuardRuntimeAccount(9001, 10)

	nodeA.BlockAccountScheduling(oldSnapshot, time.Now().Add(time.Hour), "oauth_401")
	require.True(t, nodeA.IsOpenAIAccountRuntimeBlocked(oldSnapshot))
	require.False(t, nodeB.IsOpenAIAccountRuntimeBlocked(authGuardRuntimeAccount(9001, 11)))

	newSnapshot := authGuardRuntimeAccount(9001, 11)
	require.False(t, nodeA.IsOpenAIAccountRuntimeBlocked(newSnapshot))
	require.False(t, nodeB.IsOpenAIAccountRuntimeBlocked(newSnapshot))
	_, hasVersionMetadata := nodeA.openaiAccountRuntimeBlockTokenVersion.Load(oldSnapshot.ID)
	require.False(t, hasVersionMetadata)
}

func TestAuthGuardRuntimeRecoveryDoesNotClearNewerFailureWithOldSnapshot(t *testing.T) {
	service := &OpenAIGatewayService{}
	v10 := authGuardRuntimeAccount(9002, 10)
	v11 := authGuardRuntimeAccount(9002, 11)
	v9 := authGuardRuntimeAccount(9002, 9)

	service.BlockAccountScheduling(v10, time.Now().Add(time.Hour), "missing_refresh_token")
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(v9))
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(v10))
	require.False(t, service.IsOpenAIAccountRuntimeBlocked(v11))

	service.BlockAccountScheduling(v11, time.Now().Add(time.Hour), "token_refresh_non_retryable")
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(v10),
		"an old request snapshot must not clear a block created by a newer failure")
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(v11))
}

func TestAuthGuardRuntimeRecoveryKeepsUnversionedAndUnrelatedBlocks(t *testing.T) {
	service := &OpenAIGatewayService{}
	unversioned := authGuardRuntimeAccount(9003, 0)
	versioned := authGuardRuntimeAccount(9003, 1)

	service.BlockAccountScheduling(unversioned, time.Now().Add(time.Hour), "oauth_401")
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(versioned),
		"legacy auth blocks without metadata must remain usable")
	_, hasLegacyMetadata := service.openaiAccountRuntimeBlockTokenVersion.Load(unversioned.ID)
	require.False(t, hasLegacyMetadata)

	service.ClearAccountSchedulingBlock(unversioned.ID)
	service.BlockAccountScheduling(versioned, time.Now().Add(time.Hour), "429")
	service.BlockAccountScheduling(versioned, time.Now().Add(30*time.Minute), "authorization_guard")
	require.True(t, service.IsOpenAIAccountRuntimeBlocked(authGuardRuntimeAccount(9003, 2)),
		"shorter auth failure must not overwrite a longer unrelated block")
	reason, _ := service.openaiAccountRuntimeBlockReason.Load(versioned.ID)
	require.Equal(t, "429", reason)
	_, hasUnrelatedMetadata := service.openaiAccountRuntimeBlockTokenVersion.Load(versioned.ID)
	require.False(t, hasUnrelatedMetadata)
}

func TestAuthGuardRuntimeRecoveryClearsMetadataOnExpiryAndDelete(t *testing.T) {
	service := &OpenAIGatewayService{}
	account := authGuardRuntimeAccount(9004, 4)

	service.BlockAccountScheduling(account, time.Now().Add(time.Hour), "authorization_guard")
	service.openaiAccountRuntimeBlockUntil.Store(account.ID, time.Now().Add(-time.Second))
	require.False(t, service.IsOpenAIAccountRuntimeBlocked(authGuardRuntimeAccount(9004, 4)))
	_, hasExpiredMetadata := service.openaiAccountRuntimeBlockTokenVersion.Load(account.ID)
	require.False(t, hasExpiredMetadata)

	service.BlockAccountScheduling(account, time.Now().Add(time.Hour), "oauth_401")
	service.DeleteAccountRuntimeState(account.ID)
	_, hasDeletedMetadata := service.openaiAccountRuntimeBlockTokenVersion.Load(account.ID)
	require.False(t, hasDeletedMetadata)
	require.False(t, service.IsOpenAIAccountRuntimeBlocked(account))
}

func TestAuthGuardRuntimeRecoveryPublicationPreservesNewFailures(t *testing.T) {
	for _, test := range []struct {
		name                          string
		blockVersion, recoveryVersion int64
		reason                        string
		cleared                       bool
	}{
		{"legacy block", 0, 11, "oauth_401", true},
		{"older credentials", 10, 11, "authorization_guard", true},
		{"same credentials failed again", 11, 11, "token_refresh_non_retryable", false},
		{"newer credentials failed", 12, 11, "missing_refresh_token", false},
		{"unrelated rate limit", 10, 11, "429", false},
		{"unversioned recovery", 0, 0, "oauth_401", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &OpenAIGatewayService{}
			blocked := authGuardRuntimeAccount(9005, test.blockVersion)
			service.BlockAccountScheduling(blocked, time.Now().Add(time.Hour), test.reason)

			service.ClearRecoveredAuthorizationBlock(authGuardRuntimeAccount(blocked.ID, test.recoveryVersion))

			_, hasBlock := service.openaiAccountRuntimeBlockUntil.Load(blocked.ID)
			require.Equal(t, !test.cleared, hasBlock)
			reason, hasReason := service.openaiAccountRuntimeBlockReason.Load(blocked.ID)
			require.Equal(t, !test.cleared, hasReason)
			if !test.cleared {
				require.Equal(t, test.reason, reason)
			}
			if test.cleared {
				_, hasVersion := service.openaiAccountRuntimeBlockTokenVersion.Load(blocked.ID)
				require.False(t, hasVersion)
			}
		})
	}
}

func TestAuthGuardRuntimeRecoveryKeepsLatestFailureVersion(t *testing.T) {
	for _, test := range []struct {
		name                          string
		initialVersion, secondVersion int64
		secondUntil                   time.Duration
	}{
		{"shorter new failure", 10, 11, 2 * time.Minute},
		{"longer stale failure", 11, 9, 2 * time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &OpenAIGatewayService{}
			initialUntil := time.Now().Add(time.Hour)
			service.BlockAccountScheduling(authGuardRuntimeAccount(9006, test.initialVersion), initialUntil, "oauth_401")
			service.BlockAccountScheduling(
				authGuardRuntimeAccount(9006, test.secondVersion),
				time.Now().Add(test.secondUntil), "missing_refresh_token",
			)

			service.ClearRecoveredAuthorizationBlock(authGuardRuntimeAccount(9006, 11))
			until, hasBlock := service.openaiAccountRuntimeBlockUntil.Load(int64(9006))
			require.True(t, hasBlock)
			blockedUntil, ok := until.(time.Time)
			require.True(t, ok)
			require.False(t, blockedUntil.Before(initialUntil))
			require.True(t, service.IsOpenAIAccountRuntimeBlocked(authGuardRuntimeAccount(9006, 11)))

			service.ClearRecoveredAuthorizationBlock(authGuardRuntimeAccount(9006, 12))
			_, hasBlock = service.openaiAccountRuntimeBlockUntil.Load(int64(9006))
			require.False(t, hasBlock)
		})
	}
}
