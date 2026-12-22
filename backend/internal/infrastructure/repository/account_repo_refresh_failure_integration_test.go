//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRefreshFailureConditionalWrites(t *testing.T) {
	for _, tc := range []struct {
		name      string
		permanent bool
	}{
		{"cooldown", false},
		{"permanent", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx := testEntTx(t)
			client := tx.Client()
			repo := newAccountRepositoryWithSQL(client, tx, nil)
			proxy := mustCreateProxy(t, client, &domain.Proxy{Name: "refresh-proxy"})
			credentials := map[string]any{"_token_version": 2, "metadata": map[string]any{"revision": "current"}}
			account := mustCreateAccount(t, client, &domain.Account{
				Name: "refresh-owner", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: credentials, ProxyID: &proxy.ID,
			})
			until := time.Now().UTC().Truncate(time.Second).Add(10 * time.Minute)
			const reason = "fixture refresh failure"
			apply := func(expected map[string]any, proxyID *int64) bool {
				t.Helper()
				var applied bool
				var err error
				if tc.permanent {
					applied, err = repo.SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx, account.ID, expected, proxyID, reason)
				} else {
					applied, err = repo.SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, account.ID, expected, proxyID, until, reason)
				}
				require.NoError(t, err)
				return applied
			}
			outboxCount := func() int {
				t.Helper()
				var n int
				require.NoError(t, scanSingleRow(ctx, tx,
					`SELECT count(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2`,
					[]any{account.ID, domain.SchedulerOutboxEventAccountChanged}, &n))
				return n
			}
			before := outboxCount()
			// 即使版本号相同，也要比较完整文档及本次实际使用的代理。
			require.False(t, apply(map[string]any{"_token_version": 2, "metadata": map[string]any{"revision": "old"}}, &proxy.ID))
			require.False(t, apply(credentials, nil))
			require.Equal(t, before, outboxCount())
			unchanged, err := client.Account.Get(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, domain.StatusActive, unchanged.Status)
			require.True(t, unchanged.Schedulable)
			require.Nil(t, unchanged.TempUnschedulableUntil)

			require.True(t, apply(credentials, &proxy.ID))
			require.False(t, apply(credentials, &proxy.ID), "相同结果重复送达不能重复写出事件")
			require.Equal(t, before+1, outboxCount())
			current, err := client.Account.Get(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, unchanged.Credentials, current.Credentials)
			if tc.permanent {
				require.Equal(t, domain.StatusError, current.Status)
				require.False(t, current.Schedulable)
				require.NotNil(t, current.ErrorMessage)
				require.Equal(t, reason, *current.ErrorMessage)
				require.NoError(t, repo.ClearError(ctx, account.ID))
				cleared, err := client.Account.Get(ctx, account.ID)
				require.NoError(t, err)
				require.Equal(t, domain.StatusActive, cleared.Status)
				require.False(t, cleared.Schedulable, "清错不应擅自打开调度")
			} else {
				require.Equal(t, domain.StatusActive, current.Status)
				require.True(t, current.Schedulable)
				require.NotNil(t, current.TempUnschedulableUntil)
				require.True(t, current.TempUnschedulableUntil.Equal(until))
				require.NotNil(t, current.TempUnschedulableReason)
				require.Equal(t, reason, *current.TempUnschedulableReason)
			}
		})
	}
}

func TestOpenAIRefreshCooldownPreservesSchedulingPolicy(t *testing.T) {
	ctx := t.Context()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	account := mustCreateAccount(t, client, &domain.Account{
		Name: "paused-owner", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
	})
	shadow := mustCreateAccount(t, client, &domain.Account{
		Name: "shadow", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		ParentAccountID: &account.ID, QuotaDimension: "spark",
	})
	require.NoError(t, client.Account.UpdateOneID(account.ID).SetSchedulable(false).Exec(ctx))
	setPolicy := func(value string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
			domain.SettingKeyGlobalTempUnschedulableEnabled, value)
		require.NoError(t, err)
	}
	apply := func(id int64, until time.Time, reason string) bool {
		t.Helper()
		ok, err := repo.SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, id, account.Credentials, nil, until, reason)
		require.NoError(t, err)
		return ok
	}
	until := time.Now().UTC().Truncate(time.Second).Add(10 * time.Minute)
	setPolicy("false")
	require.False(t, apply(account.ID, until, "global disabled"))
	setPolicy("true")
	require.False(t, apply(shadow.ID, until, "not the owner"))
	require.True(t, apply(account.ID, until, "original"))
	require.False(t, apply(account.ID, until.Add(-time.Minute), "shorter"))
	current, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.False(t, current.Schedulable)
	require.Equal(t, domain.StatusActive, current.Status)
	require.NotNil(t, current.TempUnschedulableUntil)
	require.True(t, current.TempUnschedulableUntil.Equal(until))
	require.NotNil(t, current.TempUnschedulableReason)
	require.Equal(t, "original", *current.TempUnschedulableReason)
}
