//go:build unit

package domain

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProxyBalanceUnboundProtectsExistingAssignments(t *testing.T) {
	accounts := []ProxyBalanceAccount{
		{ID: 10, ProxyID: 2}, {ID: 9, ProxyID: 99},
		{ID: 8, FallbackOriginID: 9}, {ID: 7, ParentID: 8},
		{ID: 6}, {ID: 5}, {ID: 4}, {ID: 3},
	}
	loads := []ProxyBalanceLoad{{ProxyID: 3}, {ProxyID: 2, Before: 2}, {ProxyID: 1, Before: 8}}
	got, err := PlanProxyBalance(accounts, loads, false)
	require.NoError(t, err)
	require.Equal(t, 3, got.SkippedBound)
	require.Equal(t, 1, got.SkippedShadows)
	require.Zero(t, got.ClearedFallbacks)
	require.Equal(t, []ProxyBalanceChange{
		{AccountID: 3, ProxyID: 3}, {AccountID: 4, ProxyID: 3},
		{AccountID: 5, ProxyID: 2}, {AccountID: 6, ProxyID: 3},
	}, got.Changes)
	require.Equal(t, []ProxyBalanceLoad{
		{ProxyID: 1, Before: 8, After: 8},
		{ProxyID: 2, Before: 2, After: 3},
		{ProxyID: 3, Before: 0, After: 3},
	}, got.Loads)
}

func TestProxyBalanceProtectsExplicitRoutesUntilRebalance(t *testing.T) {
	accounts := []ProxyBalanceAccount{
		{ID: 1, EgressMode: "direct"},
		{ID: 2, EgressMode: "ipv6_pool"},
		{ID: 3, EgressMode: "inherit", BindingID: 8, BindingVersion: 2},
		{ID: 4, EgressMode: "inherit"},
		{ID: 5, EgressMode: "external_proxy"},
		{ID: 6, EgressMode: "direct", ProxyID: 10},
	}
	loads := []ProxyBalanceLoad{{ProxyID: 10, Before: 1}}
	plan, err := PlanProxyBalance(accounts, loads, false)
	require.NoError(t, err)
	require.Equal(t, 4, plan.SkippedBound)
	require.Zero(t, plan.OverriddenEgress)
	require.Equal(t, []ProxyBalanceChange{{AccountID: 4, ProxyID: 10}, {AccountID: 5, ProxyID: 10}}, plan.Changes)

	plan, err = PlanProxyBalance(accounts, loads, true)
	require.NoError(t, err)
	require.Equal(t, 3, plan.OverriddenEgress)
	require.Equal(t, 1, plan.Unchanged)
	require.Len(t, plan.Changes, 5)
}

func TestProxyBalanceRebalancesOnlySelectedParents(t *testing.T) {
	accounts := []ProxyBalanceAccount{
		{ID: 5, ProxyID: 10}, {ID: 7}, {ID: 2, ProxyID: 99},
		{ID: 1, ProxyID: 10}, {ID: 6, ParentID: 5, ProxyID: 10}, {ID: 8, FallbackOriginID: 30},
	}
	loads := []ProxyBalanceLoad{{ProxyID: 30}, {ProxyID: 10, Before: 4}, {ProxyID: 20, Before: 1}}
	originalAccounts, originalLoads := slices.Clone(accounts), slices.Clone(loads)
	got, err := PlanProxyBalance(accounts, loads, true)
	require.NoError(t, err)
	require.Equal(t, originalAccounts, accounts)
	require.Equal(t, originalLoads, loads)
	require.Equal(t, 1, got.Unchanged)
	require.Equal(t, 1, got.SkippedShadows)
	require.Equal(t, 1, got.ClearedFallbacks)
	require.Equal(t, []ProxyBalanceChange{
		{AccountID: 2, ProxyID: 30}, {AccountID: 5, ProxyID: 20},
		{AccountID: 7, ProxyID: 30}, {AccountID: 8, ProxyID: 20},
	}, got.Changes)
	require.Equal(t, []ProxyBalanceLoad{
		{ProxyID: 10, Before: 4, After: 3},
		{ProxyID: 20, Before: 1, After: 3},
		{ProxyID: 30, Before: 0, After: 2},
	}, got.Loads)

	slices.Reverse(accounts)
	slices.Reverse(loads)
	shuffled, err := PlanProxyBalance(accounts, loads, true)
	require.NoError(t, err)
	require.Equal(t, got, shuffled)

	for _, change := range got.Changes {
		for i := range accounts {
			if accounts[i].ID == change.AccountID {
				accounts[i].ProxyID = change.ProxyID
				accounts[i].FallbackOriginID = 0
			}
		}
	}
	for i, load := range got.Loads {
		loads[i] = ProxyBalanceLoad{ProxyID: load.ProxyID, Before: load.After}
	}
	again, err := PlanProxyBalance(accounts, loads, true)
	require.NoError(t, err)
	require.Empty(t, again.Changes)
	require.Equal(t, 5, again.Unchanged)
}

