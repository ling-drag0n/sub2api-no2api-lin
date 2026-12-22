//go:build integration

package repository

import (
	"maps"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_RetentionDistinguishesStaleCredentials(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	f.createRegistration(t, &f.account.ID, "retention", "import", "queued", "authorize")

	stale := maps.Clone(f.account.Credentials)
	stale["refresh_token"] = "stale-refresh"
	deletedIDs, deleted, err := f.accounts.DeleteOAuthAccountIfCredentialsUnchanged(f.ctx, f.account.ID, stale)
	require.NoError(t, err, "a stale failure keeps its original CAS-miss behavior")
	require.False(t, deleted)
	require.Empty(t, deletedIDs)

	deletedIDs, deleted, err = f.accounts.DeleteOAuthAccountIfCredentialsUnchanged(f.ctx, f.account.ID, f.account.Credentials)
	require.ErrorIs(t, err, ports.ErrOAuthAccountManagedByAuthorizationGuard)
	require.False(t, deleted)
	require.Empty(t, deletedIDs)
	retained, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, f.account.Credentials, retained.Credentials)
}
