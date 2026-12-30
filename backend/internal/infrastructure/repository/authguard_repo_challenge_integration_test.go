//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_ChallengeCancelOrderAndHandleRetention(t *testing.T) {
	t.Run("cancel then late challenge", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		reg, _ := f.createRegistration(t, &accountID, "cancel-first", "import", "queued", "authorize")
		claimed := f.claimAuthorize(t, reg.ID)
		_, err := f.store.Cancel(f.ctx, claimed.ID)
		require.NoError(t, err)

		claimed.Status, claimed.Stage = "action_required", "done"
		claimed.Reason = "email_otp_required"
		claimed.ChallengeCiphertext = "cipher-cancel-first"
		saved, err := f.store.SaveChallenge(f.ctx, claimed)
		require.NoError(t, err)
		require.Equal(t, "cancelled", saved.Status)
		require.Equal(t, "external_cancel_pending", saved.Reason)
		require.Equal(t, claimed.ChallengeCiphertext, saved.ChallengeCiphertext)
		require.True(t, saved.CanCancel)

		// A failed/late external cancellation keeps the opaque handle. A stale
		// acknowledgement must not clear it.
		stale, err := f.store.ClearChallenge(f.ctx, saved.ID, "different-handle")
		require.NoError(t, err)
		require.Equal(t, saved.ChallengeCiphertext, stale.ChallengeCiphertext)
		cleared, err := f.store.ClearChallenge(f.ctx, saved.ID, saved.ChallengeCiphertext)
		require.NoError(t, err)
		require.Empty(t, cleared.ChallengeCiphertext)
		require.Equal(t, "cancelled", cleared.Reason)
	})

	t.Run("challenge then cancel", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		reg, _ := f.createRegistration(t, &accountID, "challenge-first", "import", "queued", "authorize")
		claimed := f.claimAuthorize(t, reg.ID)
		claimed.Status, claimed.Stage = "action_required", "done"
		claimed.Reason = "additional_verification"
		claimed.ChallengeCiphertext = "cipher-challenge-first"
		saved, err := f.store.SaveChallenge(f.ctx, claimed)
		require.NoError(t, err)
		require.Equal(t, "action_required", saved.Status)
		require.Equal(t, "done", saved.Stage)

		cancelled, err := f.store.Cancel(f.ctx, saved.ID)
		require.NoError(t, err)
		require.Equal(t, "cancelled", cancelled.Status)
		require.Equal(t, "external_cancel_pending", cancelled.Reason)
		require.Equal(t, saved.ChallengeCiphertext, cancelled.ChallengeCiphertext)
	})
}

