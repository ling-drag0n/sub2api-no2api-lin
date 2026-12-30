//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_InspectionSkipsUnboundRegistrations(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	unbound, _ := f.createRegistration(t, nil, "unbound", "import", "action_required", "done")
	bound, _ := f.createRegistration(t, &f.account.ID, "bound", "manual", "succeeded", "done")
	now := time.Now().UTC().Truncate(time.Microsecond)
	unboundDue := now.Add(-2 * time.Minute)
	for _, entry := range []struct {
		id  string
		due time.Time
	}{{unbound.ID, unboundDue}, {bound.ID, now.Add(-time.Minute)}} {
		_, err := integrationDB.ExecContext(f.ctx, `
			UPDATE external_authorization_registrations SET next_inspection_at=$1 WHERE id=$2
		`, entry.due, entry.id)
		require.NoError(t, err)
	}

	next := now.Add(30 * time.Minute)
	claimed, err := f.store.ClaimInspection(f.ctx, now, next)
	require.NoError(t, err)
	require.Equal(t, bound.ID, claimed.ID)
	require.WithinDuration(t, now.Add(-time.Minute), claimed.NextInspectionAt, time.Microsecond)
	reserved, err := f.store.GetRegistration(f.ctx, claimed.ID)
	require.NoError(t, err)
	require.WithinDuration(t, next, reserved.NextInspectionAt, time.Microsecond)
	_, err = f.store.ClaimInspection(f.ctx, now, next)
	require.ErrorIs(t, err, authguard.ErrNotFound)
	untouched, err := f.store.GetRegistration(f.ctx, unbound.ID)
	require.NoError(t, err)
	require.Nil(t, untouched.LastCheckedAt)
	require.WithinDuration(t, unboundDue, untouched.NextInspectionAt, time.Microsecond)
}

func TestAuthorizationGuardIntegration_InspectionSkipsLockedRegistrations(t *testing.T) {
	first := newAuthGuardIntegrationFixture(t, true)
	second := newAuthGuardIntegrationFixture(t, true)
	locked, _ := first.createRegistration(t, &first.account.ID, "locked", "manual", "succeeded", "done")
	available, _ := second.createRegistration(t, &second.account.ID, "available", "manual", "succeeded", "done")
	now := time.Now().UTC()
	tx, err := integrationDB.BeginTx(first.ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var lockedID string
	require.NoError(t, tx.QueryRowContext(first.ctx, `
		SELECT id FROM external_authorization_registrations WHERE id=$1 FOR UPDATE
	`, locked.ID).Scan(&lockedID))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claimed, err := second.store.ClaimInspection(ctx, now, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.Equal(t, available.ID, claimed.ID)
}

func TestAuthorizationGuardIntegration_InspectionEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, accountStatus, reason, jobStatus string
		schedulable                            bool
	}{
		{"revoked", "error", "token_revoked", "action_required", false},
		{"enabled without new credentials", "active", "token_revoked", "action_required", true},
		{"legacy revoked", "error", "inspection_failed", "succeeded", false},
		{"paused", "active", "no_issue", "succeeded", false},
		{"waiting for verification", "active", "additional_verification", "succeeded", true},
		{"recovering", "active", "", "retry_wait", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			reg, _ := f.createRegistration(t, &f.account.ID, "candidate", "manual", tc.jobStatus, "done")
			_, err := integrationDB.ExecContext(f.ctx, "UPDATE accounts SET status=$1, schedulable=$2 WHERE id=$3", tc.accountStatus, tc.schedulable, f.account.ID)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(f.ctx, "UPDATE external_authorization_registrations SET last_reason=$1 WHERE id=$2", tc.reason, reg.ID)
			require.NoError(t, err)
			now := time.Now().UTC()
			_, err = f.store.ClaimInspection(f.ctx, now, now.Add(time.Minute))
			require.ErrorIs(t, err, authguard.ErrNotFound)
			current, err := f.store.GetRegistration(f.ctx, reg.ID)
			require.NoError(t, err)
			require.True(t, current.Enabled)
			require.Equal(t, tc.reason, current.LastReason)
		})
	}
}

