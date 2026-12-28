package authguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type inspectionSnapshotAccounts struct {
	*fakeAccounts
	observed   *domain.Account
	cancel     context.CancelFunc
	retryAfter time.Duration
}

func (a *inspectionSnapshotAccounts) Inspect(context.Context, *domain.Account) (*domain.Account, string, time.Duration, error) {
	if a.retryAfter > 0 {
		return a.observed, "verification_unavailable", a.retryAfter, errors.New("rate limited")
	}
	if a.cancel != nil {
		a.cancel()
		return cloneAccount(a.observed), "", 0, context.Canceled
	}
	return cloneAccount(a.observed), "refresh_failed", 0, nil
}

type inspectionSnapshotStore struct {
	*fakeStore
	captured *domain.Account
}

func (s *inspectionSnapshotStore) CaptureFailure(
	ctx context.Context,
	account *domain.Account,
	reason string,
	job Job,
) (bool, error) {
	s.captured = cloneAccount(account)
	return s.fakeStore.CaptureFailure(ctx, account, reason, job)
}

func TestInspectNowHandsOffTheObservedCredentialSnapshot(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	registration, _ := importExisting(t, service, accounts, validImportRequest())

	require.NotNil(t, registration.AccountID)
	observed := cloneAccount(accounts.accounts[*registration.AccountID])
	observed.Credentials["access_token"] = "refreshed-access"
	service.accounts = &inspectionSnapshotAccounts{
		fakeAccounts: accounts,
		observed:     observed,
	}
	captureStore := &inspectionSnapshotStore{fakeStore: store}
	service.store = captureStore

	require.NoError(t, service.InspectNow(context.Background(), registration.ID))
	require.NotNil(t, captureStore.captured)
	require.Equal(t, "refreshed-access", captureStore.captured.GetOpenAIAccessToken())
}

type inspectionOutcomeStore struct {
	*fakeStore
	registration     Registration
	captureErr       error
	recordedReason   string
	nextDelay        time.Duration
	recordContextErr error
}

func (s *inspectionOutcomeStore) ClaimInspection(context.Context, time.Time, time.Time) (Registration, error) {
	return s.registration, nil
}

func (s *inspectionOutcomeStore) CaptureFailure(ctx context.Context, account *domain.Account, reason string, job Job) (bool, error) {
	if s.captureErr != nil {
		return false, s.captureErr
	}
	return s.fakeStore.CaptureFailure(ctx, account, reason, job)
}

func (s *inspectionOutcomeStore) RecordInspection(ctx context.Context, _ Registration, checked, next time.Time, reason string) error {
	s.nextDelay = next.Sub(checked)
	s.recordedReason, s.recordContextErr = reason, ctx.Err()
	return ctx.Err()
}

func TestPeriodicInspectionRecordsHandoffFailures(t *testing.T) {
	for _, test := range []struct {
		name          string
		inspectReason string
		inspectErr    error
		captureErr    error
		wantReason    string
	}{
		{name: "healthy", inspectReason: "no_issue", wantReason: "no_issue"},
		{name: "skipped manual pause preserves last result", inspectReason: "manual_pause_preserved"},
		{name: "stale SIWC result", inspectErr: domain.ErrAccountPauseSuperseded},
		{name: "handoff owns the result", inspectReason: "refresh_failed"},
		{name: "probe unavailable", inspectErr: errors.New("probe unavailable"), wantReason: "inspection_failed"},
		{name: "handoff unavailable", inspectReason: "refresh_failed", captureErr: errors.New("storage unavailable"), wantReason: "inspection_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, store, _, accounts, _ := newTestService(t)
			reg, _ := importExisting(t, service, accounts, validImportRequest())
			accounts.inspectReason, accounts.inspectErr = test.inspectReason, test.inspectErr
			outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg, captureErr: test.captureErr}
			service.store = outcome

			service.inspectOne(context.Background(), store.settings)

			require.Equal(t, test.wantReason, outcome.recordedReason)
			if test.inspectReason == "refresh_failed" && test.captureErr == nil {
				require.Equal(t, 1, store.captureCalls)
			}
			require.NoError(t, outcome.recordContextErr)
			if test.captureErr != nil {
				require.Len(t, store.jobs, 1, "failed handoff must not be reported as a queued recovery")
			}
		})
	}
}

func TestInspectionRespectsRetryAfter(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	reg, _ := importExisting(t, service, accounts, validImportRequest())
	outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg}
	service.store = outcome
	service.accounts = &inspectionSnapshotAccounts{fakeAccounts: accounts, retryAfter: 75 * time.Minute}
	service.inspectOne(t.Context(), store.settings)
	require.Equal(t, 75*time.Minute, outcome.nextDelay)
	require.Zero(t, store.captureCalls)
}

func TestInspectionBackoffAndRecovery(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	reg, _ := importExisting(t, service, accounts, validImportRequest())
	outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg}
	service.store = outcome
	accounts.inspectErr = errors.New("unavailable")
	for _, delay := range []time.Duration{1, 5, 15, 30, 60, 60} {
		service.inspectOne(t.Context(), store.settings)
		require.Equal(t, delay*time.Minute, outcome.nextDelay)
		last := time.Now().UTC()
		outcome.registration.LastCheckedAt = &last
		outcome.registration.NextInspectionAt = last.Add(outcome.nextDelay)
		outcome.registration.LastReason = outcome.recordedReason
	}
	accounts.inspectErr, accounts.inspectReason = nil, "no_issue"
	service.inspectOne(t.Context(), store.settings)
	require.Equal(t, time.Duration(store.settings.IntervalMinutes)*time.Minute, outcome.nextDelay)
	require.Zero(t, store.captureCalls)
}

func TestPeriodicInspectionRecordsFailureAfterProbeContextEnds(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	reg, _ := importExisting(t, service, accounts, validImportRequest())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.accounts = &inspectionSnapshotAccounts{
		fakeAccounts: accounts,
		observed:     accounts.accounts[*reg.AccountID],
		cancel:       cancel,
	}
	outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg}
	service.store = outcome

	service.inspectOne(ctx, store.settings)

	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Equal(t, "inspection_failed", outcome.recordedReason)
	require.NoError(t, outcome.recordContextErr, "recording must retain a bounded chance to schedule the retry")
}

func TestInspectNowRecordsHandoffFailure(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	reg, _ := importExisting(t, service, accounts, validImportRequest())
	accounts.inspectReason = "refresh_failed"
	handoffErr := errors.New("storage unavailable")
	outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg, captureErr: handoffErr}
	service.store = outcome

	require.ErrorIs(t, service.InspectNow(context.Background(), reg.ID), handoffErr)
	require.Equal(t, "inspection_failed", outcome.recordedReason)
}

func TestPeriodicInspectionDisablesMissingAccountWithoutWarningError(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	reg, _ := importExisting(t, service, accounts, validImportRequest())
	require.NotNil(t, reg.AccountID)

	accounts.mu.Lock()
	delete(accounts.accounts, *reg.AccountID)
	accounts.mu.Unlock()

	outcome := &inspectionOutcomeStore{fakeStore: store, registration: reg}
	service.store = outcome

	service.inspectOne(context.Background(), store.settings)

	require.Equal(t, "unsupported_account", outcome.recordedReason)
	updated, err := store.GetRegistration(context.Background(), reg.ID)
	require.NoError(t, err)
	require.False(t, updated.Enabled)
	require.Equal(t, reg.Revision+1, updated.Revision)
}
