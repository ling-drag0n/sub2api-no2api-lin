package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	req "github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

type guardPrivacyRepository struct {
	ports.AccountRepository
	updates chan map[string]any
}

func (r *guardPrivacyRepository) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.updates <- updates
	return nil
}

type guardPrivacyTokenCache struct{ ports.OpenAITokenCache }

func (*guardPrivacyTokenCache) DeleteAccessToken(context.Context, string) error { return nil }

type guardPrivacySchedulerCache struct {
	ports.SchedulerCache
	err error
}

func (c *guardPrivacySchedulerCache) SetAccount(context.Context, *domain.Account) error { return c.err }

func TestNormalizeAuthorizationGuardPriorityDefaultsToOne(t *testing.T) {
	require.Equal(t, 1, normalizeAuthorizationGuardPriority(0))
	require.Equal(t, 7, normalizeAuthorizationGuardPriority(7))
	require.Equal(t, -1, normalizeAuthorizationGuardPriority(-1))
}

func TestAuthorizationGuardPreservesSIWCPauseWithoutReprobing(t *testing.T) {
	guard := &AuthorizationGuardAccounts{}
	account := &domain.Account{
		ID: 81, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountPauseSourceSIWCUsageLimit},
	}
	_, reason, _, err := guard.Inspect(t.Context(), account)
	require.NoError(t, err)
	require.Equal(t, domain.AccountPauseSourceSIWCUsageLimit, reason)
	account.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceManual
	_, reason, _, err = guard.Inspect(t.Context(), account)
	require.NoError(t, err)
	require.Equal(t, "manual_pause_preserved", reason)
}

func TestAuthorizationGuardAfterCommitInitializesPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		privacy    string
		cacheErr   error
		wantUpdate bool
	}{
		{name: "new import", wantUpdate: true},
		{name: "existing privacy is preserved", privacy: domain.PrivacyModeTrainingOff},
		{name: "failed initialization can retry", privacy: domain.PrivacyModeFailed, wantUpdate: true},
		{name: "cache compensation completes first", cacheErr: errors.New("cache unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &guardPrivacyRepository{updates: make(chan map[string]any, 1)}
			calls := make(chan struct{}, 1)
			owner := &adminServiceImpl{
				accountRepo: repo,
				privacyClientFactory: func(context.Context, string) (*req.Client, error) {
					calls <- struct{}{}
					return nil, errors.New("fixture transport unavailable")
				},
			}
			adapter := &AuthorizationGuardAccounts{
				admin: owner, tokenCache: &guardPrivacyTokenCache{},
				cache: &guardPrivacySchedulerCache{err: tc.cacheErr},
			}
			account := &domain.Account{
				ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Credentials: map[string]any{"access_token": "fixture-token"},
			}
			if tc.privacy != "" {
				account.Extra = map[string]any{"privacy_mode": tc.privacy}
			}
			err := adapter.AfterCommit(context.Background(), account)
			if tc.cacheErr != nil {
				require.EqualError(t, err, "cache_sync_pending")
			} else {
				require.NoError(t, err)
			}
			if tc.wantUpdate {
				select {
				case update := <-repo.updates:
					require.Equal(t, domain.PrivacyModeFailed, update["privacy_mode"])
					require.Len(t, calls, 1, "must use the existing privacy initializer")
				case <-time.After(time.Second):
					t.Fatal("committed OAuth account did not initialize privacy")
				}
			} else {
				select {
				case <-calls:
					t.Fatal("privacy initialization should have been skipped")
				case <-time.After(25 * time.Millisecond):
				}
			}
		})
	}
}
