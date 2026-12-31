package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

const performanceBatchSize = 500

type performanceEvidenceReader interface {
	GetAccountPerformanceEvidenceBatch(context.Context, []int64, time.Time, time.Time) (map[int64]*usagestats.AccountPerformanceStats, error)
}

// 页面快照不是健康证据。每轮只使用本次查询结果，失败时不得按全零或陈旧样本处置账号。
func (s *AccountInspectionService) performanceEvidence(ctx context.Context, accounts []domain.Account, minutes int, now time.Time) (map[int64]*usagestats.AccountPerformanceStats, error) {
	reader, ok := s.usageService.usageLogRepo.(performanceEvidenceReader)
	if !ok {
		return nil, errors.New("performance evidence reader unavailable")
	}
	start := now.Add(-time.Duration(minutes) * time.Minute)
	results := make(map[int64]*usagestats.AccountPerformanceStats, len(accounts))
	for len(accounts) > 0 {
		batch := accounts[:min(performanceBatchSize, len(accounts))]
		accounts = accounts[len(batch):]
		ids := make([]int64, len(batch))
		for i := range batch {
			ids[i] = batch[i].ID
		}
		rows, err := reader.GetAccountPerformanceEvidenceBatch(ctx, ids, start, now)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			acc := &batch[i]
			row := rows[acc.ID]
			if row == nil || row.Stale || !row.CapturedAt.Equal(now) || row.WindowMinutes != minutes {
				continue
			}
			p := *row
			since := start
			// 恢复前的探针和传输错误不能在恢复后立即再次触发停调。
			switch v := acc.Extra[domain.AccountInspectionResumedAtExtraKey].(type) {
			case int, int64, float64, json.Number:
				if ms := ParseExtraInt(v); ms > 0 && ms < 1e15 {
					if resumed := time.UnixMilli(int64(ms)); resumed.After(since) {
						since = resumed
					}
				}
			}
			p.Transport = usagestats.SnapshotAccountTransportSince(acc.ID, since, now)
			addQualityObservations(&p, acc, since, now)
			results[acc.ID] = &p
		}
	}
	return results, nil
}

func evaluatePerformanceThresholds(result *appsettings.AccountInspectionAccountResult, policy *appsettings.AccountPerformancePolicy, p *usagestats.AccountPerformanceStats) {
	if policy == nil || !policy.Enabled || result.Status == "unknown" {
		return
	}
	if p == nil || p.Stale || p.WindowMinutes != policy.WindowMinutes {
		if result.Status == "healthy" {
			result.Status = "unknown"
			result.Action = appsettings.AccountInspectionActionReported
			result.Reasons = append(result.Reasons, "metrics_unavailable")
		}
		return
	}
	result.Performance = p
	check := func(name string, bounds appsettings.AccountPerformanceRange, value *float64, samples int64, percent bool) {
		if value == nil || samples < int64(policy.MinSamples) || *value < 0 || math.IsNaN(*value) || math.IsInf(*value, 0) || (percent && *value > 1) {
			return
		}
		// 百分比阈值转换到比率，避免 0.07*100 误判为严格高于 7%。
		scale := 1.0
		if percent {
			scale = 100
		}
		switch {
		case bounds.Min != nil && *value < *bounds.Min/scale:
			result.Reasons = append(result.Reasons, "performance_"+name+"_below_min")
		case bounds.Max != nil && *value > *bounds.Max/scale:
			result.Reasons = append(result.Reasons, "performance_"+name+"_above_max")
		}
	}
	ratio := func(name string, bounds appsettings.AccountPerformanceRange, failed, total int64) {
		if total > 0 && failed >= 0 && failed <= total {
			rate := float64(failed) / float64(total)
			check(name, bounds, &rate, total, true)
		}
	}
	check("tps", policy.TPS, p.AvgTPS, p.TPSSamples, false)
	check("ttft_ms", policy.TTFTMs, p.AvgTTFTMs, p.TTFTSamples, false)
	check("cache_percent", policy.CachePercent, p.AvgCacheHitRate, p.CacheSamples, true)
	ratio("quality_error_percent", policy.QualityErrorPercent, int64(p.QualityWindow.Wrong), int64(p.QualityWindow.Total))
	ratio("http_error_percent", policy.HTTPErrorPercent, p.Transport.HTTPErrors, p.Transport.HTTPResponses)
	ratio("ws_disconnect_percent", policy.WSDisconnectPercent, p.Transport.WSDisconnects, p.Transport.WSTurns)
	if len(result.Reasons) > 0 {
		result.Status = "flagged"
		result.Action = appsettings.AccountInspectionActionReported
		if !result.Schedulable {
			result.Action = appsettings.AccountInspectionActionAlreadyDisabled
		}
	}
}

// 必须逐条判断，避免“配额耗尽 + 只报告的性能异常”合并成一条停调依据。
func hasInspectionPauseReason(result *appsettings.AccountInspectionAccountResult, policy *appsettings.AccountPerformancePolicy) bool {
	for _, reason := range result.Reasons {
		if result.Platform == domain.PlatformOpenAI && result.Type == domain.AccountTypeOAuth && strings.HasPrefix(reason, "oauth_quota_exhausted:") {
			continue
		}
		if strings.HasPrefix(reason, "performance_") && (policy == nil || !policy.Enabled || !policy.AutoDisable) {
			continue
		}
		return true
	}
	return false
}

func onlyReportedPerformance(result *appsettings.AccountInspectionAccountResult, policy *appsettings.AccountPerformancePolicy) bool {
	if policy == nil || !policy.Enabled || policy.AutoDisable || len(result.Reasons) == 0 {
		return false
	}
	for _, reason := range result.Reasons {
		if !strings.HasPrefix(reason, "performance_") {
			return false
		}
	}
	return true
}
