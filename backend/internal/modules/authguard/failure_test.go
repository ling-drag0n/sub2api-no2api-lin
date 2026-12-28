package authguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRevocationAlwaysCapturesTerminalPause(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		stableKey bool
	}{
		{name: "revoked with automatic recovery enabled", enabled: true, stableKey: true},
		{name: "disabled", enabled: false, stableKey: true},
		{name: "unstable key", enabled: true, stableKey: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			_, _ = importExisting(t, service, accounts, validImportRequest())
			store.settings.Enabled = tc.enabled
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
			require.Equal(t, "action_required", captured.Status)
			require.Equal(t, "done", captured.Stage)
			require.Equal(t, "token_revoked", captured.Reason)
		})
	}
}

func TestTerminalFailureSupersedesQueuedRecovery(t *testing.T) {
	for _, tc := range []struct{ trigger, lastReason, want string }{
		{"token_revoked", "", "token_revoked"},
		{"refresh_failed", "token_revoked", "token_revoked"},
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