func TestProxyBalancePrefersExistingBindingsOnTies(t *testing.T) {
	loads := []ProxyBalanceLoad{{ProxyID: 1}, {ProxyID: 2}, {ProxyID: 3, Before: 1}}
	got, err := PlanProxyBalance([]ProxyBalanceAccount{{ID: 1}, {ID: 2, ProxyID: 3}}, loads, true)
	require.NoError(t, err)
	require.Equal(t, 1, got.Unchanged)
	require.Equal(t, []ProxyBalanceChange{{AccountID: 1, ProxyID: 1}}, got.Changes)

	// 回退出口恰好也是目标时，仍需清理回退标记。
	got, err = PlanProxyBalance([]ProxyBalanceAccount{{ID: 1, ProxyID: 3, FallbackOriginID: 9}}, loads, true)
	require.NoError(t, err)
	require.Equal(t, 1, got.ClearedFallbacks)
	require.Zero(t, got.Unchanged)
	require.Equal(t, []ProxyBalanceChange{{AccountID: 1, ProxyID: 3}}, got.Changes)

	// 只保留一个绑定时，优先保留无需任何写入的账号。
	loads[2].Before = 2
	got, err = PlanProxyBalance([]ProxyBalanceAccount{
		{ID: 1, ProxyID: 3, FallbackOriginID: 9}, {ID: 2, ProxyID: 3},
	}, loads, true)
	require.NoError(t, err)
	require.Equal(t, 1, got.ClearedFallbacks)
	require.Equal(t, 1, got.Unchanged)
	require.Equal(t, []ProxyBalanceChange{{AccountID: 1, ProxyID: 1}}, got.Changes)

	// 两个代理都能保留绑定，但只剩一个名额时，优先免写而非保留回退。
	loads = []ProxyBalanceLoad{{ProxyID: 1, Before: 2}, {ProxyID: 2, Before: 2}, {ProxyID: 3}}
	got, err = PlanProxyBalance([]ProxyBalanceAccount{
		{ID: 1, ProxyID: 1, FallbackOriginID: 9}, {ID: 2, ProxyID: 2},
		{ID: 3, ProxyID: 1}, {ID: 4, ProxyID: 2},
	}, loads, true)
	require.NoError(t, err)
	require.Equal(t, 3, got.Unchanged)
	require.Equal(t, []ProxyBalanceChange{{AccountID: 1, ProxyID: 3}}, got.Changes)
}

func TestProxyBalanceSkipsAll(t *testing.T) {
	got, err := PlanProxyBalance([]ProxyBalanceAccount{
		{ID: 1, ProxyID: 2}, {ID: 3, ParentID: 1, ProxyID: 2},
	}, []ProxyBalanceLoad{{ProxyID: 2, Before: 1}}, false)
	require.NoError(t, err)
	require.Empty(t, got.Changes)
	require.Equal(t, 1, got.SkippedBound)
	require.Equal(t, 1, got.SkippedShadows)
	require.Equal(t, []ProxyBalanceLoad{{ProxyID: 2, Before: 1, After: 1}}, got.Loads)
}

