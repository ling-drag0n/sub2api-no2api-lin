package tokenrefresh

import (
	"context"
	"errors"
	"testing"
	"time"

	refresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type durableGateExecutor struct {
	durableCalls int
	refreshErr   error
	result       *domain.OAuthRefreshResult
}

func (e *durableGateExecutor) CanRefresh(*domain.Account) bool                  { return true }
func (e *durableGateExecutor) NeedsRefresh(*domain.Account, time.Duration) bool { return true }
func (e *durableGateExecutor) Refresh(context.Context, *domain.Account) (map[string]any, error) {
	return nil, errors.New("ordinary refresh should not be called")
}
func (e *durableGateExecutor) CacheKey(*domain.Account) string { return "gate-test" }
func (e *durableGateExecutor) RefreshDurably(context.Context, *domain.Account) (*domain.OAuthRefreshResult, error) {
	e.durableCalls++
	if e.refreshErr != nil {
		return nil, e.refreshErr
	}
	return e.result, nil
}

func TestRateLimitedOAuthRefreshExecutorRefreshDurablyDelegatesAndReleases(t *testing.T) {
	underlying := &durableGateExecutor{result: &domain.OAuthRefreshResult{Refreshed: true}}
	released := 0
	e := &rateLimitedOAuthRefreshExecutor{
		OAuthRefreshExecutor: underlying,
		acquireRate:          func(context.Context) (func(), error) { return func() { released++ }, nil },
	}
	result, err := e.RefreshDurably(context.Background(), &domain.Account{ID: 1})
	require.NoError(t, err)
	require.Same(t, underlying.result, result)
	require.Equal(t, 1, underlying.durableCalls)
	require.Equal(t, 1, released)
}

func TestRateLimitedOAuthRefreshExecutorRefreshDurablyRateRejectsWithoutDelegate(t *testing.T) {
	underlying := &durableGateExecutor{}
	want := errors.New("rate denied")
	e := &rateLimitedOAuthRefreshExecutor{
		OAuthRefreshExecutor: underlying,
		acquireRate:          func(context.Context) (func(), error) { return nil, want },
	}
	result, err := e.RefreshDurably(context.Background(), &domain.Account{ID: 1})
	require.Nil(t, result)
	require.ErrorIs(t, err, want)
	require.Zero(t, underlying.durableCalls)
}

func TestRateLimitedOAuthRefreshExecutorRefreshDurablyReleasesOnDelegateFailure(t *testing.T) {
	want := errors.New("durable failed")
	underlying := &durableGateExecutor{refreshErr: want}
	released := 0
	e := &rateLimitedOAuthRefreshExecutor{
		OAuthRefreshExecutor: underlying,
		acquireRate:          func(context.Context) (func(), error) { return func() { released++ }, nil },
	}
	result, err := e.RefreshDurably(context.Background(), &domain.Account{ID: 1})
	require.Nil(t, result)
	require.ErrorIs(t, err, want)
	require.Equal(t, 1, released)
}

func TestRateLimitedOAuthRefreshExecutorRefreshDurablyRejectsNonDurable(t *testing.T) {
	e := &rateLimitedOAuthRefreshExecutor{OAuthRefreshExecutor: &ordinaryGateExecutor{}}
	result, err := e.RefreshDurably(context.Background(), &domain.Account{ID: 1})
	require.Nil(t, result)
	var typed *refresh.ProviderConfigurationRefreshError
	require.ErrorAs(t, err, &typed)
}

type ordinaryGateExecutor struct{}

func (*ordinaryGateExecutor) CanRefresh(*domain.Account) bool                  { return true }
func (*ordinaryGateExecutor) NeedsRefresh(*domain.Account, time.Duration) bool { return true }
func (*ordinaryGateExecutor) Refresh(context.Context, *domain.Account) (map[string]any, error) {
	return nil, nil
}
func (*ordinaryGateExecutor) CacheKey(*domain.Account) string { return "ordinary" }
