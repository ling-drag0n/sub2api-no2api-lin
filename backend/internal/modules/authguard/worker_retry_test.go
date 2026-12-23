package authguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 明确可重试的授权失败应在退避后再次授权，并可完成任务。
func TestWorkerRetriesExplicitRetryableFailureUntilSuccess(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeErr = &ExternalError{Reason: "authorization_failed", Retryable: true}

	require.NoError(t, service.runNext(context.Background()))
	waiting, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "retry_wait", waiting.Status)
	require.Equal(t, 2, waiting.Attempt)
	require.Len(t, authorizer.authorizeCalls, 1)

	// 退避未到期时，任务不能被重新领取。
	require.ErrorIs(t, service.runNext(context.Background()), ErrNotFound)
	require.Len(t, authorizer.authorizeCalls, 1)

	due(store, job.ID)
	configureSuccessfulExternal(authorizer, "user@example.com")
	authorizer.authorizeErr = nil
	require.NoError(t, service.runNext(context.Background()))
	completed, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", completed.Status)
	require.Len(t, authorizer.authorizeCalls, 2)
}

// 达到最大次数后停止自动授权，不再创建下一次重试。
func TestWorkerStopsRetryableFailureAtMaxAttempts(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeErr = &ExternalError{Reason: "authorization_failed", Retryable: true}

	for range 2 {
		require.NoError(t, service.runNext(context.Background()))
		due(store, job.ID)
	}
	require.NoError(t, service.runNext(context.Background()))
	final, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", final.Status)
	require.Equal(t, "authorization_failed", final.Reason)
	require.Equal(t, 3, final.Attempt)
	require.Len(t, authorizer.authorizeCalls, 3)
}

func TestWorkerDoesNotRetryWhenMaxAttemptsIsOne(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	store.settings.MaxAttempts = 1
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeErr = &ExternalError{Reason: "authorization_failed", Retryable: true}

	require.NoError(t, service.runNext(context.Background()))
	final, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", final.Status)
	require.Equal(t, 1, final.Attempt)
	require.Len(t, authorizer.authorizeCalls, 1)
}

func TestWorkerCancelRetryWaitDoesNotReauthorize(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeErr = &ExternalError{Reason: "authorization_failed", Retryable: true}
	require.NoError(t, service.runNext(context.Background()))

	cancelled, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	due(store, job.ID)
	require.ErrorIs(t, service.runNext(context.Background()), ErrNotFound)
	require.Len(t, authorizer.authorizeCalls, 1)
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, registration.ID, current.RegistrationID)
	require.Equal(t, "cancelled", current.Status)
}
