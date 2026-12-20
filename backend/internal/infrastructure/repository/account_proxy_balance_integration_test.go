//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
	"github.com/stretchr/testify/require"
)

func (f *proxyAutoAssignmentIntegrationFixture) checkBinding(t *testing.T, account, proxy, origin int64) {
	t.Helper()
	var gotProxy, gotOrigin int64
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		SELECT COALESCE(proxy_id, 0), COALESCE(proxy_fallback_origin_id, 0)
		FROM accounts WHERE id = $1`, []any{account}, &gotProxy, &gotOrigin))
	require.Equal(t, proxy, gotProxy, "proxy for account %d", account)
	require.Equal(t, origin, gotOrigin, "fallback for account %d", account)
}

func (f *proxyAutoAssignmentIntegrationFixture) checkBalanceOutbox(t *testing.T, ids ...int64) {
	t.Helper()
	var raw []byte
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		SELECT payload FROM scheduler_outbox WHERE event_type = $1 ORDER BY id DESC LIMIT 1`,
		[]any{domain.SchedulerOutboxEventAccountBulkChanged}, &raw))
	var payload struct {
		AccountIDs []int64 `json:"account_ids"`
	}
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.ElementsMatch(t, ids, payload.AccountIDs)
}

func TestAccountProxyBalanceUnboundPreservesScopeAndPropagatesToShadow(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	busy := f.createProxy(t, "busy")
	free := f.createProxy(t, "free")
	outside := f.createParentAccount(t, "outside", &busy)
	shadowOnly := f.createShadow(t, outside, &busy)
	bound := f.createParentAccount(t, "bound", &busy)
	fallback := f.createParentAccount(t, "fallback", nil)
	parent := f.createParentAccount(t, "selected", nil)
	child := f.createShadow(t, parent, nil)
	unselected := f.createParentAccount(t, "unselected", nil)
	_, err := f.tx.ExecContext(f.ctx, `UPDATE proxies SET health_status = 'healthy' WHERE id = $1`, free)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `UPDATE accounts SET proxy_fallback_origin_id = $1 WHERE id = $2`, busy, fallback)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET extra = extra || '{
			"upstream_billing_probe":{"status":"ok"}, "ollama_cloud_usage_snapshot":{"status":"ok"},
			"upstream_billing_probe_enabled":true, "account_quality_history":[{"answer_outcome":"passed"}]
		}'::jsonb WHERE id IN ($1, $2, $3)`, parent, child, bound)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES ($1, '123', NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, domain.SettingKeyProxyAutoAssignmentCursor)
	require.NoError(t, err)

	input := appadmin.ProxyBalanceInput{
		AccountIDs: []int64{parent, shadowOnly, bound, fallback, parent},
		ProxyIDs:   []int64{free, busy},
		Mode:       "unbound",
	}
	preview, err := svc.Preview(f.ctx, input)
	require.NoError(t, err)
	require.Equal(t, 1, preview.Changed)
	require.Equal(t, 2, preview.SkippedBound)
	require.Equal(t, 1, preview.SkippedShadows)
	require.Zero(t, preview.ClearedFallbacks)
	require.Equal(t, []domain.ProxyBalanceLoad{
		{ProxyID: busy, Before: 2, After: 2},
		{ProxyID: free, Before: 0, After: 1},
	}, preview.Loads)
	f.checkBinding(t, parent, 0, 0)
	f.checkBinding(t, child, 0, 0)

	changed, err := svc.Apply(f.ctx, input, preview.PlanToken)
	require.NoError(t, err)
	require.Equal(t, 1, changed)
	f.checkBinding(t, parent, free, 0)
	f.checkBinding(t, child, free, 0)
	f.checkBinding(t, fallback, 0, busy)
	f.checkBinding(t, bound, busy, 0)
	f.checkBinding(t, outside, busy, 0)
	f.checkBinding(t, shadowOnly, busy, 0)
	f.checkBinding(t, unselected, 0, 0)
	f.checkBalanceOutbox(t, parent, child)

	for _, id := range []int64{parent, child, bound} {
		var billing, usage, preserved bool
		require.NoError(t, scanSingleRow(f.ctx, f.tx, `
			SELECT extra ? 'upstream_billing_probe', extra ? 'ollama_cloud_usage_snapshot',
			       extra @> '{"upstream_billing_probe_enabled":true,"account_quality_history":[{"answer_outcome":"passed"}]}'::jsonb
			FROM accounts WHERE id = $1`, []any{id}, &billing, &usage, &preserved))
		require.Equal(t, id == bound, billing)
		require.Equal(t, id == bound, usage)
		require.True(t, preserved)
	}
	var cursor string
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `SELECT value FROM settings WHERE key = $1`,
		[]any{domain.SettingKeyProxyAutoAssignmentCursor}, &cursor))
	require.Equal(t, "123", cursor)
}

