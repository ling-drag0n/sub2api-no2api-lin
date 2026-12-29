package authguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTokenRevocationRecoversWhenEnabled(t *testing.T) {
	for _, tc := range []struct {
		name                string
		enabled             bool
		stableKey           bool
		autoRecover         bool
		registrationRecover bool
		wantQueued          bool
	}{
		{name: "automatic recovery enabled", enabled: true, stableKey: true, autoRecover: true, registrationRecover: true, wantQueued: true},
		{name: "disabled", stableKey: true, autoRecover: true, registrationRecover: true},
		{name: "unstable key", enabled: true, autoRecover: true, registrationRecover: true},
		{name: "global recovery disabled", enabled: true, stableKey: true, registrationRecover: true},
		{name: "registration recovery disabled", enabled: true, stableKey: true, autoRecover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			reg, initial := importExisting(t, service, accounts, validImportRequest())
			initial.Status, initial.Stage = "succeeded", "done"
			store.jobs[initial.ID] = initial
			reg.AutoRecover = tc.registrationRecover
			store.registrations[reg.ID] = reg
			store.settings.Enabled = tc.enabled
			store.settings.AutoRecover = tc.autoRecover
			service.stableKey = tc.stableKey
			handled, err := service.HandleAuthorizationFailure(
				context.Background(), accounts.accounts[42], "token_revoked",
			)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, 1, store.captureCalls)
			require.Empty(t, authorizer.authorizeCalls)
			var captured Job
			for _, job := range store.jobs {
				if job.Kind == "automatic" {
					captured = job
				}
			}
			require.NotEmpty(t, captured.ID)
			require.Equal(t, "token_revoked", captured.Trigger)
			if tc.wantQueued {
				require.Equal(t, "queued", captured.Status)
				require.Equal(t, "authorize", captured.Stage)
				require.NotEmpty(t, captured.BaselineCiphertext)
				// 自动任务必须用旧凭据基线完成全新授权，而非只改变展示状态。
				reg.LastReason = "token_revoked"
				store.registrations[reg.ID] = reg
				configureSuccessfulExternal(authorizer, reg.Email)
				require.NoError(t, service.runNext(t.Context()))
				current, err := store.GetJob(t.Context(), captured.ID)
				require.NoError(t, err)
				require.Equal(t, "succeeded", current.Status)
				require.Len(t, authorizer.authorizeCalls, 1)
				require.Equal(t, 1, store.completeCalls)
				return
			}
			require.Equal(t, "action_required", captured.Status)
			require.Equal(t, "done", captured.Stage)
			require.Equal(t, "token_revoked", captured.Reason)
			require.Empty(t, captured.BaselineCiphertext)
		})
	}
}

func TestTerminalFailureSupersedesQueuedRecovery(t *testing.T) {
	for _, tc := range []struct{ trigger, lastReason, want string }{
		{"account_disabled", "", "account_disabled"},
		{"workspace_deactivated", "", "workspace_deactivated"},
		{"refresh_failed", "workspace_deactivated", "workspace_deactivated"},
		{"refresh_failed", "account_disabled", "account_disabled"},
	} {
		t.Run(tc.trigger+"/"+tc.lastReason, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			reg, job := importExisting(t, service, accounts, validImportRequest())
			job.Kind, job.Trigger = "automatic", tc.trigger
			store.jobs[job.ID] = job
			reg.LastReason = tc.lastReason
			store.registrations[reg.ID] = reg
			require.NoError(t, service.runNext(t.Context()))
			require.Empty(t, authorizer.authorizeCalls)
			current, err := store.GetJob(t.Context(), job.ID)
			require.NoError(t, err)
			require.Equal(t, "action_required", current.Status)
			require.Equal(t, tc.want, current.Reason)
		})
	}
}

func TestRevocationDoesNotBlockQueuedRefreshRecovery(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	reg, job := importExisting(t, service, accounts, validImportRequest())
	job.Kind, job.Trigger = "automatic", "refresh_failed"
	store.jobs[job.ID] = job
	reg.LastReason = "token_revoked"
	store.registrations[reg.ID] = reg
	configureSuccessfulExternal(authorizer, reg.Email)

	require.NoError(t, service.runNext(t.Context()))
	current, err := store.GetJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", current.Status)
	require.Len(t, authorizer.authorizeCalls, 1)
	require.Equal(t, 1, store.completeCalls)
}

func TestAutomaticFailureStopsWhenAutoRecoverOffButManualJobCanRun(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	store.settings.AutoRecover = false
	registration, job := importExisting(t, service, accounts, validImportRequest())
	store.mu.Lock()
	initial := store.jobs[job.ID]
	initial.Status, initial.Stage = "succeeded", "done"
	store.jobs[job.ID] = initial
	store.mu.Unlock()
	handled, err := service.HandleAuthorizationFailure(context.Background(), accounts.accounts[42], "token_revoked")
	require.NoError(t, err)
	require.True(t, handled)
	require.Equal(t, 1, store.captureCalls)
	var captured Job
	for _, candidate := range store.jobs {
		if candidate.RegistrationID == registration.ID && candidate.Kind == "automatic" {
			captured = candidate
		}
	}
	require.Equal(t, "action_required", captured.Status)
	require.Equal(t, "done", captured.Stage)
	require.Empty(t, captured.BaselineCiphertext)

	configureSuccessfulExternal(authorizer, registration.Email)
	manual, err := service.Retry(context.Background(), registration.ID)
	require.NoError(t, err)
	require.Equal(t, "manual", manual.Kind)
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), manual.ID)
	require.Equal(t, "succeeded", current.Status)
}
