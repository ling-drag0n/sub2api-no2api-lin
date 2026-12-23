//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_ReauthorizationPreservesAccountConfiguration(t *testing.T) {
	for _, manualPause := range []bool{false, true} {
		name := "active account"
		if manualPause {
			name = "manually paused account"
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			proxy := mustCreateProxy(t, f.client, &service.Proxy{Name: f.prefix + "proxy"})
			group := mustCreateGroup(t, f.client, &service.Group{
				Name:     f.prefix + "group",
				Platform: domain.PlatformOpenAI,
			})
			t.Cleanup(func() {
				_, err := integrationDB.ExecContext(f.ctx, `DELETE FROM account_groups WHERE group_id=$1`, group.ID)
				require.NoError(t, err)
				_, err = integrationDB.ExecContext(f.ctx, `DELETE FROM groups WHERE id=$1`, group.ID)
				require.NoError(t, err)
			})

			expiresAt := time.Now().UTC().Add(24 * time.Hour)
			loadFactor := 23
			err := f.client.Account.UpdateOneID(accountID).
				SetName(f.prefix + "configured").
				SetNotes("configured-note").
				SetConcurrency(37).
				SetPriority(11).
				SetRateMultiplier(1.5).
				SetLoadFactor(loadFactor).
				SetExpiresAt(expiresAt).
				SetAutoPauseOnExpired(true).
				SetSchedulable(!manualPause).
				SetProxyID(proxy.ID).
				SetExtra(map[string]any{"keep": "configuration", "number": float64(7)}).
				Exec(f.ctx)
			require.NoError(t, err)
			_, err = f.client.AccountGroup.Create().
				SetAccountID(accountID).
				SetGroupID(group.ID).
				SetPriority(4).
				Save(f.ctx)
			require.NoError(t, err)

			registration, _ := f.createRegistration(t, &accountID, "config", "manual", "queued", "authorize")
			current, err := f.accounts.GetByID(f.ctx, accountID)
			require.NoError(t, err)
			job := f.claimAuthorize(t, registration.ID)
			// These edits occur after the authorization baseline was captured.
			require.NoError(t, f.client.Account.UpdateOneID(accountID).
				SetName(f.prefix+"edited-during-authorization").
				SetConcurrency(41).
				Exec(f.ctx))

			// The external authorization result intentionally contains conflicting account
			// configuration. Existing-account completion must persist credentials only.
			candidate := f.newCandidate(current, "reauthorized-access")
			candidate.Name = "candidate-name-must-not-win"
			note := "candidate-note-must-not-win"
			candidate.Notes = &note
			candidate.Concurrency = 99
			candidate.Priority = 99
			rate := 9.9
			candidate.RateMultiplier = &rate
			load := 99
			candidate.LoadFactor = &load
			candidateExpiry := time.Now().UTC().Add(2 * time.Hour)
			candidate.ExpiresAt = &candidateExpiry
			candidate.AutoPauseOnExpired = false
			candidate.Extra = map[string]any{"replace": true}

			result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: current, Account: candidate})
			require.NoError(t, err)
			require.False(t, result.Resumed)

			saved, err := f.accounts.GetByID(f.ctx, accountID)
			require.NoError(t, err)
			require.Equal(t, "reauthorized-access", saved.GetCredential("access_token"))
			require.Equal(t, f.prefix+"edited-during-authorization", saved.Name)
			require.NotNil(t, saved.Notes)
			require.Equal(t, "configured-note", *saved.Notes)
			require.Equal(t, 41, saved.Concurrency)
			require.Equal(t, 11, saved.Priority)
			require.NotNil(t, saved.RateMultiplier)
			require.Equal(t, 1.5, *saved.RateMultiplier)
			require.NotNil(t, saved.LoadFactor)
			require.Equal(t, loadFactor, *saved.LoadFactor)
			require.NotNil(t, saved.ExpiresAt)
			require.WithinDuration(t, expiresAt, *saved.ExpiresAt, time.Second)
			require.True(t, saved.AutoPauseOnExpired)
			require.NotNil(t, saved.ProxyID)
			require.Equal(t, proxy.ID, *saved.ProxyID)
			require.Equal(t, "configuration", saved.Extra["keep"])
			require.Equal(t, float64(7), saved.Extra["number"])
			require.Equal(t, domain.StatusActive, saved.Status)
			require.Equal(t, !manualPause, saved.Schedulable)

			var groupCount int
			require.NoError(t, integrationDB.QueryRowContext(f.ctx,
				`SELECT COUNT(*) FROM account_groups WHERE account_id=$1 AND group_id=$2 AND priority=4`,
				accountID, group.ID).Scan(&groupCount))
			require.Equal(t, 1, groupCount)
		})
	}
}
