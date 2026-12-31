package usagestats

import "time"

// AccountStats 账号使用统计
//
// cost: 账号口径费用（使用 total_cost * account_rate_multiplier）
// standard_cost: 标准费用（使用 total_cost，不含倍率）
// user_cost: 用户/API Key 口径费用（使用 actual_cost，受分组倍率影响）
type AccountStats struct {
	Requests       int64   `json:"requests"`
	Tokens         int64   `json:"tokens"`
	Cost           float64 `json:"cost"`
	StandardCost   float64 `json:"standard_cost"`
	UserCost       float64 `json:"user_cost"`
	UpstreamErrors int64   `json:"upstream_errors"`
}

// AccountHourlyUsageStats summarizes one account over a recent rolling window.
// SuccessRate is a ratio in [0, 1], matching the Ops dashboard SLA convention.
type AccountHourlyUsageStats struct {
	TotalRequests       int64    `json:"total_requests"`
	SuccessfulRequests  int64    `json:"successful_requests"`
	SuccessRate         float64  `json:"success_rate"`
	AvgFirstTokenMs     *float64 `json:"avg_first_token_ms"`
	InputTokens         int64    `json:"input_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheHitRate        *float64 `json:"cache_hit_rate,omitempty"`
	Error4xx            int64    `json:"error_4xx"`
	Error5xx            int64    `json:"error_5xx"`

	Performance *AccountPerformanceStats `json:"performance,omitempty"`
	Health      *AccountHealthStats      `json:"-"`
}

// AccountPerformanceStats 描述窗口内的聚合值。展示和决策分别查询，禁止共用快照。
type AccountPerformanceStats struct {
	SchedulerDelta  float64                   `json:"scheduler_delta,omitempty"`
	CapturedAt      time.Time                 `json:"captured_at"`
	WindowMinutes   int                       `json:"window_minutes"`
	Stale           bool                      `json:"stale,omitempty"`
	AvgTPS          *float64                  `json:"avg_tps"`
	TPSSamples      int64                     `json:"tps_samples"`
	AvgTTFTMs       *float64                  `json:"avg_ttft_ms"`
	P25TTFTMs       *float64                  `json:"p25_ttft_ms"`
	TTFTSamples     int64                     `json:"ttft_samples"`
	AvgCacheHitRate *float64                  `json:"avg_cache_hit_rate"`
	P95CacheHitRate *float64                  `json:"p95_cache_hit_rate"`
	CacheSamples    int64                     `json:"cache_samples"`
	Quality30m      AccountPerformanceQuality `json:"quality_30m"`
	Quality60m      AccountPerformanceQuality `json:"quality_60m"`
	Quality180m     AccountPerformanceQuality `json:"quality_180m"`
	QualityWindow   AccountPerformanceQuality `json:"quality_window"`
	Transport       AccountTransportStats     `json:"transport"`
}

// AccountPerformanceQuality 只统计已留存的明确答题结果，不包含探针运行错误。
type AccountPerformanceQuality struct {
	Wrong int `json:"wrong"`
	Total int `json:"total"`
}

// AccountHealthStats is the independent failure metric used by account
// inspection. It intentionally does not alter the dashboard's raw usage
// counters above.
type AccountHealthStats struct {
	SuccessfulRequests int64    `json:"successful_requests"`
	FailedRequests     int64    `json:"failed_requests"`
	AvgFirstTokenMs    *float64 `json:"avg_first_token_ms,omitempty"`
}

func (s AccountHealthStats) TotalRequests() int64 {
	return s.SuccessfulRequests + s.FailedRequests
}

func (s AccountHealthStats) SuccessRate() float64 {
	total := s.TotalRequests()
	if total == 0 {
		return 0
	}
	return float64(s.SuccessfulRequests) / float64(total)
}
