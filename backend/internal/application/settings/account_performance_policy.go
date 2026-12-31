package settings

import (
	"fmt"
	"math"

	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// AccountPerformanceRange 区分未设限和明确的 0；百分比阈值使用 0..100。
type AccountPerformanceRange struct {
	Min *float64 `json:"min"`
	Max *float64 `json:"max"`
}

// AccountPerformancePolicy 存在原巡检设置内，巡检、自动停调、调度加权分别显式开启。
type AccountPerformancePolicy struct {
	WindowMinutes       int                     `json:"window_minutes"`
	MinSamples          int                     `json:"min_samples"`
	Enabled             bool                    `json:"enabled"`
	AutoDisable         bool                    `json:"auto_disable"`
	TPS                 AccountPerformanceRange `json:"tps"`
	TTFTMs              AccountPerformanceRange `json:"ttft_ms"`
	CachePercent        AccountPerformanceRange `json:"cache_percent"`
	QualityErrorPercent AccountPerformanceRange `json:"quality_error_percent"`
	HTTPErrorPercent    AccountPerformanceRange `json:"http_error_percent"`
	WSDisconnectPercent AccountPerformanceRange `json:"ws_disconnect_percent"`
	SchedulingEnabled   bool                    `json:"scheduling_enabled"`
	TPSWeight           float64                 `json:"tps_weight"`
	TTFTWeight          float64                 `json:"ttft_weight"`
	CacheWeight         float64                 `json:"cache_weight"`
	QualityWeight       float64                 `json:"quality_weight"`
	HTTPErrorWeight     float64                 `json:"http_error_weight"`
	WSDisconnectWeight  float64                 `json:"ws_disconnect_weight"`
	TargetTPS           float64                 `json:"target_tps"`
	TargetTTFTMs        float64                 `json:"target_ttft_ms"`
}

func DefaultAccountPerformancePolicy() *AccountPerformancePolicy {
	return &AccountPerformancePolicy{WindowMinutes: 60, MinSamples: 5, TargetTPS: 30, TargetTTFTMs: 10000}
}

func (p AccountPerformancePolicy) Validate() error {
	invalid := func(field string) error {
		return infraerrors.BadRequest("INVALID_ACCOUNT_PERFORMANCE_POLICY", fmt.Sprintf("invalid performance.%s", field))
	}
	if p.WindowMinutes < 1 || p.WindowMinutes > 1440 {
		return invalid("window_minutes")
	}
	if p.MinSamples < 1 || p.MinSamples > 10000 {
		return invalid("min_samples")
	}
	anyBound := false
	for _, metric := range []struct {
		name    string
		bounds  AccountPerformanceRange
		percent bool
	}{
		{"tps", p.TPS, false}, {"ttft_ms", p.TTFTMs, false}, {"cache_percent", p.CachePercent, true},
		{"quality_error_percent", p.QualityErrorPercent, true}, {"http_error_percent", p.HTTPErrorPercent, true},
		{"ws_disconnect_percent", p.WSDisconnectPercent, true},
	} {
		lo, hi := metric.bounds.Min, metric.bounds.Max
		for _, v := range []*float64{lo, hi} {
			if v == nil {
				continue
			}
			if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || (metric.percent && *v > 100) {
				return invalid(metric.name)
			}
			anyBound = true
		}
		if lo != nil && hi != nil && *lo > *hi {
			return invalid(metric.name)
		}
	}
	if p.Enabled && !anyBound {
		return invalid("thresholds")
	}
	total := 0.0
	for _, w := range []float64{p.TPSWeight, p.TTFTWeight, p.CacheWeight, p.QualityWeight, p.HTTPErrorWeight, p.WSDisconnectWeight} {
		if !(w >= 0 && w <= 100) {
			return invalid("weights")
		}
		total += w
	}
	if p.SchedulingEnabled && total == 0 {
		return invalid("weights")
	}
	if !(p.TargetTPS > 0 && p.TargetTTFTMs > 0) || math.IsInf(p.TargetTPS, 0) || math.IsInf(p.TargetTTFTMs, 0) {
		return invalid("targets")
	}
	return nil
}
