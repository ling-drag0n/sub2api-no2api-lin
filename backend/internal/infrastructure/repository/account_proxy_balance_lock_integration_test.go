//go:build integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitForBlockingPID(ctx context.Context, db *sql.DB, blockerPID int) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		var blockedPID int
		err := db.QueryRowContext(ctx, `
			SELECT pid
			FROM pg_stat_activity
			WHERE pid <> pg_backend_pid()
				AND wait_event_type = 'Lock'
				AND $1 = ANY(pg_blocking_pids(pid))
			LIMIT 1
		`, blockerPID).Scan(&blockedPID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func TestAccountDeleteLocksAccountBeforeIPv6Binding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	fixture := newProxyAutoAssignmentIntegrationFixture(t)
	accountID := fixture.createParentAccount(t, "delete-lock-account", nil)
	pool, err := fixture.tx.IPv6EgressPool.Create().
		SetName("delete-lock-pool").
		SetCidr("2001:db8:dead:beef::/64").
		Save(fixture.ctx)
	require.NoError(t, err)
	_, err = fixture.tx.AccountEgressBinding.Create().
		SetAccountID(accountID).
		SetPoolID(pool.ID).
		SetSourceIpv6("2001:db8:dead:beef::1").
		Save(fixture.ctx)
	require.NoError(t, err)
	require.NoError(t, fixture.tx.Commit())

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, err := integrationDB.ExecContext(cleanupCtx, `DELETE FROM scheduler_outbox WHERE account_id = $1`, accountID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = $1`, accountID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM ipv6_egress_pools WHERE id = $1`, pool.ID)
		assert.NoError(t, err)
	})

	lockTx := testTx(t)
	var blockerPID int
	require.NoError(t, lockTx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))
	var lockedAccountID int64
	require.NoError(t, lockTx.QueryRowContext(ctx, `
		SELECT id FROM accounts WHERE id = $1 FOR UPDATE
	`, accountID).Scan(&lockedAccountID))
	require.Equal(t, accountID, lockedAccountID)

	deleteRepo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	deleteDone := make(chan error, 1)
	go func() {
		deleteDone <- deleteRepo.Delete(ctx, accountID)
	}()

	blockedErr := waitForBlockingPID(ctx, integrationDB, blockerPID)
	var bindingID int64
	bindingErr := lockTx.QueryRowContext(ctx, `
		SELECT id
		FROM account_egress_bindings
		WHERE account_id = $1
		FOR SHARE NOWAIT
	`, accountID).Scan(&bindingID)
	_ = lockTx.Rollback()
	deleteErr := <-deleteDone
	require.NoError(t, blockedErr)
	require.NoError(t, bindingErr, "删除等待账号锁时不能先占用 IPv6 绑定")
	require.Positive(t, bindingID)
	require.NoError(t, deleteErr)

	var deletedAccounts, remainingBindings int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM accounts WHERE id = $1 AND deleted_at IS NOT NULL
	`, accountID).Scan(&deletedAccounts))
	require.Equal(t, 1, deletedAccounts)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM account_egress_bindings WHERE account_id = $1
	`, accountID).Scan(&remainingBindings))
	require.Zero(t, remainingBindings)
}

