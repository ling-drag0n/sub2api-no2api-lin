//go:build unit

package tokenrefresh

import (
	"context"
	"errors"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	refresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type guardedRefreshBlocker struct {
	tokenRefreshRuntimeBlocker
	version    int
	prepared   int
	dispatched int
	until      time.Time
	reason     string
}

func (b *guardedRefreshBlocker) PrepareOpenAIRefreshBlock(account *domain.Account, until time.Time, reason string) func() {
	b.prepared++
	version := b.version
	return func() {
		b.dispatched++
		if version == b.version {
			b.until, b.reason = until, reason
			b.BlockAccountScheduling(account, until, reason)
		}
	}
}

type refreshRepoWithPostCommit struct {
	*testutil.TokenRefreshAccountRepo
	onCommit func()
}

func (r *refreshRepoWithPostCommit) SetOpenAIOAuthErrorIfCredentialsUnchanged(
	ctx context.Context, id int64, credentials map[string]any, proxyID *int64, message string,
) (bool, error) {
	applied, err := r.TokenRefreshAccountRepo.SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx, id, credentials, proxyID, message)
	if applied {
		r.onCommit()
	}
	return applied, err
}

func (r *refreshRepoWithPostCommit) SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(
	ctx context.Context, id int64, credentials map[string]any, proxyID *int64, until time.Time, reason string,
) (bool, error) {
	applied, err := r.TokenRefreshAccountRepo.SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, id, credentials, proxyID, until, reason)
	if applied {
		r.onCommit()
	}
	return applied, err
}

func TestOpenAIPermanentRefreshFailureAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		changedBefore, changedAfter bool
		dispatches, blocks          int
	}{
		{name: "current", dispatches: 1, blocks: 1},
		{name: "repaired before commit", changedBefore: true},
		{name: "repaired after commit", changedAfter: true, dispatches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &domain.Account{
				ID: 101, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: true, Credentials: map[string]any{"refresh_token": "fixture"},
			}
			repo := &testutil.TokenRefreshAccountRepo{SnapshotReads: true, ReauthorizeOnErrorCAS: tc.changedBefore}
			repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
			blocker := &guardedRefreshBlocker{}
			svc, _ := buildPathAService(repo, &mockTokenCacheForRefreshAPI{lockResult: true}, &tokenCacheInvalidatorStub{})
			svc.accountRepo = &refreshRepoWithPostCommit{repo, func() {
				if tc.changedAfter {
					account.Status = domain.StatusActive
					account.Credentials = map[string]any{"refresh_token": "replacement"}
					blocker.version++
				}
			}}
			svc.SetAccountRuntimeBlocker(blocker)
			refresher := &tokenRefresherStub{err: errors.New("invalid_grant: revoked")}
			err := svc.RefreshWithRetry(t.Context(), account, refresher, refresher, time.Hour)
			require.Error(t, err)
			require.Equal(t, 1, blocker.prepared)
			require.Equal(t, tc.dispatches, blocker.dispatched)
			require.Equal(t, tc.blocks, blocker.blockCalls)
			if tc.blocks > 0 {
				require.True(t, blocker.until.IsZero())
				require.Equal(t, "token_refresh_non_retryable", blocker.reason)
			}
		})
	}
}

type refreshCooldownDisabled struct{}

func (refreshCooldownDisabled) IsGlobalTempUnschedulableEnabled(context.Context) bool { return false }

type authorizationFailureHandler func(context.Context, *domain.Account, string) (bool, error)

func (f authorizationFailureHandler) HandleAuthorizationFailure(ctx context.Context, account *domain.Account, reason string) (bool, error) {
	return f(ctx, account, reason)
}