func TestAccountProxyBalanceRebalanceClearsOnlySelectedFallbacks(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	origin := f.createProxy(t, "original")
	target := f.createProxy(t, "target")
	direct := f.createParentAccount(t, "direct-fallback", nil)
	backup := f.createParentAccount(t, "proxy-fallback", &target)
	keep := f.createParentAccount(t, "already-balanced", &target)
	outside := f.createParentAccount(t, "outside", nil)
	_, err := f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET proxy_fallback_origin_id = $1 WHERE id IN ($2, $3, $4)`,
		origin, direct, backup, outside)
	require.NoError(t, err)
	input := appadmin.ProxyBalanceInput{
		AccountIDs: []int64{direct, backup, keep},
		ProxyIDs:   []int64{target},
		Mode:       "rebalance",
	}
	preview, err := svc.Preview(f.ctx, input)
	require.NoError(t, err)
	require.Equal(t, 2, preview.ClearedFallbacks)
	require.Equal(t, 1, preview.Unchanged)
	require.Equal(t, 2, preview.Changed)
	f.checkBinding(t, direct, 0, origin)
	f.checkBinding(t, backup, target, origin)
	changed, err := svc.Apply(f.ctx, input, preview.PlanToken)
	require.NoError(t, err)
	require.Equal(t, 2, changed)
	f.checkBinding(t, direct, target, 0)
	f.checkBinding(t, backup, target, 0)
	f.checkBinding(t, keep, target, 0)
	f.checkBinding(t, outside, 0, origin)
	f.checkBalanceOutbox(t, direct, backup)

	changed, err = svc.Apply(f.ctx, input, preview.PlanToken)
	require.ErrorIs(t, err, appadmin.ErrProxyBalanceStale)
	require.Zero(t, changed)
	next, err := svc.Preview(f.ctx, input)
	require.NoError(t, err)
	require.Zero(t, next.Changed)
	require.Equal(t, 3, next.Unchanged)
}

func TestAccountProxyBalanceRefusesUnavailablePoolAndForcedAssignment(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"inactive", `UPDATE proxies SET status = 'inactive' WHERE id = $1`},
		{"expired", `UPDATE proxies SET expires_at = NOW() - interval '1 minute' WHERE id = $1`},
		{"degraded", `UPDATE proxies SET health_status = 'degraded' WHERE id = $1`},
		{"unhealthy", `UPDATE proxies SET health_status = 'unhealthy' WHERE id = $1`},
		{"deleted", `UPDATE proxies SET deleted_at = NOW() WHERE id = $1`},
		{"forced", `INSERT INTO settings (key, value, updated_at) VALUES ($1, '{"enabled":true}', NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProxyAutoAssignmentIntegrationFixture(t)
			svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
			account := f.createParentAccount(t, "unbound", nil)
			bad := f.createProxy(t, "will-change")
			good := f.createProxy(t, "available")
			input := appadmin.ProxyBalanceInput{AccountIDs: []int64{account}, ProxyIDs: []int64{bad, good}, Mode: "unbound"}
			preview, err := svc.Preview(f.ctx, input)
			require.NoError(t, err)
			var param any = bad
			want := appadmin.ErrProxyBalancePool
			if tc.name == "forced" {
				param = domain.SettingKeyProxyAutoAssignmentSettings
				want = appadmin.ErrProxyBalanceForced
			}
			_, err = f.tx.ExecContext(f.ctx, tc.sql, param)
			require.NoError(t, err)
			_, err = svc.Preview(f.ctx, input)
			require.ErrorIs(t, err, want)
			changed, err := svc.Apply(f.ctx, input, preview.PlanToken)
			require.ErrorIs(t, err, want)
			require.Zero(t, changed)
			f.checkBinding(t, account, 0, 0)
		})
	}
}