func TestAuthorizationGuardIntegration_RevocationDuringRecovery(t *testing.T) {
	for _, reason := range []string{"token_revoked", "account_disabled", "workspace_deactivated"} {
		t.Run(reason, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			reg, _ := f.createRegistration(t, &f.account.ID, "inflight", "automatic", "queued", "authorize")
			job := f.claimAuthorize(t, reg.ID)
			guard := authguard.NewService(f.store, nil, nil, nil, false)
			handled, err := guard.HandleAuthorizationFailure(f.ctx, f.account, reason)
			require.NoError(t, err)
			require.True(t, handled)

			result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: f.account, Account: f.newCandidate(f.account, "fresh-access")})
			if reason == "token_revoked" {
				require.NoError(t, err)
				require.True(t, result.Resumed)
			} else {
				require.ErrorIs(t, err, authguard.ErrSuperseded)
			}
			current, err := f.accounts.GetByID(f.ctx, f.account.ID)
			require.NoError(t, err)
			if reason == "token_revoked" {
				require.Equal(t, domain.StatusActive, current.Status)
				require.True(t, current.Schedulable)
				require.Equal(t, "fresh-access", current.GetOpenAIAccessToken())
			} else {
				require.Equal(t, domain.StatusError, current.Status)
				require.False(t, current.Schedulable)
				require.Equal(t, f.account.GetOpenAIAccessToken(), current.GetOpenAIAccessToken())
			}
		})
	}
}

func TestAuthorizationGuardIntegration_QualityProbeRevocationPreservesPause(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, retry := f.createRegistration(t, &f.account.ID, "quality", "manual", "succeeded", "done")
	require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).SetSchedulable(false).
		SetExtra(map[string]any{
			domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceQualityProbe,
			"account_quality_status":               "degraded",
		}).Exec(f.ctx))
	limits := scheduler.NewRateLimitService(f.accounts, nil, nil, nil, nil)
	limits.SetOpenAIAuthorizationFailureSink(authguard.NewService(f.store, nil, nil, nil, false))
	probe := scheduler.NewQualityProbeHealth(limits, f.accounts)
	probe.HandleQualityProbeError(f.ctx, f.account, "gpt-5", protocol.NewProbeUpstreamError(401, nil,
		[]byte(`{"error":{"code":"token_invalidated"}}`)))

	current, err := f.store.GetRegistration(f.ctx, reg.ID)
	require.NoError(t, err)
	require.Equal(t, "token_revoked", current.LastReason)
	require.Nil(t, current.PauseVersion, "后台登记不接管已有的停调")
	last, err := latestJob(f.ctx, integrationDB, reg.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", last.Status)
	require.Equal(t, "token_revoked", last.Reason)

	// 盾牌重授权清理旧凭据的 401，降智状态和复测权仍归质量探针。
	paused, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, domain.StatusError, paused.Status)
	require.Contains(t, paused.ErrorMessage, "Token revoked (401)")
	retry.ID, retry.Status, retry.Stage = uuid.NewString(), "queued", "authorize"
	_, err = f.store.Queue(f.ctx, retry)
	require.NoError(t, err)
	result, err := f.store.Complete(f.ctx, f.claimAuthorize(t, reg.ID), authguard.CommitPlan{
		Expected: paused, Account: f.newCandidate(paused, "new-access"),
	})
	require.NoError(t, err)
	require.False(t, result.Resumed)
	saved, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, "new-access", saved.GetOpenAIAccessToken())
	require.Equal(t, domain.StatusActive, saved.Status)
	require.Empty(t, saved.ErrorMessage)
	require.True(t, saved.QualityAutoPaused())
	require.Equal(t, "degraded", saved.Extra["account_quality_status"])
}

func TestAuthorizationGuardIntegration_ReauthorizationKeepsIndependentState(t *testing.T) {
	for _, tc := range []struct {
		name, message, source, token, wantStatus string
	}{
		{"manual pause", "Unauthorized (401): expired", domain.AccountAutoEnableSourceManual, "fresh", domain.StatusActive},
		{"SIWC pause", "Token revoked (401): revoked", domain.AccountPauseSourceSIWCUsageLimit, "fresh", domain.StatusActive},
		{"unrelated error", "Workspace deactivated (402): workspace 401", "", "fresh", domain.StatusError},
		{"refresh token changed", "Authentication failed (401): refresh_token missing", "", "old-access", domain.StatusActive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			reg, _ := f.createRegistration(t, &f.account.ID, "manual", "manual", "queued", "authorize")
			job := f.claimAuthorize(t, reg.ID)
			until := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
			require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
				SetStatus(domain.StatusError).SetErrorMessage(tc.message).SetSchedulable(false).
				SetExtra(map[string]any{domain.AccountAutoEnableSourceExtraKey: tc.source}).
				SetRateLimitResetAt(until).SetTempUnschedulableUntil(until).SetTempUnschedulableReason("upstream overload").
				Exec(f.ctx))
			result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
				Expected: f.account, Account: f.newCandidate(f.account, tc.token),
			})
			require.NoError(t, err)
			require.False(t, result.Resumed)
			saved, err := f.accounts.GetByID(f.ctx, f.account.ID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, saved.Status)
			if tc.wantStatus == domain.StatusError {
				require.Equal(t, tc.message, saved.ErrorMessage)
			} else {
				require.Empty(t, saved.ErrorMessage)
			}
			require.False(t, saved.Schedulable)
			require.Equal(t, tc.source, saved.Extra[domain.AccountAutoEnableSourceExtraKey])
			require.Equal(t, "upstream overload", saved.TempUnschedulableReason)
			require.Equal(t, until, saved.TempUnschedulableUntil.UTC())
			require.Equal(t, until, saved.RateLimitResetAt.UTC())
		})
	}
}