func TestOpenAIPermanentRefreshFailureHandsOffToGuard(t *testing.T) {
	account := &domain.Account{
		ID: 103, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Credentials: map[string]any{"refresh_token": "fixture"},
	}
	repo := &testutil.TokenRefreshAccountRepo{}
	repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
	svc := &TokenRefreshService{accountRepo: repo}
	wantReason := "refresh_failed"
	svc.SetOpenAIAuthorizationFailureSink(authorizationFailureHandler(func(_ context.Context, failed *domain.Account, reason string) (bool, error) {
		require.Same(t, account, failed)
		require.Equal(t, wantReason, reason)
		return true, nil
	}))

	require.NoError(t, svc.persistOpenAIRefreshFailure(t.Context(), account, time.Time{}, "fixture failure", errors.New("invalid_grant")))
	wantReason = "token_revoked"
	revoked := gatewayprotocol.OpenAIAuthenticatedError(502, "OPENAI_OAUTH_TOKEN_REFRESH_FAILED", "refresh", 401, nil, []byte(`{"error":"token_invalidated"}`))
	require.NoError(t, svc.persistOpenAIRefreshFailure(t.Context(), account, time.Time{}, "fixture failure", revoked))
	require.Zero(t, repo.ConditionalErrorCalls, "守护接管后不再重复写入普通刷新失败状态")
	require.Equal(t, domain.StatusActive, account.Status)

	svc.SetOpenAIAuthorizationFailureSink(nil)
	require.NoError(t, svc.persistOpenAIRefreshFailure(t.Context(), account, time.Time{}, "fixture failure", revoked))
	require.Equal(t, 1, repo.ConditionalErrorCalls)
	require.Equal(t, domain.StatusError, account.Status)
}

func TestOpenAITransientRefreshFailure(t *testing.T) {
	storageErr := errors.New("conditional cooldown unavailable")
	timeout := errors.New("temporary upstream timeout")
	for _, tc := range []struct {
		name                string
		reauthorized, moved bool
		paused, direct      bool
		storageFailure      bool
		missingPort         bool
		disabled, longer    bool
		clearAfterCommit    bool
	}{
		{name: "current cooldown"},
		{name: "preserve manual pause", paused: true},
		{name: "credentials replaced", reauthorized: true},
		{name: "proxy changed", moved: true},
		{name: "direct path credentials replaced", reauthorized: true, direct: true},
		{name: "conditional cooldown unavailable", storageFailure: true},
		{name: "missing conditional port", missingPort: true},
		{name: "global temporary pause disabled", disabled: true},
		{name: "longer cooldown already exists", longer: true},
		{name: "cleared before notification", clearAfterCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyID := int64(2)
			account := &domain.Account{
				ID: 102, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: !tc.paused, ProxyID: &proxyID,
				Credentials: map[string]any{"_token_version": int64(1), "refresh_token": "fixture"},
			}
			later := time.Now().Add(time.Hour)
			if tc.longer {
				account.TempUnschedulableUntil, account.TempUnschedulableReason = &later, "longer"
			}
			repo := &testutil.TokenRefreshAccountRepo{
				SnapshotReads: true, ReauthorizeOnTempCAS: tc.reauthorized, RepairProxyOnTempCAS: tc.moved,
			}
			repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
			if tc.storageFailure {
				repo.ConditionalTempErr = storageErr
			}
			blocker := &guardedRefreshBlocker{}
			invalidator := &tokenCacheInvalidatorStub{}
			svc, _ := buildPathAService(repo, &mockTokenCacheForRefreshAPI{lockResult: true}, invalidator)
			svc.SetAccountRuntimeBlocker(blocker)
			if tc.missingPort {
				svc.accountRepo = struct{ ports.AccountRepository }{repo}
			}
			if tc.direct {
				svc.SetRefreshAPI(nil)
			}
			if tc.disabled {
				svc.SetSettingService(refreshCooldownDisabled{})
			}
			if tc.clearAfterCommit {
				svc.accountRepo = &refreshRepoWithPostCommit{repo, func() {
					account.TempUnschedulableUntil, account.TempUnschedulableReason = nil, ""
					blocker.version++
				}}
			}
			refresher := &tokenRefresherStub{err: timeout}
			err := svc.RefreshWithRetry(t.Context(), account, refresher, refresher, time.Hour)
			require.Equal(t, domain.StatusActive, account.Status)
			require.Equal(t, !tc.paused, account.Schedulable)
			require.Zero(t, repo.SetErrorCalls)
			require.Zero(t, invalidator.calls)
			if !tc.disabled && !tc.missingPort {
				require.Equal(t, 1, repo.ConditionalTempCalls)
			}
			switch {
			case tc.missingPort:
				var configurationErr *refresh.ProviderConfigurationRefreshError
				require.ErrorAs(t, err, &configurationErr)
			case tc.storageFailure:
				var containmentErr *refresh.ProviderCycleContainmentRefreshError
				require.ErrorAs(t, err, &containmentErr)
				require.ErrorIs(t, err, storageErr)
			case tc.disabled:
				require.ErrorIs(t, err, timeout)
				require.Zero(t, repo.ConditionalTempCalls)
			case tc.reauthorized || tc.moved || tc.longer:
				require.ErrorIs(t, err, ErrRefreshSkipped)
			case tc.clearAfterCommit:
				require.ErrorIs(t, err, timeout)
				require.Equal(t, 1, blocker.dispatched)
				require.Zero(t, blocker.blockCalls)
				require.Nil(t, account.TempUnschedulableUntil)
				return
			default:
				require.ErrorIs(t, err, timeout)
				require.Equal(t, 1, repo.SetTempUnschedCalls)
				require.NotNil(t, account.TempUnschedulableUntil)
				require.Equal(t, *account.TempUnschedulableUntil, blocker.until)
				require.True(t, blocker.until.After(time.Now()))
				require.Equal(t, "token_refresh_retry_exhausted", blocker.reason)
				require.Equal(t, 1, blocker.blockCalls)
				return
			}
			require.Zero(t, repo.SetTempUnschedCalls)
			require.Zero(t, blocker.dispatched)
			require.Zero(t, blocker.blockCalls)
			if tc.longer {
				require.Equal(t, &later, account.TempUnschedulableUntil)
				require.Equal(t, "longer", account.TempUnschedulableReason)
			} else {
				require.Nil(t, account.TempUnschedulableUntil)
			}
		})
	}
}