func TestAccountProxyBalanceRefusesStaleBindingOrLoadWithoutPartialWrites(t *testing.T) {
	for _, change := range []string{"selected-binding", "other-load", "missing-account", "explicit-direct", "proxy-replaced", "proxy-credentials"} {
		t.Run(change, func(t *testing.T) {
			f := newProxyAutoAssignmentIntegrationFixture(t)
			svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
			one := f.createParentAccount(t, "one", nil)
			two := f.createParentAccount(t, "two", nil)
			target := f.createProxy(t, "target")
			if change == "proxy-credentials" {
				_, err := f.tx.ExecContext(f.ctx, `UPDATE proxies SET username = 'test-user', password = 'first-secret' WHERE id = $1`, target)
				require.NoError(t, err)
			}
			input := appadmin.ProxyBalanceInput{AccountIDs: []int64{one, two}, ProxyIDs: []int64{target}, Mode: "rebalance"}
			preview, err := svc.Preview(f.ctx, input)
			require.NoError(t, err)
			require.Equal(t, 2, preview.Changed)
			require.Equal(t, []appadmin.ProxyBalanceTarget{{
				ID: target, Name: "target", Protocol: "http", Host: "127.0.0.1", Port: 8000,
			}}, preview.Targets)
			if change == "proxy-credentials" {
				body, err := json.Marshal(preview)
				require.NoError(t, err)
				require.NotContains(t, string(body), "test-user")
				require.NotContains(t, string(body), "first-secret")
				require.NotContains(t, string(body), "ProxyVersions")
				require.NotContains(t, string(body), "password")
			}

			// 改绑到池外节点时计划的目标和池内负载都不变，仍必须识别原绑定已变。
			var manual int64
			switch change {
			case "selected-binding":
				manual = f.createProxy(t, "manual")
				_, err = f.tx.ExecContext(f.ctx, `UPDATE accounts SET proxy_id = $1 WHERE id = $2`, manual, one)
			case "other-load":
				f.createParentAccount(t, "competing", &target)
			case "missing-account":
				_, err = f.tx.ExecContext(f.ctx, `UPDATE accounts SET deleted_at = NOW() WHERE id = $1`, one)
			case "explicit-direct":
				_, err = f.tx.ExecContext(f.ctx, `UPDATE accounts SET egress_mode = 'direct' WHERE id = $1`, one)
			case "proxy-replaced":
				_, err = f.tx.ExecContext(f.ctx, `UPDATE proxies SET host = 'other.example' WHERE id = $1`, target)
			case "proxy-credentials":
				_, err = f.tx.ExecContext(f.ctx, `UPDATE proxies SET password = 'second-secret' WHERE id = $1`, target)
			}
			require.NoError(t, err)
			changed, err := svc.Apply(f.ctx, input, preview.PlanToken)
			require.ErrorIs(t, err, appadmin.ErrProxyBalanceStale)
			require.Zero(t, changed)
			f.checkBinding(t, one, manual, 0)
			f.checkBinding(t, two, 0, 0)
		})
	}
}