func TestAuthorizationGuardIntegration_ReplayedGrantKeepsRevocation(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "replay", "manual", "queued", "authorize")
	guard := authguard.NewService(f.store, nil, nil, nil, false)
	handled, err := guard.HandleAuthorizationFailure(f.ctx, f.account, "token_revoked")
	require.NoError(t, err)
	require.True(t, handled)
	job := f.claimAuthorize(t, reg.ID)
	_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: f.account, Account: f.account})
	require.ErrorIs(t, err, authguard.ErrSuperseded)
	paused, err := f.store.GetRegistration(f.ctx, reg.ID)
	require.NoError(t, err)
	require.Equal(t, "token_revoked", paused.LastReason)
	require.NotNil(t, paused.PauseVersion)

	result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
		Expected: f.account, Account: f.newCandidate(f.account, "fresh"),
	})
	require.NoError(t, err)
	require.True(t, result.Resumed)
}

func TestAuthorizationGuardIntegration_AccountPageReauthorization(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "reauthorized", "automatic", "action_required", "done")
	now := time.Now().UTC()
	require.NoError(t, f.store.RecordInspection(f.ctx, reg, now, now, "token_revoked"))

	// 重新开启调度、后台换令牌都不是新授权。
	credentials := map[string]any{"access_token": "rotated", "_token_version": now.Add(time.Second).UnixMilli()}
	require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).SetCredentials(credentials).Exec(f.ctx))
	_, err := f.store.ClaimInspection(f.ctx, now.Add(time.Minute), now.Add(time.Hour))
	require.ErrorIs(t, err, authguard.ErrNotFound)

	// 账号页完成新授权后，不需要再到守护面板手动清理旧结果。
	changed, err := f.account.StampOAuthGrant(credentials, now.Add(2*time.Second))
	require.NoError(t, err)
	require.True(t, changed)
	require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).SetCredentials(credentials).Exec(f.ctx))
	claimed, err := f.store.ClaimInspection(f.ctx, now.Add(time.Minute), now.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, reg.ID, claimed.ID)
}

func TestAuthorizationGuardIntegration_InspectionCanRetireDeletedAccount(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "deleted", "manual", "succeeded", "done")
	_, err := integrationDB.ExecContext(f.ctx, "UPDATE accounts SET deleted_at=NOW(), schedulable=false WHERE id=$1", f.account.ID)
	require.NoError(t, err)
	now := time.Now().UTC()
	claimed, err := f.store.ClaimInspection(f.ctx, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, reg.ID, claimed.ID)
	claimed.Revision++
	claimed.Enabled = false
	updated, err := f.store.UpdateRegistration(f.ctx, claimed, reg.Revision)
	require.NoError(t, err)
	require.False(t, updated.Enabled)
}