func TestOpenAIPermanentRefreshFailure(t *testing.T) {
	storageErr := errors.New("conditional update unavailable")
	for _, tc := range []struct {
		name                string
		reauthorized, moved bool
		paused, direct      bool
		storageFailure      bool
		missingPort         bool
	}{
		{name: "current failure"},
		{name: "already paused", paused: true},
		{name: "credentials replaced", reauthorized: true},
		{name: "proxy changed", moved: true},
		{name: "direct path credentials replaced", reauthorized: true, direct: true},
		{name: "conditional write unavailable", storageFailure: true},
		{name: "missing conditional port", missingPort: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyID := int64(2)
			account := &domain.Account{
				ID: 101, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: !tc.paused, ProxyID: &proxyID,
				Credentials: map[string]any{"_token_version": int64(1), "refresh_token": "fixture"},
			}
			repo := &testutil.TokenRefreshAccountRepo{
				SnapshotReads: true, ReauthorizeOnErrorCAS: tc.reauthorized, RepairProxyOnErrorCAS: tc.moved,
			}
			repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
			if tc.storageFailure {
				repo.ConditionalErrorErr = storageErr
			}
			blocker := &tokenRefreshRuntimeBlocker{}
			invalidator := &tokenCacheInvalidatorStub{}
			svc, _ := buildPathAService(repo, &mockTokenCacheForRefreshAPI{lockResult: true}, invalidator)
			svc.SetAccountRuntimeBlocker(blocker)
			if tc.missingPort {
				svc.accountRepo = struct{ ports.AccountRepository }{repo}
			}
			if tc.direct {
				svc.SetRefreshAPI(nil)
			}
			refresher := &tokenRefresherStub{err: errors.New("invalid_grant: revoked")}
			err := svc.RefreshWithRetry(t.Context(), account, refresher, refresher, time.Hour)
			switch {
			case tc.missingPort:
				var configurationErr *refresh.ProviderConfigurationRefreshError
				require.ErrorAs(t, err, &configurationErr)
			case tc.storageFailure:
				var containmentErr *refresh.ProviderCycleContainmentRefreshError
				require.ErrorAs(t, err, &containmentErr)
				require.ErrorIs(t, err, storageErr)
			case tc.reauthorized || tc.moved:
				require.ErrorIs(t, err, ErrRefreshSkipped)
				require.Equal(t, 1, repo.ConditionalErrorCalls)
			default:
				var permanentErr *accountPermanentRefreshError
				require.ErrorAs(t, err, &permanentErr)
				require.True(t, permanentErr.persistentlyBlocked)
				require.Equal(t, 1, repo.ConditionalErrorCalls)
				require.Equal(t, domain.StatusError, account.Status)
				require.False(t, account.Schedulable)
				require.Equal(t, 1, blocker.blockCalls)
				require.Equal(t, 1, invalidator.calls)
				return
			}
			require.Zero(t, repo.SetErrorCalls)
			require.Zero(t, blocker.blockCalls)
			require.Zero(t, invalidator.calls)
			require.True(t, account.Schedulable)
			require.Equal(t, domain.StatusActive, account.Status)
		})
	}
}