func TestAccountProxyBalanceProtectsEgressAndChecksRotation(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	target := f.createProxy(t, "egress")
	direct := f.createParentAccount(t, "direct", nil)
	ipv6 := f.createParentAccount(t, "ipv6", nil)
	inherited := f.createParentAccount(t, "inherit-with-ipv6", nil)
	_, err := f.tx.ExecContext(f.ctx, `UPDATE accounts SET egress_mode =
		CASE WHEN id = $1 THEN 'direct' ELSE 'ipv6_pool' END WHERE id IN ($1, $2)`, direct, ipv6)
	require.NoError(t, err)
	pool, err := f.tx.IPv6EgressPool.Create().SetName("balance-ipv6").SetCidr("2001:db8:abc::/64").Save(f.ctx)
	require.NoError(t, err)
	binding, err := f.tx.AccountEgressBinding.Create().
		SetAccountID(inherited).SetPoolID(pool.ID).SetSourceIpv6("2001:db8:abc::1").Save(f.ctx)
	require.NoError(t, err)

	in := appadmin.ProxyBalanceInput{AccountIDs: []int64{inherited, direct, ipv6}, ProxyIDs: []int64{target}, Mode: "unbound"}
	p, err := svc.Preview(f.ctx, in)
	require.NoError(t, err)
	require.Equal(t, 3, p.SkippedBound)
	require.Zero(t, p.Changed)
	require.Zero(t, p.OverriddenEgress)

	in.Mode = "rebalance"
	p, err = svc.Preview(f.ctx, in)
	require.NoError(t, err)
	require.Equal(t, 3, p.OverriddenEgress)
	_, err = f.tx.AccountEgressBinding.UpdateOneID(binding.ID).SetVersion(2).SetSourceIpv6("2001:db8:abc::2").Save(f.ctx)
	require.NoError(t, err)
	_, err = svc.Apply(f.ctx, in, p.PlanToken)
	require.ErrorIs(t, err, appadmin.ErrProxyBalanceStale)
	for _, id := range in.AccountIDs {
		f.checkBinding(t, id, 0, 0)
	}

	p, err = svc.Preview(f.ctx, in)
	require.NoError(t, err)
	// 健康检查并未更换节点，不应导致整个池的预览过期。
	_, err = f.tx.ExecContext(f.ctx, `UPDATE proxies SET updated_at = clock_timestamp() + interval '1 second',
		health_status = 'healthy', last_health_check_at = NOW() WHERE id = $1`, target)
	require.NoError(t, err)
	changed, err := svc.Apply(f.ctx, in, p.PlanToken)
	require.NoError(t, err)
	require.Equal(t, 3, changed)
	for _, id := range in.AccountIDs {
		f.checkBinding(t, id, target, 0)
	}
	current, err := f.tx.AccountEgressBinding.Get(f.ctx, binding.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), current.Version)
	account, err := f.tx.Account.Get(f.ctx, direct)
	require.NoError(t, err)
	require.Equal(t, "direct", account.EgressMode)
}

func TestAccountProxyBalanceShadowCreatedAfterRebalanceUsesCurrentParent(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	old := f.createProxy(t, "old")
	target := f.createProxy(t, "new")
	parent := f.createParentAccount(t, "parent", &old)
	shadow := func(id int64) *domain.Account {
		return &domain.Account{
			Name: "shadow", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
			ParentAccountID: &id, QuotaDimension: domain.QuotaDimensionSpark, ProxyID: &old,
		}
	}
	pending := shadow(parent)
	in := appadmin.ProxyBalanceInput{AccountIDs: []int64{parent}, ProxyIDs: []int64{target}, Mode: "rebalance"}
	p, err := svc.Preview(f.ctx, in)
	require.NoError(t, err)
	_, err = svc.Apply(f.ctx, in, p.PlanToken)
	require.NoError(t, err)

	// 应用层已构造了持旧代理的影子，但插入事务必须重新读取最新值（包括 NULL）。
	repo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	ctx := dbent.NewTxContext(f.ctx, f.tx)
	require.NoError(t, repo.Create(ctx, pending))
	require.Equal(t, &target, pending.ProxyID)
	f.checkBinding(t, pending.ID, target, 0)
	blank := shadow(f.createParentAccount(t, "no-proxy", nil))
	require.NoError(t, repo.Create(ctx, blank))
	require.Nil(t, blank.ProxyID)
	f.checkBinding(t, blank.ID, 0, 0)
	deleted := f.createParentAccount(t, "deleted", nil)
	_, err = f.tx.ExecContext(ctx, `UPDATE accounts SET deleted_at = NOW() WHERE id = $1`, deleted)
	require.NoError(t, err)
	require.ErrorIs(t, repo.Create(ctx, shadow(deleted)), domain.ErrAccountNotFound)
}

