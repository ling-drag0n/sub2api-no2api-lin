//go:build integration

package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 只提交本用例的初始数据，后续由生产仓储自行开启事务，避免复用测试外层事务。
func seedCommittedProxyBalance(t *testing.T, ctx context.Context) (*proxyRepository, int64, int64) {
	t.Helper()
	client := testEntClient(t)
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	f := &proxyAutoAssignmentIntegrationFixture{ctx: ctx, tx: tx, repo: newProxyRepositoryWithSQL(tx.Client(), tx)}
	suffix := time.Now().UnixNano()
	proxyID := f.createProxy(t, fmt.Sprintf("balance-tx-proxy-%d", suffix))
	accountID := f.createParentAccount(t, fmt.Sprintf("balance-tx-account-%d", suffix), nil)
	require.NoError(t, tx.Commit())
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM scheduler_outbox WHERE account_id = $2 OR
			(event_type = $1 AND payload->'account_ids' = jsonb_build_array($2::bigint))`,
			domain.SchedulerOutboxEventAccountBulkChanged, accountID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = $1`, accountID)
		assert.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, `DELETE FROM proxies WHERE id = $1`, proxyID)
		assert.NoError(t, err)
	})
	return newProxyRepositoryWithSQL(client, integrationDB), accountID, proxyID
}

func checkProxyBalanceTxState(t *testing.T, ctx context.Context, exec sqlExecutor, accountID, wantProxy int64, wantEvents int) {
	t.Helper()
	var proxyID int64
	var events int
	require.NoError(t, scanSingleRow(ctx, exec, `
		SELECT COALESCE(proxy_id, 0), (
			SELECT COUNT(*) FROM scheduler_outbox
			WHERE event_type = $1 AND payload->'account_ids' = jsonb_build_array($2::bigint)
		) FROM accounts WHERE id = $2`,
		[]any{domain.SchedulerOutboxEventAccountBulkChanged, accountID}, &proxyID, &events))
	require.Equal(t, wantProxy, proxyID)
	require.Equal(t, wantEvents, events)
}

func TestAccountProxyBalanceConcurrentApplyCommitsOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo, accountID, proxyID := seedCommittedProxyBalance(t, ctx)
	svc := appadmin.NewAccountProxyBalanceService(repo)
	input := appadmin.ProxyBalanceInput{AccountIDs: []int64{accountID}, ProxyIDs: []int64{proxyID}, Mode: "unbound"}
	preview, err := svc.Preview(ctx, input)
	require.NoError(t, err)
	require.Equal(t, 1, preview.Changed)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, 0, 0)

	var results [2]struct {
		changed int
		err     error
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i].changed, results[i].err = svc.Apply(ctx, input, preview.PlanToken)
		})
	}
	close(start)
	wg.Wait()

	success, stale := results[0], results[1]
	if success.err != nil {
		success, stale = stale, success
	}
	require.NoError(t, success.err)
	require.Equal(t, 1, success.changed)
	require.ErrorIs(t, stale.err, appadmin.ErrProxyBalanceStale)
	require.Zero(t, stale.changed)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, proxyID, 1)
}

func TestAccountProxyBalanceRollsBackBindingAndOutboxTogether(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo, accountID, proxyID := seedCommittedProxyBalance(t, ctx)
	abort := errors.New("abort after writing binding and outbox")
	err := repo.withBalanceTx(ctx, false, func(exec sqlExecutor) error {
		changes := []domain.ProxyBalanceChange{{AccountID: accountID, ProxyID: proxyID}}
		if err := writeProxyBalance(ctx, exec, []int64{proxyID}, changes); err != nil {
			return err
		}
		checkProxyBalanceTxState(t, ctx, exec, accountID, proxyID, 1)
		return abort
	})
	require.ErrorIs(t, err, abort)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, 0, 0)
}