func TestAuthorizationGuardIntegration_ChallengeBlocksDuplicateQueueAndHidesCipher(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	accountID := f.account.ID
	reg, _ := f.createRegistration(t, &accountID, "challenge-duplicate", "import", "queued", "authorize")
	claimed := f.claimAuthorize(t, reg.ID)
	claimed.Status, claimed.Stage = "action_required", "done"
	claimed.Reason = "email_otp_required"
	claimed.ChallengeCiphertext = "cipher-duplicate"
	saved, err := f.store.SaveChallenge(f.ctx, claimed)
	require.NoError(t, err)

	duplicate, err := f.store.Queue(f.ctx, authguard.Job{
		ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: &accountID,
		Kind: "manual", Trigger: "manual", Status: "queued", Stage: "authorize",
		ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
		NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
	})
	require.NoError(t, err)
	require.Equal(t, saved.ID, duplicate.ID)
	require.Equal(t, saved.ChallengeCiphertext, duplicate.ChallengeCiphertext)

	var count int
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
		SELECT COUNT(*) FROM external_authorization_jobs WHERE registration_id=$1
	`, reg.ID).Scan(&count))
	require.Equal(t, 1, count)
	raw, err := json.Marshal(duplicate)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "cipher-duplicate")
}

func TestAuthorizationGuardIntegration_SaveChallengeRejectsSyncAndSucceeded(t *testing.T) {
	for _, status := range []string{"running", "succeeded"} {
		t.Run(status, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			reg, _ := f.createRegistration(t, &accountID, "challenge-"+status, "import", "queued", "authorize")
			claimed := f.claimAuthorize(t, reg.ID)
			if status == "running" {
				_, err := f.store.Complete(f.ctx, claimed, authguard.CommitPlan{
					Expected: f.account, Account: f.newCandidate(f.account, "challenge-sync"),
				})
				require.NoError(t, err)
			} else {
				claimed.Status, claimed.Stage = "succeeded", "done"
				claimed.NextRunAt = time.Now().UTC().Add(time.Minute)
				require.NoError(t, f.store.SaveJob(f.ctx, claimed, "authorize"))
			}
			claimed.ChallengeCiphertext = "late-cipher"
			_, err := f.store.SaveChallenge(f.ctx, claimed)
			require.ErrorIs(t, err, authguard.ErrLeaseLost)
		})
	}
}

func TestAuthorizationGuardIntegration_LateChallengeSurvivesNewTask(t *testing.T) {
	for _, terminal := range []string{"cancelled", "superseded"} {
		t.Run(terminal, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			reg, _ := f.createRegistration(t, &accountID, "late-"+terminal, "import", "queued", "authorize")
			old := f.claimAuthorize(t, reg.ID)
			if terminal == "cancelled" {
				_, err := f.store.Cancel(f.ctx, old.ID)
				require.NoError(t, err)
			} else {
				reg.Revision++
				_, err := f.store.UpdateRegistration(f.ctx, reg, reg.Revision-1)
				require.NoError(t, err)
			}
			newJob := authguard.Job{
				ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: &accountID,
				Kind: "manual", Trigger: "manual", Status: "queued", Stage: "authorize",
				ConfigVersion: 1, SecretVersion: reg.Revision, Attempt: 1,
				NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
			}
			queued, err := f.store.Queue(f.ctx, newJob)
			require.NoError(t, err)
			require.Equal(t, newJob.ID, queued.ID)

			// The old result arrives after the replacement was already queued.
			old.Reason, old.ChallengeCiphertext = "email_otp_required", "late-handle-"+terminal
			saved, err := f.store.SaveChallenge(f.ctx, old)
			require.NoError(t, err)
			require.Equal(t, terminal, saved.Status)
			require.Equal(t, old.ChallengeCiphertext, saved.ChallengeCiphertext)
			page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{Page: 1, PageSize: 20, Search: reg.Email})
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			require.Equal(t, old.ID, page.Items[0].LastJob.ID)
			require.True(t, page.Items[0].LastJob.CanCancel)
			_, _, err = f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
			require.ErrorIs(t, err, authguard.ErrNotFound)

			newJob.ID = uuid.NewString()
			blocked, err := f.store.Queue(f.ctx, newJob)
			require.NoError(t, err)
			require.Equal(t, old.ID, blocked.ID)
			var count int
			require.NoError(t, integrationDB.QueryRowContext(f.ctx,
				`SELECT COUNT(*) FROM external_authorization_jobs WHERE registration_id=$1`, reg.ID).Scan(&count))
			require.Equal(t, 2, count)
			_, err = f.store.ClearChallenge(f.ctx, old.ID, old.ChallengeCiphertext)
			require.NoError(t, err)
			page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{Page: 1, PageSize: 20, Search: reg.Email})
			require.NoError(t, err)
			require.Equal(t, queued.ID, page.Items[0].LastJob.ID)
			claimed, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
			require.NoError(t, err)
			require.Equal(t, queued.ID, claimed.ID)
		})
	}
}

func TestAuthorizationGuardIntegration_MultipleLateHandlesRemainReachable(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	reg, _ := f.createRegistration(t, nil, "multiple-handles", "import", "queued", "authorize")
	old := f.claimAuthorize(t, reg.ID)
	_, err := f.store.Cancel(f.ctx, old.ID)
	require.NoError(t, err)
	newJob := old
	newJob.ID, newJob.Status, newJob.Stage, newJob.LeaseToken = uuid.NewString(), "queued", "authorize", ""
	_, err = f.store.Queue(f.ctx, newJob)
	require.NoError(t, err)
	newJob = f.claimAuthorize(t, reg.ID)
	newJob.Reason, newJob.ChallengeCiphertext = "phone_otp_required", "new-handle"
	_, err = f.store.SaveChallenge(f.ctx, newJob)
	require.NoError(t, err)
	old.Reason, old.ChallengeCiphertext = "email_otp_required", "old-late-handle"
	_, err = f.store.SaveChallenge(f.ctx, old)
	require.NoError(t, err)
	// Cleaning the visible handle reveals the other one instead of losing it.
	_, err = f.store.ClearChallenge(f.ctx, newJob.ID, newJob.ChallengeCiphertext)
	require.NoError(t, err)
	page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{Page: 1, PageSize: 20, Search: reg.Email})
	require.NoError(t, err)
	require.Equal(t, old.ID, page.Items[0].LastJob.ID)
	require.True(t, page.Items[0].LastJob.CanCancel)
}
