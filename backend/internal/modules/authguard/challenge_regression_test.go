package authguard

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func configureChallenge(authorizer *fakeAuthorizer, reason, id string, expiresAt time.Time) {
	authorizer.authorizeErr = &ExternalError{
		Reason:    reason,
		Challenge: &ExternalChallenge{ID: id, ExpiresAt: expiresAt},
	}
}

func runChallenge(t *testing.T, service *Service, store *fakeStore, authorizer *fakeAuthorizer, accounts *fakeAccounts) (Registration, Job) {
	t.Helper()
	registration, job := importExisting(t, service, accounts, validImportRequest())
	configureChallenge(authorizer, "email_otp_required", "challenge-123", time.Now().Add(10*time.Minute))
	require.NoError(t, service.runNext(context.Background()))
	saved, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	return registration, saved
}

func TestChallengeKeepsSpecificEmailReasonAndHidesHandle(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := runChallenge(t, service, store, authorizer, accounts)

	require.Equal(t, "action_required", job.Status)
	require.Equal(t, "email_otp_required", job.Reason)
	require.True(t, job.CanCancel)
	require.NotEmpty(t, job.ChallengeCiphertext)
	require.Empty(t, job.BaselineCiphertext)
	require.Empty(t, job.LeaseToken)
	raw, err := json.Marshal(job)
	require.NoError(t, err)
	require.NotContains(t, string(raw), job.ChallengeCiphertext)
	require.NotContains(t, string(raw), "challenge-123")
	var session challengeSession
	require.NoError(t, service.open("challenge:"+job.ID, job.ChallengeCiphertext, &session))
	require.Equal(t, "challenge-123", session.Challenge.ID)
}

func TestCancelChallengeUsesOriginalEndpointKeyAndIDAfterSettingsChange(t *testing.T) {
	service, store, authorizer, accounts, cipher := newTestService(t)
	_, job := runChallenge(t, service, store, authorizer, accounts)
	original := store.settings
	newKey, err := cipher.Encrypt("new-key")
	require.NoError(t, err)
	store.mu.Lock()
	store.settings.EndpointURL = "https://new-auth.example.test/relogin"
	store.settings.KeyCiphertext = newKey
	store.settings.TrustVersion++
	store.mu.Unlock()

	_, err = service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	authorizer.mu.Lock()
	require.Len(t, authorizer.cancelCalls, 1)
	call := authorizer.cancelCalls[0]
	authorizer.mu.Unlock()
	require.Equal(t, original.EndpointURL, call.Settings.EndpointURL)
	require.Equal(t, "service-key", call.Key)
	require.Equal(t, "challenge-123", call.ID)
	cleared, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Empty(t, cleared.ChallengeCiphertext)
	require.Equal(t, "cancelled", cleared.Reason)
}

func TestFailedExternalCancelStaysRetryableWithoutRelogin(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := runChallenge(t, service, store, authorizer, accounts)
	authorizer.cancelErr = errors.New("remote cancel unavailable")

	first, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", first.Status)
	require.Equal(t, "external_cancel_pending", first.Reason)
	require.True(t, first.CanCancel)
	authorizer.mu.Lock()
	require.Len(t, authorizer.authorizeCalls, 1)
	require.Len(t, authorizer.cancelCalls, 1)
	authorizer.mu.Unlock()

	authorizer.cancelErr = nil
	second, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", second.Status)
	require.Equal(t, "cancelled", second.Reason)
	require.False(t, second.CanCancel)
	require.Empty(t, second.ChallengeCiphertext)
	authorizer.mu.Lock()
	require.Len(t, authorizer.authorizeCalls, 1)
	require.Len(t, authorizer.cancelCalls, 2)
	authorizer.mu.Unlock()
}

func TestCrossServiceCancelEndsAuthorizationContext(t *testing.T) {
	serviceA, store, authorizer, accounts, _ := newTestService(t)
	serviceB := NewService(store, authorizer, accounts, serviceA.secrets, true)
	_, job := importExisting(t, serviceA, accounts, validImportRequest())
	entered := make(chan struct{})
	ended := make(chan struct{})
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		authorizer.mu.Lock()
		ctx := authorizer.authorizeCtx
		authorizer.mu.Unlock()
		close(entered)
		<-ctx.Done()
		close(ended)
		return ExternalResult{}, ctx.Err()
	}

	done := make(chan error, 1)
	go func() { done <- serviceA.runNext(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("authorization did not start")
	}
	_, err := serviceB.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("cross-service cancellation did not end the HTTP context")
	}
	require.NoError(t, <-done)
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", current.Status)
}