func TestAuthorizationGuardIntegration_RevocationAutomaticRecovery(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	before, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	reg, _ := f.createRegistration(t, &f.account.ID, "revoked", "import", "succeeded", "done")
	now := time.Now().UTC()
	failure := authguard.Job{
		ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: reg.AccountID, Kind: "automatic",
		Trigger: "token_revoked", Reason: "token_revoked", Status: "queued", Stage: "authorize",
		SecretVersion: reg.Revision, ConfigVersion: 1, Attempt: 1, NextRunAt: now, Deadline: now.Add(time.Hour),
	}
	handled, err := f.store.CaptureFailure(f.ctx, f.account, failure.Trigger, failure)
	require.NoError(t, err)
	require.True(t, handled)
	duplicate := failure
	duplicate.ID = uuid.NewString()
	handled, err = f.store.CaptureFailure(f.ctx, f.account, duplicate.Trigger, duplicate)
	require.NoError(t, err)
	require.True(t, handled)
	var active int
	require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
		SELECT COUNT(*) FROM external_authorization_jobs
		 WHERE registration_id=$1 AND status IN ('queued','running','retry_wait')
	`, reg.ID).Scan(&active))
	require.Equal(t, 1, active, "repeated revocation must reuse the active recovery")
	current, err := f.store.GetRegistration(f.ctx, reg.ID)
	require.NoError(t, err)
	require.True(t, current.Enabled)
	require.Equal(t, "token_revoked", current.LastReason)
	paused, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, domain.StatusError, paused.Status)
	require.False(t, paused.Schedulable)
	require.ErrorIs(t, f.store.RecordInspection(f.ctx, reg, now, now, "no_issue"), authguard.ErrConflict)
	_, err = f.store.ClaimInspection(f.ctx, now, now.Add(time.Hour))
	require.ErrorIs(t, err, authguard.ErrNotFound)

	// 旧版会把巡检失败写在已撤销的登记上。
	_, err = integrationDB.ExecContext(f.ctx, "UPDATE external_authorization_registrations SET last_reason='inspection_failed' WHERE id=$1", reg.ID)
	require.NoError(t, err)
	page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{Page: 1, PageSize: 1, AccountIDs: []int64{f.account.ID}})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "token_revoked", page.Items[0].LastReason)

	job := f.claimAuthorize(t, reg.ID)
	_, err = f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: f.account, Account: f.account})
	require.ErrorIs(t, err, authguard.ErrSuperseded, "revoked credentials cannot recover the account")
	result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: f.account, Account: f.newCandidate(f.account, "new-access")})
	require.NoError(t, err)
	require.True(t, result.Resumed)
	currentAccount, err := f.accounts.GetByID(f.ctx, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, domain.StatusActive, currentAccount.Status)
	require.True(t, currentAccount.Schedulable)
	require.Equal(t, "new-access", currentAccount.GetOpenAIAccessToken())
	require.Empty(t, currentAccount.ErrorMessage)
	require.Equal(t, f.account.Name, currentAccount.Name)
	require.Equal(t, f.account.ProxyID, currentAccount.ProxyID)
	require.Equal(t, f.account.Concurrency, currentAccount.Concurrency)
	require.Equal(t, before.Extra, currentAccount.Extra)
	job, err = f.store.GetJob(f.ctx, job.ID)
	require.NoError(t, err)
	job.Stage, job.Status = "done", "succeeded"
	require.NoError(t, f.store.SaveJob(f.ctx, job, "sync"))
	claimed, err := f.store.ClaimInspection(f.ctx, now.Add(time.Hour), now.Add(2*time.Hour))
	require.NoError(t, err)
	require.Equal(t, reg.ID, claimed.ID)
	require.Empty(t, claimed.LastReason)
}

func TestAuthorizationGuardIntegration_InspectionRetryDue(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "inspection", "manual", "succeeded", "done")
	now := time.Now().UTC().Truncate(time.Microsecond)
	next := now.Add(5 * time.Minute)
	require.NoError(t, f.store.RecordInspection(f.ctx, reg, now, next, "inspection_failed"))
	// 迟到的成功不能把较新的检查结果覆盖掉。
	require.ErrorIs(t, f.store.RecordInspection(f.ctx, reg, now, now, "no_issue"), authguard.ErrConflict)
	_, err := f.store.ClaimInspection(f.ctx, next.Add(-time.Second), next)
	require.ErrorIs(t, err, authguard.ErrNotFound)
	claimed, err := f.store.ClaimInspection(f.ctx, next, next.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, "inspection_failed", claimed.LastReason)
	require.Equal(t, 5*time.Minute, claimed.NextInspectionAt.Sub(*claimed.LastCheckedAt))
	require.NoError(t, f.store.RecordInspection(f.ctx, claimed, next, next.Add(15*time.Minute), "no_issue"))
}

func TestAuthorizationGuardIntegration_HistoryIndex(t *testing.T) {
	var definition string
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), `
		SELECT indexdef FROM pg_indexes
		 WHERE schemaname=current_schema()
		   AND indexname='external_authorization_jobs_registration_created_idx'
	`).Scan(&definition))
	require.Contains(t, definition, "(registration_id, created_at DESC, id DESC)")
}
