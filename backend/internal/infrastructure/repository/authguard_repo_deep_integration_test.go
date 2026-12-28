//go:build integration

package repository

import (
	"testing"
	"time"

	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_CompleteRechecksAuthorityRouteAndLifecycle(t *testing.T) {
	t.Run("inactive actor is rejected before credential write", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "inactive-actor", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)

		require.NoError(t, f.client.User.UpdateOneID(f.user.ID).
			SetStatus(domain.StatusDisabled).Exec(f.ctx))
		_, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: f.account,
			Account:  f.newCandidate(f.account, "actor-rejected"),
		})
		require.ErrorIs(t, err, authguard.ErrSuperseded)

		current, err := f.accounts.GetByID(f.ctx, accountID)
		require.NoError(t, err)
		require.Equal(t, "old-access", current.GetCredential("access_token"))
	})

	t.Run("non-admin actor is rejected even when active", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "non-admin-actor", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)

		require.NoError(t, f.client.User.UpdateOneID(f.user.ID).
			SetRole(domain.RoleUser).Exec(f.ctx))
		_, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: f.account,
			Account:  f.newCandidate(f.account, "actor-role-rejected"),
		})
		require.ErrorIs(t, err, authguard.ErrSuperseded)
	})

	t.Run("proxy row mutation is rejected even when account proxy id is unchanged", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		proxy := mustCreateProxy(t, f.client, &service.Proxy{
			Name:     f.prefix + "proxy",
			Protocol: "http",
			Host:     "proxy.example.test",
			Port:     8080,
			Username: "before-user",
			Password: "before-pass",
		})
		require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
			SetProxyID(proxy.ID).Exec(f.ctx))
		expected, err := f.accounts.GetByID(f.ctx, f.account.ID)
		require.NoError(t, err)

		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "proxy-row", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)
		require.NoError(t, f.client.Proxy.UpdateOneID(proxy.ID).
			SetHost("proxy-changed.example.test").Exec(f.ctx))

		_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: expected,
			Account:  f.newCandidate(expected, "proxy-rejected"),
		})
		require.ErrorIs(t, err, authguard.ErrSuperseded)
	})

	t.Run("expired owner is rejected before existing-account credential write", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		expired := time.Now().UTC().Add(-time.Minute)
		require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
			SetAutoPauseOnExpired(true).SetExpiresAt(expired).Exec(f.ctx))
		expected, err := f.accounts.GetByID(f.ctx, f.account.ID)
		require.NoError(t, err)

		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "expired-owner", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)
		_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: expected,
			Account:  f.newCandidate(expected, "expired-rejected"),
		})
		require.ErrorIs(t, err, authguard.ErrSuperseded)
	})

	t.Run("shadow owner is rejected by the owner-state predicate", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		expected, err := f.accounts.GetByID(f.ctx, f.account.ID)
		require.NoError(t, err)
		parent := mustCreateAccount(t, f.client, &service.Account{
			Name:        f.prefix + "shadow-parent",
			Platform:    domain.PlatformOpenAI,
			Type:        domain.AccountTypeOAuth,
			Status:      domain.StatusActive,
			Schedulable: true,
		})
		parentID := parent.ID
		require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
			SetParentAccountID(parentID).
			SetQuotaDimension(dbaccount.QuotaDimensionSpark).
			Exec(f.ctx))

		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "shadow-owner", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)
		_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: expected,
			Account:  f.newCandidate(expected, "shadow-rejected"),
		})
		require.ErrorIs(t, err, authguard.ErrSuperseded)
	})

	t.Run("expired lease and deadline both block completion", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			update string
		}{
			{
				name:   "lease",
				update: `UPDATE external_authorization_jobs SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`,
			},
			{
				name:   "deadline",
				update: `UPDATE external_authorization_jobs SET deadline=NOW()-INTERVAL '1 second' WHERE id=$1`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newAuthGuardIntegrationFixture(t, true)
				accountID := f.account.ID
				registration, _ := f.createRegistration(t, &accountID, "expired-"+tc.name, "import", "queued", "authorize")
				job := f.claimAuthorize(t, registration.ID)
				_, err := integrationDB.ExecContext(f.ctx, tc.update, job.ID)
				require.NoError(t, err)

				_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
					Expected: f.account,
					Account:  f.newCandidate(f.account, "lifecycle-rejected"),
				})
				require.ErrorIs(t, err, authguard.ErrLeaseLost)
			})
		}
	})
}