func TestLateChallengeAfterCancelIsImmediatelyCleaned(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	entered := make(chan struct{})
	release := make(chan struct{})
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		close(entered)
		<-release
		return ExternalResult{}, &ExternalError{
			Reason:    "email_otp_required",
			Challenge: &ExternalChallenge{ID: "late-challenge", ExpiresAt: time.Now().Add(10 * time.Minute)},
		}
	}
	done := make(chan error, 1)
	go func() { done <- service.runNext(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("authorization did not start")
	}
	_, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	close(release)
	require.NoError(t, <-done)
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", current.Status)
	require.Equal(t, "cancelled", current.Reason)
	require.Empty(t, current.ChallengeCiphertext)
	authorizer.mu.Lock()
	require.Len(t, authorizer.cancelCalls, 1)
	require.Equal(t, "late-challenge", authorizer.cancelCalls[0].ID)
	authorizer.mu.Unlock()
}

func TestExpiredChallengeCancelClearsHandleWithoutRemoteCall(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	configureChallenge(authorizer, "email_otp_required", "expired-challenge", time.Now().Add(-time.Minute))
	require.NoError(t, service.runNext(context.Background()))
	_, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", current.Reason)
	require.Empty(t, current.ChallengeCiphertext)
	authorizer.mu.Lock()
	require.Empty(t, authorizer.cancelCalls)
	authorizer.mu.Unlock()
}

func TestSyncCannotBeCancelledAndHasNoExternalSideEffect(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	store.mu.Lock()
	syncJob := store.jobs[job.ID]
	syncJob.Status, syncJob.Stage, syncJob.Reason = "running", "sync", "cache_sync_pending"
	syncJob.AccountID = ptrInt64(42)
	store.jobs[job.ID] = syncJob
	store.mu.Unlock()

	result, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "running", result.Status)
	require.Equal(t, "sync", result.Stage)
	require.Equal(t, "cache_sync_pending", result.Reason)
	require.False(t, result.CanCancel)
	authorizer.mu.Lock()
	require.Empty(t, authorizer.cancelCalls)
	require.Empty(t, authorizer.authorizeCalls)
	authorizer.mu.Unlock()
}

func TestRetryReusesPendingChallengeJob(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := runChallenge(t, service, store, authorizer, accounts)

	retried, err := service.Retry(context.Background(), registration.ID)
	require.NoError(t, err)
	require.Equal(t, job.ID, retried.ID)
	require.Len(t, store.jobs, 1)
	authorizer.mu.Lock()
	require.Len(t, authorizer.authorizeCalls, 1)
	authorizer.mu.Unlock()
}

func TestFakeStoreClearChallengeCASPreservesSupersededReason(t *testing.T) {
	store := newFakeStore(DefaultSettings())
	store.jobs["superseded-job"] = Job{
		ID: "superseded-job", Status: "superseded", Stage: "done",
		Reason: "settings_changed", ChallengeCiphertext: "late-handle",
	}
	cleared, err := store.ClearChallenge(context.Background(), "superseded-job", "late-handle")
	require.NoError(t, err)
	require.Empty(t, cleared.ChallengeCiphertext)
	require.Equal(t, "settings_changed", cleared.Reason)
	_, err = store.ClearChallenge(context.Background(), "superseded-job", "wrong-handle")
	require.ErrorIs(t, err, ErrConflict)
}

func TestSupersededLateChallengeCancelFailureStaysVisible(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.cancelErr = &ExternalError{Reason: "service_unavailable"}
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		store.mu.Lock()
		current := store.jobs[job.ID]
		current.Status, current.Stage, current.Reason = "superseded", "done", "settings_changed"
		current.LeaseToken = ""
		store.jobs[job.ID] = current
		store.mu.Unlock()
		return ExternalResult{}, &ExternalError{
			Reason:    "email_otp_required",
			Challenge: &ExternalChallenge{ID: "superseded-late", ExpiresAt: time.Now().Add(10 * time.Minute)},
		}
	}
	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", current.Status)
	require.Equal(t, "external_cancel_pending", current.Reason)
	require.True(t, current.CanCancel)
	require.NotEmpty(t, current.ChallengeCiphertext)
}
