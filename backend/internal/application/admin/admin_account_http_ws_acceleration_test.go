package admin

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestBuildAccountForCreateHTTPWSAccelerationUsesFinalCredentials(t *testing.T) {
	for _, authMode := range []string{"oauth", "siwc", "agentIdentity", "personalAccessToken"} {
		t.Run(authMode, func(t *testing.T) {
			account, err := BuildAccountForCreate(&CreateAccountInput{
				Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": authMode},
			}, map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true, "unrelated": "kept"})
			require.NoError(t, err)
			if authMode == "oauth" {
				require.Equal(t, true, account.Extra[domain.OpenAIWSSSEAccelerationExtraKey])
			} else {
				require.NotContains(t, account.Extra, domain.OpenAIWSSSEAccelerationExtraKey)
			}
			require.Equal(t, "kept", account.Extra["unrelated"])
		})
	}
}

func TestUpdateAccountHTTPWSAccelerationReplacesAndNormalizesExtra(t *testing.T) {
	for _, authMode := range []string{"oauth", "siwc", "agentIdentity", "personalAccessToken"} {
		t.Run(authMode, func(t *testing.T) {
			account := &domain.Account{
				ID: 9102, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{"auth_mode": authMode},
				Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
			}
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*domain.Account{account.ID: account}}
			svc := &adminServiceImpl{accountRepo: repo}
			updated, err := svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
				Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true, "unrelated": "kept"},
			})
			require.NoError(t, err)
			if authMode == "oauth" {
				require.Equal(t, true, updated.Extra[domain.OpenAIWSSSEAccelerationExtraKey])
			} else {
				require.NotContains(t, updated.Extra, domain.OpenAIWSSSEAccelerationExtraKey)
			}
			require.Equal(t, "kept", updated.Extra["unrelated"])

			updated, err = svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
				Extra: map[string]any{"unrelated": "kept"},
			})
			require.NoError(t, err)
			require.NotContains(t, updated.Extra, domain.OpenAIWSSSEAccelerationExtraKey, "omitting the key in a full editor update must turn the switch off")
		})
	}
}