func TestAccountProxyBalanceSurvivesStaleEdits(t *testing.T) {
	for _, edit := range []string{"unrelated-parent-edit", "delayed-shadow-propagation"} {
		t.Run(edit, func(t *testing.T) {
			f := newProxyAutoAssignmentIntegrationFixture(t)
			svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
			old := f.createProxy(t, "old")
			target := f.createProxy(t, "target")
			parent := f.createParentAccount(t, "parent", &old)
			child := f.createShadow(t, parent, &old)
			repo := newAccountRepositoryWithSQL(f.tx.Client(), f.tx, nil)
			ctx := dbent.NewTxContext(f.ctx, f.tx)
			stale, err := repo.GetByID(ctx, parent)
			require.NoError(t, err)

			in := appadmin.ProxyBalanceInput{AccountIDs: []int64{parent}, ProxyIDs: []int64{target}, Mode: "rebalance"}
			p, err := svc.Preview(ctx, in)
			require.NoError(t, err)
			_, err = svc.Apply(ctx, in, p.PlanToken)
			require.NoError(t, err)
			switch edit {
			case "unrelated-parent-edit":
				stale.Name = "renamed"
				require.NoError(t, repo.UpdateWithAccountBillingSettings(ctx, stale, domain.AccountBillingSettingsUpdate{}))
				saved, err := repo.GetByID(ctx, parent)
				require.NoError(t, err)
				require.Equal(t, "renamed", saved.Name)
			case "delayed-shadow-propagation":
				// 旧的母账号写已提交，影子传播在均分后才开始，不能再用旧出口。
				require.NoError(t, appadmin.PropagateAccountProxyToShadows(ctx, repo, parent, &old))
			}
			f.checkBinding(t, parent, target, 0)
			f.checkBinding(t, child, target, 0)
		})
	}
}

func TestAccountProxyBalanceRespectsExplicitProxyIntent(t *testing.T) {
	for _, edit := range []string{"omitted", "clear", "replace"} {
		t.Run(edit, func(t *testing.T) {
			f := newProxyAutoAssignmentIntegrationFixture(t)
			repo := newAccountRepositoryWithSQL(f.tx.Client(), f.tx, nil)
			ctx := dbent.NewTxContext(f.ctx, f.tx)
			account := f.createParentAccount(t, "stale", nil)
			target := f.createProxy(t, "assigned")
			_, err := f.tx.ExecContext(ctx, `UPDATE accounts SET type = 'apikey' WHERE id = $1`, account)
			require.NoError(t, err)
			stale, err := repo.GetByID(ctx, account)
			require.NoError(t, err)
			require.Nil(t, stale.ProxyID)

			svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
			in := appadmin.ProxyBalanceInput{AccountIDs: []int64{account}, ProxyIDs: []int64{target}, Mode: "unbound"}
			preview, err := svc.Preview(ctx, in)
			require.NoError(t, err)
			_, err = svc.Apply(ctx, in, preview.PlanToken)
			require.NoError(t, err)
			// 更换出口后，计费探测已经写入新结果和费率。旧表单不得覆盖它们。
			_, err = f.tx.ExecContext(ctx, `UPDATE accounts SET rate_multiplier = 2,
				extra = '{"upstream_billing_probe_enabled":true,"upstream_billing_probe":{"status":"ok"}}'
				WHERE id = $1`, account)
			require.NoError(t, err)
			var intent *int64
			want := target
			switch edit {
			case "clear":
				want = 0
				intent = &want
			case "replace":
				want = f.createProxy(t, "replacement")
				intent = &want
			}
			require.NoError(t, appaccounts.UpdateAccountWithProxyIntent(ctx, repo, stale, intent))
			f.checkBinding(t, account, want, 0)
			if want == 0 {
				require.Nil(t, stale.ProxyID)
			} else {
				require.Equal(t, &want, stale.ProxyID)
			}
			saved, err := repo.GetByID(ctx, account)
			require.NoError(t, err)
			require.Equal(t, 2.0, *saved.RateMultiplier)
			_, hasSnapshot := saved.Extra["upstream_billing_probe"]
			require.Equal(t, edit == "omitted", hasSnapshot)
		})
	}
}

