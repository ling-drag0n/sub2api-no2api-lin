//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestSIWCOrdinaryEditKeepsLockedGrantAfterRotation(t *testing.T) {
	for _, state := range []string{"intent", "receipt", "published", "reauthorized"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			tx := testEntTx(t)
			repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
			account := &domain.Account{
				Name: "original", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: true, Concurrency: 1, Priority: 50,
				Credentials: map[string]any{
					"auth_mode": "siwc", "access_token": "old-at", "refresh_token": "old-rt",
					"client_id": "oaiapp_fixture", "siwc_subject": "subject", "siwc_host_id": "host",
					"_token_version": 10,
				},
			}
			require.NoError(t, repo.Create(ctx, account))
			stale, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			latest := domain.SnapshotOAuthRefreshAccount(stale)
			switch state {
			case "intent", "receipt":
				latest.Credentials["_siwc_refresh"] = map[string]any{
					"operation_id": "current-op", "state": state, "receipt": "sealed-result",
				}
			default:
				latest.Credentials["access_token"] = "new-at"
				latest.Credentials["refresh_token"] = "new-rt"
				latest.Credentials["_token_version"] = 11
				if state == "reauthorized" {
					latest.Credentials["siwc_host_id"] = "reauthorized-host"
					latest.Credentials["id_token"] = "verified-new-identity"
					latest.Credentials["earliest_refresh_at"] = "new-schedule"
				}
			}
			applied, err := repo.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, account.ID, stale.Credentials, stale.ProxyID, latest.Credentials)
			require.NoError(t, err)
			require.True(t, applied)
			stale.Name = "renamed"
			stale.Credentials["model_mapping"] = map[string]any{"fixture-model": "upstream-model"}
			require.NoError(t, repo.UpdateWithAccountBillingSettings(ctx, stale, domain.AccountBillingSettingsUpdate{}))
			stored, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, "renamed", stored.Name)
			for key, value := range latest.Credentials {
				require.EqualValues(t, value, stored.Credentials[key], key)
			}
			require.Equal(t, map[string]any{"fixture-model": "upstream-model"}, stored.Credentials["model_mapping"])
		})
	}
}
