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
	svc := appadmin.NewAccountProxyBalanceService(repo, nil)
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
		plan := domain.ProxyBalancePlan{
			Changes: []domain.ProxyBalanceChange{{AccountID: accountID, ProxyID: proxyID}},
			Loads:   []domain.ProxyBalanceLoad{{ProxyID: proxyID, After: 1}},
		}
		if err := writeProxyBalance(ctx, exec, []int64{proxyID}, plan); err != nil {
			return err
		}
		checkProxyBalanceTxState(t, ctx, exec, accountID, proxyID, 1)
		return abort
	})
	require.ErrorIs(t, err, abort)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, 0, 0)
}

func TestAccountProxyBalanceDetectsConcurrentUnselectedMove(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo, accountID, proxyID := seedCommittedProxyBalance(t, ctx)
	_, otherID, _ := seedCommittedProxyBalance(t, ctx)
	err := repo.ApplyProxyBalance(ctx, []int64{accountID}, []int64{proxyID},
		func(snapshot *appadmin.ProxyBalanceSnapshot) (domain.ProxyBalancePlan, error) {
			plan, err := domain.PlanProxyBalance(snapshot.Accounts, snapshot.Loads, false)
			require.NoError(t, err)
			require.Equal(t, int64(1), plan.Loads[0].After)
			// 另一会话的普通改绑不会被代理的 NO KEY UPDATE 锁阻塞。
			_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET proxy_id=$1 WHERE id=$2`, proxyID, otherID)
			require.NoError(t, err)
			return plan, nil
		})
	require.ErrorIs(t, err, appadmin.ErrProxyBalanceStale)
	checkProxyBalanceTxState(t, ctx, integrationDB, accountID, 0, 0)
	checkProxyBalanceTxState(t, ctx, integrationDB, otherID, proxyID, 0)
}

func TestAccountProxyBalanceOutboxCannotBeOvertaken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, accountID, proxyID := seedCommittedProxyBalance(t, ctx)
	_, otherID, _ := seedCommittedProxyBalance(t, ctx)
	outbox := NewSchedulerOutboxRepository(integrationDB)
	start, err := outbox.MaxID(ctx)
	require.NoError(t, err)

	// 第一会话已取得较小的 outbox ID，但尚未提交。
	tx := testTx(t)
	require.NoError(t, writeProxyBalance(ctx, tx, []int64{proxyID}, domain.ProxyBalancePlan{
		Changes: []domain.ProxyBalanceChange{{AccountID: accountID, ProxyID: proxyID}},
		Loads:   []domain.ProxyBalanceLoad{{ProxyID: proxyID, After: 1}},
	}))
	// 第二会话的普通业务事件先提交，不能使消费水位越过第一会话。
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, domain.SchedulerOutboxEventAccountChanged, &otherID, nil,
		map[string]any{"group_ids": []int64{otherID}}))
	early, pollErr := outbox.ListAfterAndReleaseDedup(ctx, start, 200)
	require.NoError(t, pollErr)
	require.Empty(t, early, "不得先消费晚到批次之后的事件")
	require.NoError(t, tx.Commit())
	events, err := outbox.ListAfterAndReleaseDedup(ctx, start, 200)
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, domain.SchedulerOutboxEventAccountBulkChanged, events[0].EventType)
	require.Equal(t, []any{float64(accountID)}, events[0].Payload["account_ids"])
	require.Equal(t, &otherID, events[1].AccountID)
	require.Less(t, events[0].ID, events[1].ID)
}
