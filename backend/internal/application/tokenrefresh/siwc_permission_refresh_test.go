//go:build unit

package tokenrefresh

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	refresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type siwcRefreshFailureExecutor struct {
	err                 error
	refreshDurablyCalls int
}

func (e *siwcRefreshFailureExecutor) CanRefresh(*domain.Account) bool { return true }

func (e *siwcRefreshFailureExecutor) NeedsRefresh(*domain.Account, time.Duration) bool { return true }

func (e *siwcRefreshFailureExecutor) Refresh(context.Context, *domain.Account) (map[string]any, error) {
	return nil, e.err
}

func (e *siwcRefreshFailureExecutor) CacheKey(account *domain.Account) string {
	return "test:siwc:" + account.Platform
}

func (e *siwcRefreshFailureExecutor) RefreshDurably(_ context.Context, account *domain.Account) (*domain.OAuthRefreshResult, error) {
	e.refreshDurablyCalls++
	return &domain.OAuthRefreshResult{Account: domain.SnapshotOAuthRefreshAccount(account)}, e.err
}

type siwcRefreshCooldownDisabled struct{}

func (siwcRefreshCooldownDisabled) IsGlobalTempUnschedulableEnabled(context.Context) bool {
	return false
}

type siwcAuthorizationFailureSink func(context.Context, *domain.Account, string) (bool, error)

func (f siwcAuthorizationFailureSink) HandleAuthorizationFailure(ctx context.Context, account *domain.Account, reason string) (bool, error) {
	return f(ctx, account, reason)
}

func newSIWCRefreshFailureFixture(refreshErr error) (*TokenRefreshService, *testutil.TokenRefreshAccountRepo, *siwcRefreshFailureExecutor, *domain.Account) {
	account := &domain.Account{
		ID:          901,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"auth_mode":     domain.OpenAIAuthModeSIWC,
			"access_token":  "old-access",
			"refresh_token": "old-refresh",
			"client_id":     "oaiapp_issued",
			"siwc_subject":  "subject",
			"siwc_host_id":  "urn:uuid:423e4567-e89b-42d3-a456-426614174000",
			"scope":         "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct",
			"email":         "siwc@example.com",
		},
	}
	repo := &testutil.TokenRefreshAccountRepo{SnapshotReads: true}
	repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
	executor := &siwcRefreshFailureExecutor{err: refreshErr}
	svc := &TokenRefreshService{
		accountRepo: repo,
		cfg:         &config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0},
	}
	svc.SetRefreshAPI(refresh.NewOAuthRefreshAPI(repo, nil))
	svc.SetSettingService(siwcRefreshCooldownDisabled{})
	return svc, repo, executor, account
}

func runSIWCRefreshFailure(t *testing.T, refreshErr error) (*TokenRefreshService, *testutil.TokenRefreshAccountRepo, *siwcRefreshFailureExecutor, *domain.Account, error) {
	t.Helper()
	svc, repo, executor, account := newSIWCRefreshFailureFixture(refreshErr)
	err := svc.RefreshWithRetry(t.Context(), account, executor, executor, time.Hour)
	return svc, repo, executor, account, err
}

func assertSIWCRefreshStateUntouched(t *testing.T, repo *testutil.TokenRefreshAccountRepo, account *domain.Account, sinkCalls int) {
	t.Helper()
	require.Equal(t, 0, sinkCalls)
	require.Equal(t, 0, repo.SetErrorCalls)
	require.Equal(t, 0, repo.ConditionalErrorCalls)
	require.Equal(t, 0, repo.SetTempUnschedCalls)
	require.Equal(t, 0, repo.ConditionalTempCalls)
	require.Equal(t, domain.StatusActive, account.Status)
	require.True(t, account.Schedulable)
}

