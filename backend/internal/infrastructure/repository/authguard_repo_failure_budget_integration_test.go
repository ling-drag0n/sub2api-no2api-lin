//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_FailureWaitsForExplicitRetry(t *testing.T) {
	for _, terminal := range []string{"action_required", "cancelled", "superseded"} {
		t.Run(terminal, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			reg, _ := f.createRegistration(t, &accountID, "failure-budget", "import", "succeeded", "done")
			nextJob := func() authguard.Job {
				now := time.Now().UTC()
				return authguard.Job{
					ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: &accountID,
					Kind: "automatic", Trigger: "refresh_failed", Status: "queued", Stage: "authorize",
					ConfigVersion: 1, SecretVersion: reg.Revision, Attempt: 1,
					NextRunAt: now, Deadline: now.Add(20 * time.Minute),
				}
			}
			handled, err := f.store.CaptureFailure(f.ctx, f.account, "refresh_failed", nextJob())
			require.NoError(t, err)
			require.True(t, handled)
			job := f.claimAuthorize(t, reg.ID)
			job.Status, job.Stage, job.Reason = terminal, "done", "invalid_credentials"
			require.NoError(t, f.store.SaveJob(f.ctx, job, "authorize"))

			for range 2 {
				current, err := f.accounts.GetByID(f.ctx, accountID)
				require.NoError(t, err)
				handled, err := f.store.CaptureFailure(f.ctx, current, "refresh_failed", nextJob())
				require.NoError(t, err)
				require.True(t, handled)
			}
			var count int
			require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
				SELECT COUNT(*) FROM external_authorization_jobs
				 WHERE registration_id=$1 AND kind='automatic'
			`, reg.ID).Scan(&count))
			require.Equal(t, 1, count, "inspection must not reopen the exhausted incident")

			manual := nextJob()
			manual.Kind, manual.Trigger = "manual", "manual"
			queued, err := f.store.Queue(f.ctx, manual)
			require.NoError(t, err)
			require.Equal(t, manual.ID, queued.ID, "explicit retry must remain available")
		})
	}
}

func TestAuthorizationGuardIntegration_RepeatedTerminalFailureDuringIndependentPause(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "manual-pause", "import", "succeeded", "done")
	require.NoError(t, f.accounts.SetSchedulableWithReasonAndAutoEnable(f.ctx, f.account.ID, false, "手动暂停", "manual", nil))
	guard := authguard.NewService(f.store, nil, nil, nil, false)
	for _, reason := range []string{"workspace_deactivated", "workspace_deactivated", "refresh_failed", "account_disabled", "account_disabled"} {
		handled, err := guard.HandleAuthorizationFailure(f.ctx, f.account, reason)
		require.NoError(t, err)
		require.True(t, handled)
	}
	var total, deactivated, disabled int
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE reason='workspace_deactivated'),
		       COUNT(*) FILTER (WHERE reason='account_disabled')
		  FROM external_authorization_jobs WHERE registration_id=$1 AND kind='automatic'
	`, reg.ID).Scan(&total, &deactivated, &disabled))
	require.Equal(t, 2, total, "刷新失败不能重开等待人工处理的任务")
	require.Equal(t, 1, deactivated)
	require.Equal(t, 1, disabled)
	updated, err := f.store.GetRegistration(f.ctx, reg.ID)
	require.NoError(t, err)
	require.Equal(t, "account_disabled", updated.LastReason)
	current, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.True(t, current.ManuallyPaused())
}

func TestAuthorizationGuardIntegration_ChangedLoginReopensFailureBudget(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	accountID := f.account.ID
	reg, _ := f.createRegistration(t, &accountID, "changed-login", "import", "succeeded", "done")
	job := authguard.Job{
		ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: &accountID,
		Kind: "automatic", Trigger: "refresh_failed", Status: "action_required", Stage: "done",
		ConfigVersion: 1, SecretVersion: reg.Revision, Attempt: 1,
		NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
	}
	handled, err := f.store.CaptureFailure(f.ctx, f.account, "refresh_failed", job)
	require.NoError(t, err)
	require.True(t, handled)
	updated := reg
	updated.Revision++
	updated.LoginCiphertext = "corrected-login-fixture"
	_, err = f.store.UpdateRegistration(f.ctx, updated, reg.Revision)
	require.NoError(t, err)

	current, err := f.accounts.GetByID(f.ctx, accountID)
	require.NoError(t, err)
	job.ID, job.SecretVersion, job.Status, job.Stage = uuid.NewString(), updated.Revision, "queued", "authorize"
	handled, err = f.store.CaptureFailure(f.ctx, current, "refresh_failed", job)
	require.NoError(t, err)
	require.True(t, handled)
	saved, err := f.store.GetJob(f.ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, "queued", saved.Status)
}
