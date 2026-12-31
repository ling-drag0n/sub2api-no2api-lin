package protocol

import (
	"math"
	"sync/atomic"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

const accountPerformanceScoreTTL = 90 * time.Second

type accountPerformanceScore struct {
	capturedAt time.Time
	delta      float64
}

// AccountPerformanceScores 只读调度快照，不持有原始统计、账号或页面缓存。
type AccountPerformanceScores struct {
	entries map[int64]accountPerformanceScore
}

var accountPerformanceScores atomic.Pointer[AccountPerformanceScores]

// AccountPerformanceScoreBuilder 由刷新任务独占，每页只保留非零增量。
// 全部页读取成功后一次发布，避免大账号池在分页切换时交替丢失权重。
type AccountPerformanceScoreBuilder struct {
	entries map[int64]accountPerformanceScore
}

func (b *AccountPerformanceScoreBuilder) AddPage(policy appsettings.AccountPerformancePolicy, stats map[int64]*usagestats.AccountPerformanceStats, now time.Time) {
	if !policy.SchedulingEnabled || len(stats) == 0 {
		return
	}
	for id, row := range stats {
		if id <= 0 || row == nil || !freshPerformanceEvidence(row.CapturedAt, now) {
			continue
		}
		if delta := accountPerformanceDelta(policy, row); delta != 0 {
			if b.entries == nil {
				b.entries = make(map[int64]accountPerformanceScore, len(stats))
			}
			b.entries[id] = accountPerformanceScore{capturedAt: row.CapturedAt, delta: delta}
		}
	}
}

func (b *AccountPerformanceScoreBuilder) Publish() {
	if len(b.entries) == 0 {
		ClearAccountPerformanceScores()
		return
	}
	accountPerformanceScores.Store(&AccountPerformanceScores{entries: b.entries})
	b.entries = nil
}

func ClearAccountPerformanceScores() {
	accountPerformanceScores.Store(nil)
}

// LoadAccountPerformanceScores 每轮候选排序只取一次，避免混用两次刷新的证据。
func LoadAccountPerformanceScores() *AccountPerformanceScores {
	return accountPerformanceScores.Load()
}

func AccountPerformanceScoreDelta(accountID int64, now time.Time) float64 {
	return LoadAccountPerformanceScores().Delta(accountID, now)
}

func (s *AccountPerformanceScores) Delta(accountID int64, now time.Time) float64 {
	if s == nil {
		return 0
	}
	entry, ok := s.entries[accountID]
	if !ok || !freshPerformanceEvidence(entry.capturedAt, now) {
		return 0
	}
	return entry.delta
}

func freshPerformanceEvidence(capturedAt, now time.Time) bool {
	age := now.Sub(capturedAt)
	return !capturedAt.IsZero() && age >= 0 && age < accountPerformanceScoreTTL
}

// 新因子以 0.5 为中点，仅对 Lin 原有基础分做加减；缺失、不足和无效样本均为零增量。
func accountPerformanceDelta(policy appsettings.AccountPerformancePolicy, row *usagestats.AccountPerformanceStats) float64 {
	if !policy.SchedulingEnabled || row == nil || row.Stale || policy.WindowMinutes < 1 ||
		policy.WindowMinutes > 1440 || row.WindowMinutes != policy.WindowMinutes ||
		policy.MinSamples < 1 || policy.MinSamples > 10000 {
		return 0
	}
	minimum := int64(policy.MinSamples)
	weighted := func(weight, factor float64) float64 {
		if !(weight > 0 && weight <= 100 && factor >= 0 && factor <= 1) {
			return 0
		}
		return weight * (factor - 0.5)
	}
	success := func(weight float64, failures, total int64) float64 {
		if total < minimum || failures < 0 || failures > total {
			return 0
		}
		return weighted(weight, 1-float64(failures)/float64(total))
	}
	valid := func(value *float64, samples int64, target float64) bool {
		return samples >= minimum && value != nil && *value >= 0 && !math.IsInf(*value, 0) &&
			target > 0 && !math.IsInf(target, 0)
	}
	var delta float64
	if valid(row.AvgTPS, row.TPSSamples, policy.TargetTPS) {
		delta += weighted(policy.TPSWeight, *row.AvgTPS/(*row.AvgTPS+policy.TargetTPS))
	}
	if valid(row.AvgTTFTMs, row.TTFTSamples, policy.TargetTTFTMs) {
		delta += weighted(policy.TTFTWeight, policy.TargetTTFTMs/(*row.AvgTTFTMs+policy.TargetTTFTMs))
	}
	if row.CacheSamples >= minimum && row.AvgCacheHitRate != nil {
		delta += weighted(policy.CacheWeight, *row.AvgCacheHitRate)
	}
	delta += success(policy.QualityWeight, int64(row.QualityWindow.Wrong), int64(row.QualityWindow.Total))
	delta += success(policy.HTTPErrorWeight, row.Transport.HTTPErrors, row.Transport.HTTPResponses)
	delta += success(policy.WSDisconnectWeight, row.Transport.WSDisconnects, row.Transport.WSTurns)
	return delta
}
