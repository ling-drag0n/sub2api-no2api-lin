//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAccountRepositoryPauseSIWCUsageLimitUsesCurrentGrantIdentity(t *testing.T) {
	ctx := context.Background()
	repo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	account := &domain.Account{
		Name:        "siwc-pause-identity",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Priority:    50,
		Credentials: map[string]any{
			"auth_mode": "siwc", "access_token": "at-1", "refresh_token": "rt-1",
			"client_id": "client-1", "siwc_subject": "subject-1", "siwc_host_id": "host-1",
		},
	}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", account.ID)
	})

	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	var beforeOutbox int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&beforeOutbox))

	require.NoError(t, repo.PauseSIWCUsageLimit(ctx, observed))
	var schedulable bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", account.ID).Scan(&schedulable))
	require.False(t, schedulable)
	paused, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, domain.AccountPauseSourceSIWCUsageLimit, paused.Extra[domain.AccountAutoEnableSourceExtraKey])
	require.NotContains(t, paused.Extra, domain.AccountAutoEnableAtExtraKey)
	enabled, err := repo.AutoEnableOpenAIOAuthAccountIfMarked(ctx, account.ID)
	require.NoError(t, err)
	require.False(t, enabled, "通用额度刷新不得重新启用 SIWC 共享额度停调的账号")
	var afterOutbox int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&afterOutbox))
	require.Equal(t, beforeOutbox+1, afterOutbox, "successful pause must enqueue one scheduler change")

	// 重复结果和人工接管都不应被迟到的错误覆盖。
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	require.NoError(t, repo.SetSchedulableWithReasonAndAutoEnable(ctx, account.ID, false, "手动暂停", domain.AccountAutoEnableSourceManual, nil))
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	manual, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, manual.ManuallyPaused())
	require.Equal(t, "手动暂停", manual.Extra[domain.AccountSchedulingDisabledReasonExtraKey])
	require.NoError(t, repo.SetSchedulableWithReason(ctx, account.ID, true, ""))
	active, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, active.Schedulable)
	require.NotContains(t, active.Extra, domain.AccountAutoEnableSourceExtraKey)

	newCredentials := map[string]any{
		"auth_mode": "siwc", "access_token": "at-2", "refresh_token": "rt-2",
		"client_id": "client-2", "siwc_subject": "subject-2", "siwc_host_id": "host-2",
	}
	raw, err := json.Marshal(newCredentials)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET credentials = $1::jsonb WHERE id = $2", string(raw), account.ID)
	require.NoError(t, err)

	// 同一行换绑后，旧请求不再有权停调。
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", account.ID).Scan(&schedulable))
	require.True(t, schedulable)

	current, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NoError(t, repo.PauseSIWCUsageLimit(ctx, current))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", account.ID).Scan(&schedulable))
	require.False(t, schedulable)
}