func TestSIWCRefreshPermissionFailureContainsProviderCycle(t *testing.T) {
	permissionErr := infraerrors.New(http.StatusForbidden, "OPENAI_SIWC_PERMISSION_REQUIRED", "SIWC account requires permission review")
	svc, repo, executor, account := newSIWCRefreshFailureFixture(permissionErr)
	sinkCalls := 0
	svc.SetOpenAIAuthorizationFailureSink(siwcAuthorizationFailureSink(func(context.Context, *domain.Account, string) (bool, error) {
		sinkCalls++
		return true, nil
	}))

	err := svc.RefreshWithRetry(t.Context(), account, executor, executor, time.Hour)
	var containmentErr *refresh.ProviderCycleContainmentRefreshError
	require.ErrorAs(t, err, &containmentErr)
	require.ErrorIs(t, err, permissionErr)
	require.Equal(t, 1, executor.refreshDurablyCalls)
	assertSIWCRefreshStateUntouched(t, repo, account, sinkCalls)
}

func TestSIWCRefreshClientConfigurationFailuresContainProvider(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "journal client configuration reason",
			err:  infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_CLIENT_CONFIGURATION_REQUIRED", "SIWC client registration requires configuration review"),
		},
		{
			name: "legacy invalid client text",
			err:  errors.New("invalid_client"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, executor, account := newSIWCRefreshFailureFixture(tc.err)
			sinkCalls := 0
			svc.SetOpenAIAuthorizationFailureSink(siwcAuthorizationFailureSink(func(context.Context, *domain.Account, string) (bool, error) {
				sinkCalls++
				return true, nil
			}))

			err := svc.RefreshWithRetry(t.Context(), account, executor, executor, time.Hour)
			var configurationErr *refresh.ProviderConfigurationRefreshError
			require.ErrorAs(t, err, &configurationErr)
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, 1, executor.refreshDurablyCalls)
			assertSIWCRefreshStateUntouched(t, repo, account, sinkCalls)
		})
	}
}

func TestSIWCRefreshInvalidGrantHandsOffToAuthorizationGuard(t *testing.T) {
	grantErr := errors.New("invalid_grant: refresh token revoked")
	svc, repo, executor, account := newSIWCRefreshFailureFixture(grantErr)
	sinkCalls := 0
	svc.SetOpenAIAuthorizationFailureSink(siwcAuthorizationFailureSink(func(ctx context.Context, failed *domain.Account, reason string) (bool, error) {
		sinkCalls++
		require.Equal(t, account.ID, failed.ID)
		require.Equal(t, "refresh_failed", reason)
		return true, nil
	}))

	err := svc.RefreshWithRetry(t.Context(), account, executor, executor, time.Hour)
	var permanentErr *accountPermanentRefreshError
	require.ErrorAs(t, err, &permanentErr)
	require.ErrorIs(t, err, grantErr)
	require.Equal(t, 1, sinkCalls)
	require.Equal(t, 1, executor.refreshDurablyCalls)
	require.Zero(t, repo.SetErrorCalls)
	require.Zero(t, repo.ConditionalErrorCalls)
	require.Equal(t, domain.StatusActive, account.Status)
}

func TestSIWCRefreshUnknownOutcomeDoesNotHandoff(t *testing.T) {
	unknownErr := infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_REFRESH_OUTCOME_UNKNOWN", "SIWC refresh outcome is unknown")
	svc, repo, executor, account := newSIWCRefreshFailureFixture(unknownErr)
	sinkCalls := 0
	svc.SetOpenAIAuthorizationFailureSink(siwcAuthorizationFailureSink(func(context.Context, *domain.Account, string) (bool, error) {
		sinkCalls++
		return true, nil
	}))

	err := svc.RefreshWithRetry(t.Context(), account, executor, executor, time.Hour)
	require.ErrorIs(t, err, unknownErr)
	require.Equal(t, 1, executor.refreshDurablyCalls)
	assertSIWCRefreshStateUntouched(t, repo, account, sinkCalls)
}

var _ ports.OAuthRefreshExecutor = (*siwcRefreshFailureExecutor)(nil)
var _ ports.DurableOAuthRefreshExecutor = (*siwcRefreshFailureExecutor)(nil)