func TestProxyBalanceMatchesExhaustiveMinimum(t *testing.T) {
	// 三个账号、三个代理：枚举每种初始绑定和全部去向，独立核对先均衡、后少迁移。
	// 总负载相同时，负载平方和越小越均衡；回退标记的清理本身不算迁移。
	for _, fixed := range [][3]int64{{0, 0, 0}, {0, 1, 2}, {8, 1, 0}} {
		for initial := int64(0); initial < 4*4*4; initial++ {
			original := [3]int64{initial % 4, initial / 4 % 4, initial / 16}
			accounts := make([]ProxyBalanceAccount, 3)
			loads := make([]ProxyBalanceLoad, 3)
			for i, count := range fixed {
				loads[i] = ProxyBalanceLoad{ProxyID: int64(i + 1), Before: count}
			}
			for i, id := range original {
				accounts[i] = ProxyBalanceAccount{ID: int64(i + 1), ProxyID: id}
				if id > 0 {
					loads[id-1].Before++
				}
			}
			accounts[0].FallbackOriginID = 9
			plan, err := PlanProxyBalance(accounts, loads, true)
			require.NoError(t, err)
			actual := original
			for _, change := range plan.Changes {
				actual[change.AccountID-1] = change.ProxyID
			}
			// 预览负载必须等于未选账号底数加上计划执行后的实际绑定。
			finalLoads := fixed
			for _, id := range actual {
				finalLoads[id-1]++
			}
			for _, load := range plan.Loads {
				require.Equal(t, finalLoads[load.ProxyID-1], load.After)
			}
			score := func(targets [3]int64) (int64, int) {
				final, moves := fixed, 0
				for i, id := range targets {
					final[id-1]++
					if id != original[i] {
						moves++
					}
				}
				return final[0]*final[0] + final[1]*final[1] + final[2]*final[2], moves
			}
			balance, moves := score(actual)
			for choice := int64(0); choice < 3*3*3; choice++ {
				other := [3]int64{choice%3 + 1, choice/3%3 + 1, choice/9 + 1}
				b, m := score(other)
				if b < balance || (b == balance && m < moves) {
					t.Fatalf("fixed=%v original=%v: %v is better than %v", fixed, original, other, actual)
				}
			}
		}
	}
}

func TestProxyBalanceRejectsInvalidSnapshots(t *testing.T) {
	accounts := []ProxyBalanceAccount{{ID: 1}}
	loads := []ProxyBalanceLoad{{ProxyID: 1}}
	for _, tc := range []struct {
		name     string
		accounts []ProxyBalanceAccount
		loads    []ProxyBalanceLoad
	}{
		{"empty accounts", nil, loads},
		{"empty pool", accounts, nil},
		{"invalid proxy", accounts, []ProxyBalanceLoad{{ProxyID: 0}}},
		{"duplicate proxy", accounts, []ProxyBalanceLoad{{ProxyID: 1}, {ProxyID: 1}}},
		{"invalid account", []ProxyBalanceAccount{{ID: 0}}, loads},
		{"duplicate account", []ProxyBalanceAccount{{ID: 3}, {ID: 3}}, loads},
		{"negative binding", []ProxyBalanceAccount{{ID: 3, ProxyID: -1}}, loads},
		{"negative count", accounts, []ProxyBalanceLoad{{ProxyID: 1, Before: -1}}},
		{"inconsistent count", []ProxyBalanceAccount{{ID: 3, ProxyID: 1}}, loads},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanProxyBalance(tc.accounts, tc.loads, true)
			require.Error(t, err)
			require.Empty(t, plan)
		})
	}
}