func TestAuthorizationGuardIntegration_UpdateRegistrationCancelsNonSyncJobsOnly(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	registration, initial := f.createRegistration(t, nil, "revision-cancel", "import", "done", "done")

	active, err := f.store.Queue(f.ctx, authguard.Job{
		ID:             uuid.NewString(),
		RegistrationID: registration.ID,
		Kind:           "manual",
		Trigger:        "manual",
		Status:         "queued",
		Stage:          "authorize",
		ConfigVersion:  1,
		SecretVersion:  1,
		Attempt:        1,
		NextRunAt:      time.Now().UTC(),
		Deadline:       time.Now().UTC().Add(20 * time.Minute),
	})
	require.NoError(t, err)

	// A sync checkpoint is allowed to coexist with a new active job only when
	// it is already terminal; UpdateRegistration must still leave its stage
	// untouched while cancelling the active non-sync job.
	_, err = integrationDB.ExecContext(f.ctx, `
		UPDATE external_authorization_jobs
		   SET status='succeeded', stage='sync', lease_token='', lease_until=NULL
		 WHERE id=$1
	`, initial.ID)
	require.NoError(t, err)

	updated := registration
	updated.Revision++
	updated.Name = f.prefix + "revision-cancel-updated"
	_, err = f.store.UpdateRegistration(f.ctx, updated, registration.Revision)
	require.NoError(t, err)

	cancelled, err := f.store.GetJob(f.ctx, active.ID)
	require.NoError(t, err)
	require.Equal(t, "superseded", cancelled.Status)
	require.Equal(t, "done", cancelled.Stage)
	require.Equal(t, "settings_changed", cancelled.Reason)

	syncCheckpoint, err := f.store.GetJob(f.ctx, initial.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", syncCheckpoint.Status)
	require.Equal(t, "sync", syncCheckpoint.Stage)
}

func TestAuthorizationGuardIntegration_CaptureFailureAndCompletePublishOutbox(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	accountID := f.account.ID
	registration, _ := f.createRegistration(t, &accountID, "outbox", "import", "done", "done")
	failureJob := authguard.Job{
		ID:             uuid.NewString(),
		RegistrationID: registration.ID,
		AccountID:      &accountID,
		Kind:           "automatic",
		Trigger:        "refresh_failed",
		Status:         "queued",
		Stage:          "authorize",
		ConfigVersion:  1,
		SecretVersion:  1,
		Attempt:        1,
		NextRunAt:      time.Now().UTC(),
		Deadline:       time.Now().UTC().Add(20 * time.Minute),
	}
	outboxCount := func() int {
		var count int
		require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
			SELECT COUNT(*) FROM scheduler_outbox
			 WHERE account_id=$1 AND event_type=$2
		`, accountID, domain.SchedulerOutboxEventAccountChanged).Scan(&count))
		return count
	}
	before := outboxCount()
	handled, err := f.store.CaptureFailure(f.ctx, f.account, failureJob.Trigger, failureJob)
	require.NoError(t, err)
	require.True(t, handled)
	require.Equal(t, before+1, outboxCount(), "failure pause must publish an account-changed event in its transaction")

	job := f.claimAuthorize(t, registration.ID)
	_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
		Expected: f.account,
		Account:  f.newCandidate(f.account, "outbox-recovered"),
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, outboxCount(), before+2,
		"credential recovery must publish a second account-changed event atomically")
}

func TestAuthorizationGuardIntegration_ManualPauseRevokesGuardOwnership(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	accountID := f.account.ID
	registration, _ := f.createRegistration(t, &accountID, "manual-takeover", "import", "done", "done")
	failureJob := authguard.Job{
		ID:             uuid.NewString(),
		RegistrationID: registration.ID,
		AccountID:      &accountID,
		Kind:           "automatic",
		Trigger:        "refresh_failed",
		Status:         "queued",
		Stage:          "authorize",
		ConfigVersion:  1,
		SecretVersion:  1,
		Attempt:        1,
		NextRunAt:      time.Now().UTC(),
		Deadline:       time.Now().UTC().Add(20 * time.Minute),
	}
	handled, err := f.store.CaptureFailure(f.ctx, f.account, failureJob.Trigger, failureJob)
	require.NoError(t, err)
	require.True(t, handled)

	// Use the real account repository entry point, including its same-value
	// handling. A manual false must revoke the guard pause token even though the
	// account is already unschedulable.
	require.NoError(t, f.accounts.SetSchedulable(f.ctx, accountID, false))
	var pauseVersion *int64
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
		SELECT pause_version FROM external_authorization_registrations WHERE id=$1
	`, registration.ID).Scan(&pauseVersion))
	require.Nil(t, pauseVersion)

	job := f.claimAuthorize(t, registration.ID)
	_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{
		Expected: f.account,
		Account:  f.newCandidate(f.account, "manual-takeover-recovery"),
	})
	require.NoError(t, err)
	result, err := f.accounts.GetByID(f.ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, "manual-takeover-recovery", result.GetCredential("access_token"))
	require.False(t, result.Schedulable, "manual pause must survive credential recovery")
	require.Equal(t, domain.StatusActive, result.Status)
	require.Empty(t, result.ErrorMessage)
}

func TestAuthorizationGuardIntegration_ClaimReclaimsRunningWithoutLease(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	registration, job := f.createRegistration(t, nil, "running-no-lease", "import", "running", "authorize")
	_, err := integrationDB.ExecContext(f.ctx, `
		UPDATE external_authorization_jobs
		   SET lease_token='', lease_until=NULL, next_run_at=NOW()-INTERVAL '1 second'
		 WHERE id=$1
	`, job.ID)
	require.NoError(t, err)

	claimed, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, registration.ID, claimed.RegistrationID)
	require.Equal(t, "running", claimed.Status)
	require.NotNil(t, claimed.LeaseUntil)
	require.True(t, claimed.LeaseUntil.After(time.Now().UTC()))
}