func TestAccountProxyBalanceLocksParentBeforeLowerIDShadow(t *testing.T) {
	fixture := newProxyAutoAssignmentIntegrationFixture(t)
	old := fixture.createProxy(t, "lock-expired")
	active := fixture.createProxy(t, "lock-active")
	past := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	_, err := fixture.tx.ExecContext(fixture.ctx, `
		UPDATE proxies SET expires_at = $1, fallback_mode = 'direct' WHERE id = $2`, past, old)
	require.NoError(t, err)
	shadowID := fixture.createParentAccount(t, "lock-shadow", nil)
	parentID := fixture.createParentAccount(t, "lock-parent", nil)
	// 故意先写影子，让物理行序与 ID 顺序都和继承锁序相反。
	_, err = fixture.tx.ExecContext(fixture.ctx, `
		UPDATE accounts SET parent_account_id = $1, quota_dimension = 'spark', proxy_id = $3
		WHERE id = $2`, parentID, shadowID, old)
	require.NoError(t, err)
	_, err = fixture.tx.ExecContext(fixture.ctx, `UPDATE accounts SET proxy_id = $1 WHERE id = $2`, old, parentID)
	require.NoError(t, err)
	require.Less(t, shadowID, parentID)
	require.NoError(t, fixture.tx.Commit())

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, err := integrationDB.ExecContext(cleanupCtx,
			`DELETE FROM scheduler_outbox WHERE account_id IN ($1, $2)`, parentID, shadowID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = $1`, shadowID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = $1`, parentID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM proxies WHERE id IN ($1, $2)`, old, active)
		assert.NoError(t, err)
	})

	repo := newProxyRepositoryWithSQL(testEntClient(t), integrationDB)
	t.Run("selected", func(t *testing.T) {
		var accounts []domain.ProxyBalanceAccount
		checkAccountLockOrder(t, parentID, shadowID, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			accounts, err = loadBalanceAccounts(ctx, tx, []int64{parentID}, true)
			return err
		})
		require.Len(t, accounts, 1)
		require.Equal(t, parentID, accounts[0].ID)
	})
	t.Run("global", func(t *testing.T) {
		checkAccountLockOrder(t, parentID, shadowID, func(ctx context.Context, tx *sql.Tx) error {
			_, err := repo.rebalanceActiveProxyAccountsOnExec(ctx, tx, time.Now())
			return err
		})
	})
	t.Run("expiry", func(t *testing.T) {
		checkAccountLockOrder(t, parentID, shadowID, func(ctx context.Context, tx *sql.Tx) error {
			snapshot := domain.Proxy{ID: old, ExpiresAt: &past, FallbackMode: domain.FallbackModeDirect}
			_, err := repo.sweepOneExpiredProxyOnExec(ctx, tx, snapshot, time.Now(), nil, true)
			return err
		})
	})
}

func checkAccountLockOrder(t *testing.T, firstID, secondID int64, write func(context.Context, *sql.Tx) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	firstTx := testTx(t)
	var blockerPID int
	require.NoError(t, firstTx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))
	var lockedFirstID int64
	require.NoError(t, firstTx.QueryRowContext(ctx, `
		SELECT id FROM accounts WHERE id = $1 FOR UPDATE
	`, firstID).Scan(&lockedFirstID))
	require.Equal(t, firstID, lockedFirstID)

	balanceTx := testTx(t)
	done := make(chan error, 1)
	go func() {
		done <- write(ctx, balanceTx)
	}()

	blockedErr := waitForBlockingPID(ctx, integrationDB, blockerPID)
	var lockedSecondID int64
	secondErr := firstTx.QueryRowContext(ctx, `
		SELECT id FROM accounts WHERE id = $1 FOR UPDATE NOWAIT
	`, secondID).Scan(&lockedSecondID)
	releaseErr := firstTx.Rollback()

	writeErr := <-done
	_ = balanceTx.Rollback()

	require.NoError(t, blockedErr, "应先等待账号 %d 的锁", firstID)
	require.NoError(t, releaseErr)
	require.NoError(t, secondErr, "等待账号 %d 时不能先占用账号 %d", firstID, secondID)
	require.Equal(t, secondID, lockedSecondID)
	require.NoError(t, writeErr)
}

func TestAccountProxyBalanceWaitsForOutboxReaderBeforePublishing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo, accountID, proxyID := seedCommittedProxyBalance(t, ctx)
	svc := appadmin.NewAccountProxyBalanceService(repo, nil)
	input := appadmin.ProxyBalanceInput{AccountIDs: []int64{accountID}, ProxyIDs: []int64{proxyID}, Mode: "unbound"}
	p, err := svc.Preview(ctx, input)
	require.NoError(t, err)
	reader := testTx(t)
	var pid int
	require.NoError(t, reader.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = reader.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, schedulerOutboxBatchGateID)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := svc.Apply(ctx, input, p.PlanToken)
		done <- err
	}()
	blockedErr := waitForBlockingPID(ctx, integrationDB, pid)
	_ = reader.Rollback()
	applyErr := <-done
	require.NoError(t, blockedErr)
	require.NoError(t, applyErr)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, proxyID, 1)
}

func TestAccountProxyBalanceInvalidationLocksSourceAccountsByID(t *testing.T) {
	fixture := newProxyAutoAssignmentIntegrationFixture(t)
	sourceProxyID := fixture.createProxy(t, "lock-invalidation-source")
	firstID := fixture.createParentAccount(t, "lock-invalidation-first", nil)
	secondID := fixture.createParentAccount(t, "lock-invalidation-second", nil)
	require.Less(t, firstID, secondID)

	// 编辑旧代理和向另一代理迁移时，锁定的代理不重叠，仍须按相同顺序锁账号。
	// 逆序改写两个主账号，构造堆扫描顺序与 ID 顺序相反的情况。
	for _, id := range []int64{secondID, firstID} {
		_, err := fixture.tx.ExecContext(fixture.ctx, `
			UPDATE accounts
			SET type = 'apikey',
			    credentials = '{"api_key":"test"}'::jsonb,
			    extra = '{"upstream_billing_probe":{"status":"ok"}}'::jsonb,
			    proxy_id = $1
			WHERE id = $2
		`, sourceProxyID, id)
		require.NoError(t, err)
	}
	require.NoError(t, fixture.tx.Commit())

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, err := integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id IN ($1, $2)`, firstID, secondID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM proxies WHERE id = $1`, sourceProxyID)
		assert.NoError(t, err)
	})

	var invalidated []int64
	checkAccountLockOrder(t, firstID, secondID, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_indexscan = off`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_bitmapscan = off`); err != nil {
			return err
		}
		var err error
		invalidated, err = invalidateProxySnapshotsAndListBoundAccounts(ctx, tx, sourceProxyID)
		return err
	})
	require.ElementsMatch(t, []int64{firstID, secondID}, invalidated)
}
