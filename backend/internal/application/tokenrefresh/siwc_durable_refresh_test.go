package tokenrefresh

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type durableFallbackExecutor struct {
	refreshCalls        int
	refreshDurablyCalls int
	result              *domain.OAuthRefreshResult
}

func (e *durableFallbackExecutor) CanRefresh(*domain.Account) bool { return true }

func (e *durableFallbackExecutor) NeedsRefresh(*domain.Account, time.Duration) bool { return true }

func (e *durableFallbackExecutor) CacheKey(*domain.Account) string { return "siwc:fallback" }

func (e *durableFallbackExecutor) Refresh(context.Context, *domain.Account) (map[string]any, error) {
	e.refreshCalls++
	return map[string]any{"access_token": "wrong-generic-path"}, nil
}

func (e *durableFallbackExecutor) RefreshDurably(context.Context, *domain.Account) (*domain.OAuthRefreshResult, error) {
	e.refreshDurablyCalls++
	return e.result, nil
}

func TestRefreshWithRetryFallbackUsesDurableSIWCResultWithoutGenericSave(t *testing.T) {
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
		},
	}
	durable := domain.SnapshotOAuthRefreshAccount(account)
	durable.Credentials["access_token"] = "new-access"
	durable.Credentials["refresh_token"] = "new-refresh"
	executor := &durableFallbackExecutor{
		result: &domain.OAuthRefreshResult{Refreshed: true, Account: durable},
	}
	repo := &testutil.TokenRefreshAccountRepo{}
	repo.AccountsByID = map[int64]*domain.Account{account.ID: account}
	service := &TokenRefreshService{accountRepo: repo, cfg: &config.TokenRefreshConfig{MaxRetries: 1}}

	err := service.RefreshWithRetry(context.Background(), account, executor, executor, time.Hour)

	require.NoError(t, err)
	require.Equal(t, 0, executor.refreshCalls)
	require.Equal(t, 1, executor.refreshDurablyCalls)
	require.Zero(t, repo.UpdateCredentialsCalls)
	require.Equal(t, "old-refresh", account.GetCredential("refresh_token"))
}
