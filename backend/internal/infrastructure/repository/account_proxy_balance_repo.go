package repository

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

func NewAccountProxyBalanceRepository(client *dbent.Client, db *sql.DB) appadmin.AccountProxyBalanceRepository {
	return newProxyRepositoryWithSQL(client, db)
}

func (r *proxyRepository) ReadProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64) (*appadmin.ProxyBalanceSnapshot, error) {
	var snapshot *appadmin.ProxyBalanceSnapshot
	err := r.withBalanceTx(ctx, true, func(exec sqlExecutor) error {
		var err error
		snapshot, err = loadProxyBalance(ctx, exec, accountIDs, proxyIDs, false)
		return err
	})
	return snapshot, err
}

func (r *proxyRepository) ApplyProxyBalance(ctx context.Context, accountIDs, proxyIDs []int64, decide appadmin.ProxyBalanceDecision) error {
	return r.withBalanceTx(ctx, false, func(exec sqlExecutor) error {
		snapshot, err := loadProxyBalance(ctx, exec, accountIDs, proxyIDs, true)
		if err != nil {
			return err
		}
		plan, err := decide(snapshot)
		if err != nil || len(plan.Changes) == 0 {
			return err
		}
		return writeProxyBalance(ctx, exec, proxyIDs, plan)
	})
}