func TestAccountProxyBalanceRejectsExpiryBeforeWrite(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	target := f.createProxy(t, "expires")
	parent := f.createParentAccount(t, "parent", nil)
	err := f.repo.ApplyProxyBalance(f.ctx, []int64{parent}, []int64{target},
		func(_ *appadmin.ProxyBalanceSnapshot) (domain.ProxyBalancePlan, error) {
			// 在同一个测试事务内模拟规划后、落库前到期，不依赖实际等待。
			_, err := f.tx.ExecContext(f.ctx, `UPDATE proxies SET expires_at = statement_timestamp() WHERE id = $1`, target)
			return domain.ProxyBalancePlan{
				Changes: []domain.ProxyBalanceChange{{AccountID: parent, ProxyID: target}},
				Loads:   []domain.ProxyBalanceLoad{{ProxyID: target, After: 1}},
			}, err
		})
	require.ErrorIs(t, err, appadmin.ErrProxyBalanceStale)
	f.checkBinding(t, parent, 0, 0)
}

func TestAccountProxyBalanceChunksSchedulerEvents(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	target := f.createProxy(t, "pool")
	var raw []byte
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		WITH inserted AS (
			INSERT INTO accounts (name, platform, type) SELECT 'bulk-' || n, 'openai', 'oauth'
			FROM generate_series(1, $1::int) n RETURNING id
		) SELECT jsonb_agg(id ORDER BY id) FROM inserted`, []any{proxyOutboxAccountChunkSize + 1}, &raw))
	var ids []int64
	require.NoError(t, json.Unmarshal(raw, &ids))
	in := appadmin.ProxyBalanceInput{AccountIDs: ids, ProxyIDs: []int64{target}, Mode: "unbound"}
	p, err := svc.Preview(f.ctx, in)
	require.NoError(t, err)
	changed, err := svc.Apply(f.ctx, in, p.PlanToken)
	require.NoError(t, err)
	require.Equal(t, len(ids), changed)
	var chunks, total, largest int
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		SELECT COUNT(*), SUM(jsonb_array_length(payload->'account_ids')), MAX(jsonb_array_length(payload->'account_ids'))
		FROM scheduler_outbox WHERE event_type = $1 AND
			(payload->'account_ids' @> jsonb_build_array($2::bigint) OR payload->'account_ids' @> jsonb_build_array($3::bigint))`,
		[]any{domain.SchedulerOutboxEventAccountBulkChanged, ids[0], ids[len(ids)-1]}, &chunks, &total, &largest))
	require.Equal(t, 2, chunks)
	require.Equal(t, len(ids), total)
	require.Equal(t, proxyOutboxAccountChunkSize, largest)
}

