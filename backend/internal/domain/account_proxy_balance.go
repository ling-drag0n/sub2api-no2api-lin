package domain

import (
	"cmp"
	"container/heap"
	"errors"
	"slices"
	"time"

	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
)

// IsBalanceCandidate 用服务端时间筛选候选；预览和提交时仍按数据库中的最新状态判断。
func (p *Proxy) IsBalanceCandidate(now time.Time) bool {
	return p.IsActive() && !p.IsExpired(now) &&
		(p.HealthStatus == ProxyHealthHealthy || p.HealthStatus == ProxyHealthUnknown)
}

// ProxyBalanceAccount 仅保留规划所需的绑定关系；关联 ID 为 0 表示未设置。
type ProxyBalanceAccount struct {
	ID, ParentID, ProxyID, FallbackOriginID int64
	EgressMode                              platformegress.Mode
	BindingID, BindingVersion               int64
}

// 按 Account.EgressRoute 的优先级，已有 proxy_id 时直连/IPv6 并非当前出口。
func (a ProxyBalanceAccount) hasNonProxyRoute() bool {
	if a.ProxyID != 0 {
		return false
	}
	switch a.EgressMode {
	case platformegress.ModeDirect, platformegress.ModeIPv6Pool:
		return true
	case "", platformegress.ModeInherit:
		return a.BindingID > 0
	default:
		return false
	}
}

// ProxyBalanceLoad 按未删除的主账号计数，Before 包含本次选中的账号。
type ProxyBalanceLoad struct {
	ProxyID int64 `json:"proxy_id"`
	Before  int64 `json:"before"`
	After   int64 `json:"after"`
}

type ProxyBalanceChange struct {
	AccountID, ProxyID int64
}

type ProxyBalancePlan struct {
	Changes          []ProxyBalanceChange
	Loads            []ProxyBalanceLoad
	SkippedBound     int
	SkippedShadows   int
	Unchanged        int
	ClearedFallbacks int
	OverriddenEgress int
}

// PlanProxyBalance 只移动勾选的主账号。先为原绑定预留名额，再按账号 ID 稳定分配空位，
// 避免低 ID 的新账号抢占本可以原地保留的绑定。
func PlanProxyBalance(accounts []ProxyBalanceAccount, loads []ProxyBalanceLoad, rebalance bool) (ProxyBalancePlan, error) {
	if len(accounts) == 0 || len(loads) == 0 {
		return ProxyBalancePlan{}, errors.New("proxy balancing requires accounts and proxies")
	}
	plan := ProxyBalancePlan{Loads: slices.Clone(loads)}
	slices.SortFunc(plan.Loads, func(a, b ProxyBalanceLoad) int { return cmp.Compare(a.ProxyID, b.ProxyID) })
	pool := make(map[int64]*proxyBalanceSlot, len(loads))
	queue := make(proxyBalanceHeap, len(loads))
	for i := range plan.Loads {
		load := &plan.Loads[i]
		if load.ProxyID <= 0 || load.Before < 0 || pool[load.ProxyID] != nil {
			return ProxyBalancePlan{}, errors.New("invalid or duplicate proxy load")
		}
		load.After = load.Before
		slot := &proxyBalanceSlot{ProxyBalanceLoad: load}
		pool[load.ProxyID], queue[i] = slot, slot
	}

	sorted := slices.Clone(accounts)
	slices.SortFunc(sorted, func(a, b ProxyBalanceAccount) int { return cmp.Compare(a.ID, b.ID) })
	eligible := sorted[:0]
	var lastID int64
	for _, account := range sorted {
		if account.ID <= lastID || account.ParentID < 0 || account.ProxyID < 0 || account.FallbackOriginID < 0 {
			return ProxyBalancePlan{}, errors.New("invalid or duplicate account binding")
		}
		lastID = account.ID
		if account.ParentID != 0 {
			plan.SkippedShadows++
			continue
		}
		// 直连回退仍有待恢复的绑定，显式直连和 IPv6 也不是待分配的空白出口。
		otherRoute := account.hasNonProxyRoute()
		if !rebalance && (account.ProxyID != 0 || account.FallbackOriginID != 0 || otherRoute) {
			plan.SkippedBound++
			continue
		}
		if otherRoute {
			plan.OverriddenEgress++
		}
		eligible = append(eligible, account)
		if slot := pool[account.ProxyID]; slot != nil {
			slot.After--
			if slot.After < 0 {
				return ProxyBalancePlan{}, errors.New("proxy load is less than its selected account count")
			}
			if account.FallbackOriginID == 0 {
				slot.stable++
			}
		}
	}

	// 此时 After 只含不可移动的底数。低于 Before 时，多给一个名额就能少迁一个账号。
	heap.Init(&queue)
	vacancies := make([]int64, 0, len(eligible))
	for range eligible {
		next := queue[0]
		if next.After < next.Before {
			next.keep++
		} else {
			vacancies = append(vacancies, next.ProxyID)
		}
		next.After++
		heap.Fix(&queue, 0)
	}

	for _, account := range eligible {
		target := account.ProxyID
		slot := pool[target]
		// 同一代理上优先保留不需要清理回退标记的账号，减少实际写入。
		if slot != nil && account.FallbackOriginID == 0 && slot.keep > 0 {
			slot.keep--
			slot.stable--
			plan.Unchanged++
			continue
		}
		if slot != nil && slot.keep > slot.stable {
			slot.keep--
		} else {
			target, vacancies = vacancies[0], vacancies[1:]
		}
		if account.FallbackOriginID != 0 {
			plan.ClearedFallbacks++
		}
		plan.Changes = append(plan.Changes, ProxyBalanceChange{AccountID: account.ID, ProxyID: target})
	}
	return plan, nil
}

type proxyBalanceSlot struct {
	*ProxyBalanceLoad
	stable int // 剩余无需清理回退标记的原绑定
	keep   int // 剩余留给原绑定的名额
}

type proxyBalanceHeap []*proxyBalanceSlot

func (h proxyBalanceHeap) Len() int      { return len(h) }
func (h proxyBalanceHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h proxyBalanceHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.After != b.After {
		return a.After < b.After
	}
	if canKeepA, canKeepB := a.After < a.Before, b.After < b.Before; canKeepA != canKeepB {
		return canKeepA
	}
	if noWriteA, noWriteB := a.keep < a.stable, b.keep < b.stable; noWriteA != noWriteB {
		return noWriteA
	}
	return a.ProxyID < b.ProxyID
}

func (h *proxyBalanceHeap) Push(x any) {
	slot, ok := x.(*proxyBalanceSlot)
	if !ok {
		panic("proxyBalanceHeap: invalid element type")
	}
	*h = append(*h, slot)
}

func (h *proxyBalanceHeap) Pop() any {
	last := len(*h) - 1
	slot := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return slot
}