func (r *proxyRepository) withBalanceTx(ctx context.Context, readOnly bool, fn func(sqlExecutor) error) error {
	if tx := dbent.TxFromContext(ctx); tx != nil {
		return fn(tx)
	}
	if tx, ok := r.sql.(*dbent.Tx); ok {
		return fn(tx)
	}
	opts := &sql.TxOptions{}
	if readOnly {
		// 预览不能锁住业务写入，但账号绑定和各代理计数必须来自同一快照。
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := r.client.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func loadProxyBalance(ctx context.Context, exec sqlExecutor, accountIDs, proxyIDs []int64, lock bool) (*appadmin.ProxyBalanceSnapshot, error) {
	// 与全局自动分配使用同一锁顺序：先代理、再账号，母账号先于影子。
	// 等待其它分配提交后，再独立统计主账号数，避免沿用等待前的旧负载。
	// 健康轮询也会刷新 updated_at。只比较节点身份，避免大型代理池确认时不断过期。
	proxyQuery := `
		SELECT id, name, protocol, host, port,
		       encode(sha256(convert_to(jsonb_build_array(COALESCE(username, ''), COALESCE(password, ''))::text, 'UTF8')), 'hex')
		FROM proxies
		WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL AND status = $2
		  AND (expires_at IS NULL OR expires_at > statement_timestamp())
		  AND health_status IN ($3, $4)
		ORDER BY id`
	if lock {
		proxyQuery += " FOR NO KEY UPDATE"
	}
	rows, err := exec.QueryContext(ctx, proxyQuery, pgsql.Array(proxyIDs), domain.StatusActive, domain.ProxyHealthHealthy, domain.ProxyHealthUnknown)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	snapshot := &appadmin.ProxyBalanceSnapshot{}
	for rows.Next() {
		var target appadmin.ProxyBalanceTarget
		var version string
		if err := rows.Scan(&target.ID, &target.Name, &target.Protocol, &target.Host, &target.Port, &version); err != nil {
			return nil, err
		}
		snapshot.Targets = append(snapshot.Targets, target)
		snapshot.ProxyVersions = append(snapshot.ProxyVersions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(snapshot.Targets) != len(proxyIDs) {
		return nil, appadmin.ErrProxyBalancePool
	}
	snapshot.Accounts, err = loadBalanceAccounts(ctx, exec, accountIDs, lock)
	if err != nil {
		return nil, err
	}
	if len(snapshot.Accounts) != len(accountIDs) {
		return nil, appadmin.ErrProxyBalanceStale
	}
	if err := loadBalanceBindings(ctx, exec, accountIDs, snapshot.Accounts, lock); err != nil {
		return nil, err
	}
	if err := checkBalancePolicy(ctx, exec, lock); err != nil {
		return nil, err
	}
	snapshot.Loads, err = readBalanceLoads(ctx, exec, proxyIDs)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

// 先等待账号和出口锁，再复查全局开关（首次启用时设置行原本可能不存在）。
func checkBalancePolicy(ctx context.Context, exec sqlExecutor, lock bool) error {
	settingsQuery := `SELECT value FROM settings WHERE key = $1`
	if lock {
		settingsQuery += " FOR SHARE"
	}
	var raw string
	err := scanSingleRow(ctx, exec, settingsQuery, []any{domain.SettingKeyProxyAutoAssignmentSettings}, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	settings, err := appsettings.ParseProxyAutoAssignmentSettings(raw)
	if err != nil {
		return err
	}
	if settings.Enabled {
		return appadmin.ErrProxyBalanceForced
	}
	return nil
}

func readBalanceLoads(ctx context.Context, exec sqlExecutor, proxyIDs []int64) ([]domain.ProxyBalanceLoad, error) {
	// 等待账号锁时有效期仍会流逝，不能只依据第一条语句的时间。
	counts, err := exec.QueryContext(ctx, `
		SELECT p.id, COUNT(a.id) FROM proxies p
		LEFT JOIN accounts a ON a.proxy_id = p.id AND a.deleted_at IS NULL AND a.parent_account_id IS NULL
		WHERE p.id = ANY($1::bigint[]) AND (p.expires_at IS NULL OR p.expires_at > statement_timestamp())
		GROUP BY p.id ORDER BY p.id`, pgsql.Array(proxyIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = counts.Close() }()
	loads := make([]domain.ProxyBalanceLoad, 0, len(proxyIDs))
	for counts.Next() {
		var load domain.ProxyBalanceLoad
		if err := counts.Scan(&load.ProxyID, &load.Before); err != nil {
			return nil, err
		}
		if len(loads) >= len(proxyIDs) || proxyIDs[len(loads)] != load.ProxyID {
			return nil, appadmin.ErrProxyBalancePool
		}
		loads = append(loads, load)
	}
	if err := counts.Err(); err != nil {
		return nil, err
	}
	if len(loads) != len(proxyIDs) {
		return nil, appadmin.ErrProxyBalancePool
	}
	return loads, nil
}

func loadBalanceAccounts(ctx context.Context, exec sqlExecutor, ids []int64, lock bool) ([]domain.ProxyBalanceAccount, error) {
	query := `
		SELECT id, COALESCE(parent_account_id, 0), COALESCE(proxy_id, 0), COALESCE(proxy_fallback_origin_id, 0),
		       egress_mode
		FROM accounts WHERE deleted_at IS NULL AND (id = ANY($1::bigint[])`
	if lock {
		// 与影子创建和更新一致。不能假定历史数据中母账号的 ID 总比影子小。
		query += ` OR parent_account_id = ANY($1::bigint[])) ORDER BY (parent_account_id IS NOT NULL), id FOR UPDATE`
	} else {
		query += `) ORDER BY id`
	}
	rows, err := exec.QueryContext(ctx, query, pgsql.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	accounts := make([]domain.ProxyBalanceAccount, 0, len(ids))
	for rows.Next() {
		var a domain.ProxyBalanceAccount
		if err := rows.Scan(&a.ID, &a.ParentID, &a.ProxyID, &a.FallbackOriginID, &a.EgressMode); err != nil {
			return nil, err
		}
		// 只有加锁时才会带出未选影子。利用应用层已排序的 ID，避免 SQL 对每行重复遍历整个数组。
		if lock && a.ParentID != 0 {
			if _, selected := slices.BinarySearch(ids, a.ID); !selected {
				continue
			}
		}
		accounts = append(accounts, a)
	}
	if lock {
		// 锁顺序与预览顺序不同，恢复 ID 顺序供绑定归并和版本校验使用。
		slices.SortFunc(accounts, func(a, b domain.ProxyBalanceAccount) int { return cmp.Compare(a.ID, b.ID) })
	}
	return accounts, rows.Err()
}

// 锁住账号后再查绑定，兼顾锁等待期间新建的 IPv6 出口。只需标识与版本，不读取地址。
func loadBalanceBindings(ctx context.Context, exec sqlExecutor, ids []int64, accounts []domain.ProxyBalanceAccount, lock bool) error {
	query := `SELECT account_id, id, version FROM account_egress_bindings
		WHERE account_id = ANY($1::bigint[]) ORDER BY account_id`
	if lock {
		query += " FOR SHARE"
	}
	rows, err := exec.QueryContext(ctx, query, pgsql.Array(ids))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	index := 0
	for rows.Next() {
		var accountID, id, version int64
		if err := rows.Scan(&accountID, &id, &version); err != nil {
			return err
		}
		for index < len(accounts) && accounts[index].ID < accountID {
			index++
		}
		if index >= len(accounts) || accounts[index].ID != accountID {
			return appadmin.ErrProxyBalanceStale
		}
		accounts[index].BindingID, accounts[index].BindingVersion = id, version
	}
	return rows.Err()
}

func writeProxyBalance(ctx context.Context, exec sqlExecutor, proxyIDs []int64, plan domain.ProxyBalancePlan) error {
	changes := plan.Changes
	ids, proxies := make([]int64, len(changes)), make([]int64, len(changes))
	for i, change := range changes {
		ids[i], proxies[i] = change.AccountID, change.ProxyID
	}
	// 主账号和影子共用一份映射。保留两条可走索引的范围条件，避免通用执行计划反复展开影子联接。
	// 在写入语句中重新匹配影子，也能覆盖等待母账号锁时刚提交的影子。
	rows, err := exec.QueryContext(ctx, `
		UPDATE accounts a
		SET proxy_id = t.proxy_id, proxy_fallback_origin_id = NULL,
		    extra = COALESCE(a.extra, '{}'::jsonb) - 'upstream_billing_probe' - 'ollama_cloud_usage_snapshot',
		    updated_at = NOW()
		FROM unnest($1::bigint[], $2::bigint[]) AS t(account_id, proxy_id)
		WHERE COALESCE(a.parent_account_id, a.id) = t.account_id
		  AND (a.id = ANY($1::bigint[]) OR a.parent_account_id = ANY($1::bigint[]))
		  AND a.deleted_at IS NULL
		  AND (a.proxy_id IS DISTINCT FROM t.proxy_id OR a.proxy_fallback_origin_id IS NOT NULL)
		  AND NOT EXISTS (SELECT 1 FROM proxies WHERE id = ANY($3::bigint[]) AND expires_at <= statement_timestamp())
		RETURNING a.id, a.parent_account_id IS NULL`, pgsql.Array(ids), pgsql.Array(proxies), pgsql.Array(proxyIDs))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	changed := make([]int64, 0, len(changes))
	parents := 0
	for rows.Next() {
		var id int64
		var parent bool
		if err := rows.Scan(&id, &parent); err != nil {
			return err
		}
		changed = append(changed, id)
		if parent {
			parents++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if parents != len(changes) {
		return appadmin.ErrProxyBalanceStale
	}
	if err := enqueueProxyAccountChanges(ctx, exec, changed); err != nil {
		return err
	}
	// 不锁住整池未选账号。复核写入期间已提交的普通改绑、新建/删除及首次启用的全局策略；
	// 在事件全部入库后、提交前核对，若与确认方案不同则连同调度事件整批回滚。
	if err := checkBalancePolicy(ctx, exec, true); err != nil {
		return err
	}
	actual, err := readBalanceLoads(ctx, exec, proxyIDs)
	if err != nil {
		return err
	}
	if len(actual) != len(plan.Loads) {
		return appadmin.ErrProxyBalanceStale
	}
	for i, load := range actual {
		if load.ProxyID != plan.Loads[i].ProxyID || load.Before != plan.Loads[i].After {
			return appadmin.ErrProxyBalanceStale
		}
	}
	return nil
}
