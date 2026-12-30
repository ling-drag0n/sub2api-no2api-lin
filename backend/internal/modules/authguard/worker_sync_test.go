package authguard

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSynchronizeDeletedAccountTerminalizesCommittedSync(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	configureSuccessfulExternal(authorizer, registration.Email)
	accounts.afterErr = errors.New("cache unavailable")
	require.NoError(t, service.runNext(t.Context()))
	current, err := store.GetJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "sync", current.Stage)
	require.Equal(t, "cache_sync_pending", current.Reason)

	accounts.mu.Lock()
	delete(accounts.accounts, *current.AccountID)
	accounts.mu.Unlock()
	accounts.afterErr = nil
	due(store, job.ID)
	require.NoError(t, service.runNext(t.Context()))

	current, err = store.GetJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "done", current.Stage)
	require.Equal(t, "superseded", current.Status)
	require.Equal(t, "unsupported_account", current.Reason)
	require.ErrorIs(t, service.runNext(t.Context()), ErrNotFound)
	require.Equal(t, 1, store.completeCalls)
}

func TestSynchronizeMissingAccountIDFinishesWithoutLogin(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	job.Stage, job.Status, job.AccountID = "sync", "running", nil
	store.jobs[job.ID] = job
	require.NoError(t, service.runNext(t.Context()))
	saved, err := store.GetJob(t.Context(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "done", saved.Stage)
	require.Equal(t, "action_required", saved.Status)
	require.Equal(t, "storage_unavailable", saved.Reason)
	require.Empty(t, authorizer.authorizeCalls)
}

func TestReconcileCommitFailureDoesNotUseAnotherWorkersLease(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	job.LeaseToken = "old"
	current := job
	current.Stage, current.Status, current.LeaseToken = "sync", "running", "new"
	store.jobs[job.ID] = current

	err := service.reconcileCommitFailure(t.Context(), job, errors.New("commit outcome unknown"))
	require.ErrorIs(t, err, ErrLeaseLost)
	require.Zero(t, accounts.afterCalls)
	require.Equal(t, "new", store.jobs[job.ID].LeaseToken)
}