func TestAccountProxyBalanceAtLimits(t *testing.T) {
	const accounts, proxies = 20_000, 2_000
	f := newProxyAutoAssignmentIntegrationFixture(t)
	svc := appadmin.NewAccountProxyBalanceService(f.repo, nil)
	// 先让连接缓存小批量的通用计划，再模拟批量导入；不能依赖全表统计已更新。
	_, err := f.tx.ExecContext(f.ctx, `SET LOCAL plan_cache_mode = force_generic_plan`)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `SET LOCAL statement_timeout = '30s'`)
	require.NoError(t, err)
	seed := f.createParentAccount(t, "warm-up", nil)
	seedProxy := f.createProxy(t, "warm-up")
	require.NoError(t, writeProxyBalance(f.ctx, f.tx, []int64{seedProxy}, domain.ProxyBalancePlan{
		Changes: []domain.ProxyBalanceChange{{AccountID: seed, ProxyID: seedProxy}},
		Loads:   []domain.ProxyBalanceLoad{{ProxyID: seedProxy, After: 1}},
	}))

	in := appadmin.ProxyBalanceInput{Mode: "rebalance"}
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		WITH parents AS (
			INSERT INTO accounts (name, platform, type)
			SELECT 'limit-account-' || n, 'openai', 'oauth' FROM generate_series(1, $1::int) n RETURNING id
		), pool AS (
			INSERT INTO proxies (name, protocol, host, port)
			SELECT 'limit-proxy-' || n, 'http', '127.0.0.1', 8000 + n FROM generate_series(1, $2::int) n RETURNING id
		)
		SELECT ARRAY(SELECT id FROM parents), ARRAY(SELECT id FROM pool)`,
		[]any{accounts, proxies}, pgsql.Array(&in.AccountIDs), pgsql.Array(&in.ProxyIDs)))
	require.Len(t, in.AccountIDs, accounts)
	require.Len(t, in.ProxyIDs, proxies)
	_, err = f.tx.ExecContext(f.ctx, `
		INSERT INTO accounts (name, platform, type, parent_account_id, quota_dimension)
		SELECT 'limit-shadow-' || id, 'openai', 'oauth', id, 'spark'
		FROM unnest($1::bigint[]) AS parent(id)`, pgsql.Array(in.AccountIDs))
	require.NoError(t, err)

	start := time.Now()
	preview, err := svc.Preview(f.ctx, in)
	require.NoError(t, err)
	require.Equal(t, accounts, preview.Changed)
	require.Len(t, preview.Loads, proxies)
	t.Logf("preview: %s", time.Since(start))
	start = time.Now()
	changed, err := svc.Apply(f.ctx, in, preview.PlanToken)
	require.NoError(t, err)
	require.Equal(t, accounts, changed)
	t.Logf("apply: %s", time.Since(start))

	// 在相同的通用计划和超时限制下按主键独立核对，不在每一行反复遍历 2 万个 ID。
	start = time.Now()
	var balanced int
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		SELECT COUNT(*) FROM (
			SELECT a.proxy_id FROM unnest($1::bigint[]) AS selected(id)
			JOIN accounts a ON a.id = selected.id
			JOIN unnest($2::bigint[]) AS pool(id) ON pool.id = a.proxy_id
			GROUP BY a.proxy_id HAVING COUNT(*) = $3
		) loads`, []any{pgsql.Array(in.AccountIDs), pgsql.Array(in.ProxyIDs), accounts / proxies}, &balanced))
	require.Equal(t, proxies, balanced)
	var synced int
	require.NoError(t, scanSingleRow(f.ctx, f.tx, `
		SELECT COUNT(*) FROM unnest($1::bigint[]) AS selected(id)
		JOIN accounts parent ON parent.id = selected.id
		JOIN accounts child ON child.parent_account_id = parent.id AND child.proxy_id = parent.proxy_id
		WHERE child.deleted_at IS NULL AND parent.deleted_at IS NULL`,
		[]any{pgsql.Array(in.AccountIDs)}, &synced))
	require.Equal(t, accounts, synced)
	f.checkBinding(t, seed, seedProxy, 0)
	t.Logf("verify: %s", time.Since(start))
	start = time.Now()
	next, err := svc.Preview(f.ctx, in)
	require.NoError(t, err)
	require.Zero(t, next.Changed)
	require.Equal(t, accounts, next.Unchanged)
	t.Logf("second preview: %s", time.Since(start))
}
