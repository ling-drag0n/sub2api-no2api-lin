package protocol

import (
	"math"
	"testing"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAccountPerformanceScoreFactors(t *testing.T) {
	policy := appsettings.AccountPerformancePolicy{
		SchedulingEnabled: true, WindowMinutes: 60, MinSamples: 4,
		TPSWeight: 4, TTFTWeight: 8, CacheWeight: 12, QualityWeight: 16,
		HTTPErrorWeight: 20, WSDisconnectWeight: 24, TargetTPS: 30, TargetTTFTMs: 3000,
	}
	tps, ttft, cache := 90.0, 1000.0, 0.75
	stats := usagestats.AccountPerformanceStats{
		WindowMinutes: 60, AvgTPS: &tps, TPSSamples: 4, AvgTTFTMs: &ttft, TTFTSamples: 5,
		AvgCacheHitRate: &cache, CacheSamples: 4,
		QualityWindow: usagestats.AccountPerformanceQuality{Wrong: 1, Total: 4},
		Transport:     usagestats.AccountTransportStats{HTTPResponses: 4, HTTPErrors: 1, WSTurns: 4, WSDisconnects: 1},
	}
	// 六项因子均为 0.75：每项只贡献自己权重的 1/4。
	require.InDelta(t, 21, accountPerformanceDelta(policy, &stats), 1e-10)
	stats.Stale = true
	require.Zero(t, accountPerformanceDelta(policy, &stats))
	stats.Stale = false
	policy.MinSamples = 5
	require.InDelta(t, 2, accountPerformanceDelta(policy, &stats), 1e-10)
	policy.MinSamples = 4
	policy.SchedulingEnabled = false
	require.Zero(t, accountPerformanceDelta(policy, &stats))
	policy.SchedulingEnabled = true
	policy.WindowMinutes = 30
	require.Zero(t, accountPerformanceDelta(policy, &stats))
	policy.WindowMinutes = 60
	require.Zero(t, accountPerformanceDelta(policy, nil))
	require.Zero(t, accountPerformanceDelta(policy, &usagestats.AccountPerformanceStats{WindowMinutes: 60}))

	tps, ttft, cache = math.Inf(1), math.NaN(), 1.1
	stats.QualityWindow.Wrong = -1
	stats.Transport.HTTPErrors = 5
	stats.Transport.WSDisconnects = -1
	require.Zero(t, accountPerformanceDelta(policy, &stats))
	cache = 0
	require.Equal(t, -6.0, accountPerformanceDelta(policy, &stats))
	for _, bad := range []float64{0, -1, 101, math.NaN(), math.Inf(1)} {
		policy.CacheWeight = bad
		require.Zero(t, accountPerformanceDelta(policy, &stats))
	}
}

func TestAccountPerformanceScoreSnapshot(t *testing.T) {
	before := accountPerformanceScores.Load()
	t.Cleanup(func() { accountPerformanceScores.Store(before) })
	now := time.Unix(1800000000, 0)
	policy := appsettings.AccountPerformancePolicy{SchedulingEnabled: true, WindowMinutes: 60, MinSamples: 2, CacheWeight: 10}
	cache := 0.8
	observed := now.Add(-time.Second)
	row := usagestats.AccountPerformanceStats{WindowMinutes: 60, CapturedAt: observed, CacheSamples: 2, AvgCacheHitRate: &cache}
	rows := map[int64]*usagestats.AccountPerformanceStats{7: &row, 8: nil}
	var scores AccountPerformanceScoreBuilder
	publish := func() {
		scores.AddPage(policy, rows, now)
		scores.Publish()
	}
	publish()
	first := LoadAccountPerformanceScores()
	cache = 0.2
	require.InDelta(t, 3, AccountPerformanceScoreDelta(7, now), 1e-10)
	require.Zero(t, AccountPerformanceScoreDelta(8, now))
	require.Zero(t, AccountPerformanceScoreDelta(9, now))
	require.Zero(t, AccountPerformanceScoreDelta(7, observed.Add(-time.Second)))
	require.Zero(t, AccountPerformanceScoreDelta(7, observed.Add(90*time.Second)))
	publish()
	require.InDelta(t, -3, AccountPerformanceScoreDelta(7, now), 1e-10)
	require.InDelta(t, 3, first.Delta(7, now), 1e-10)
	policy.SchedulingEnabled = false
	publish()
	require.Zero(t, AccountPerformanceScoreDelta(7, now))
	policy.SchedulingEnabled = true
	for _, captured := range []time.Time{now.Add(time.Second), now.Add(-90 * time.Second), {}} {
		row.CapturedAt = captured
		publish()
		require.Zero(t, AccountPerformanceScoreDelta(7, now.Add(2*time.Second)))
	}
	row.CapturedAt = now
	scores.AddPage(policy, rows, now)
	scores.AddPage(policy, map[int64]*usagestats.AccountPerformanceStats{9: &row}, now)
	require.Nil(t, LoadAccountPerformanceScores())
	scores.Publish()
	require.Len(t, LoadAccountPerformanceScores().entries, 2)
	scores.Publish()
	require.Nil(t, LoadAccountPerformanceScores())
}
