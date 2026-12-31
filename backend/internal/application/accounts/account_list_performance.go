package accounts

import (
	"context"
	"fmt"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

type accountListHourlyUsageReader interface {
	GetAccountListHourlyUsageStatsBatch(ctx context.Context, ids []int64, start, end time.Time) (map[int64]*usagestats.AccountHourlyUsageStats, error)
}

func (s *AccountUsageService) ConfigurePerformanceDisplay(cache ports.AccountPerformanceCache, settings ports.SettingRepository) {
	s.performanceCache, s.performanceSettings = cache, settings
}

type listUsageRows = map[int64]*usagestats.AccountHourlyUsageStats

// GetAccountListHourlyUsageStatsBatch 只缓存数据库部分，翻页和自动刷新只批量补齐缺失的账号。
func (s *AccountUsageService) GetAccountListHourlyUsageStatsBatch(ctx context.Context, ids []int64, now time.Time) (map[int64]*usagestats.AccountHourlyUsageStats, error) {
	if s == nil || len(ids) == 0 {
		return nil, nil
	}
	reader, ok := s.usageLogRepo.(accountListHourlyUsageReader)
	if !ok {
		return s.GetAccountHourlyUsageStatsBatch(ctx, ids, now.Add(-time.Hour), now)
	}
	settings, err := loadInspectionSettings(ctx, s.performanceSettings)
	if err != nil {
		return nil, err
	}
	minutes := settings.Performance.WindowMinutes
	result := make(listUsageRows, len(ids))
	accept := func(id int64, stats *usagestats.AccountHourlyUsageStats) bool {
		if stats == nil || stats.Performance == nil || stats.Performance.WindowMinutes != minutes {
			return false
		}
		age := now.Sub(stats.Performance.CapturedAt)
		if age < 0 || age >= 3*time.Minute {
			return false
		}
		if age < time.Minute && !stats.Performance.Stale {
			result[id] = stats
			return true
		}
		if prev := result[id]; prev == nil || stats.Performance.CapturedAt.After(prev.Performance.CapturedAt) {
			row, p := *stats, *stats.Performance
			p.Stale = true
			row.Performance = &p
			result[id] = &row
		}
		return false
	}
	missing := make([]int64, 0, len(ids))
	for _, id := range ids {
		if s.cache != nil {
			raw, _ := s.cache.listPerformanceCache.Load(id)
			if stats, ok := raw.(*usagestats.AccountHourlyUsageStats); ok && accept(id, stats) {
				continue
			}
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return result, nil
	}
	if s.performanceCache != nil {
		shared, _ := s.performanceCache.LoadAccountPerformance(ctx, missing, minutes)
		pending := missing[:0]
		for _, id := range missing {
			if !accept(id, shared[id]) {
				pending = append(pending, id)
			} else if s.cache != nil {
				s.cache.listPerformanceCache.Store(id, shared[id])
			}
		}
		missing = pending
		if len(missing) == 0 {
			return result, nil
		}
	}
	// 相同窗口和缺失页合并为一次回源；失败最多回退至 180 秒内显式标旧的展示快照。
	refresh := func() (any, error) {
		fresh, err := reader.GetAccountListHourlyUsageStatsBatch(ctx, missing, now.Add(-time.Duration(minutes)*time.Minute), now)
		if err != nil {
			return nil, err
		}
		if s.cache != nil {
			for id, stats := range fresh {
				s.cache.listPerformanceCache.Store(id, stats)
			}
		}
		if s.performanceCache != nil {
			_ = s.performanceCache.StoreAccountPerformance(ctx, fresh, minutes)
		}
		return fresh, nil
	}
	var raw any
	if s.cache != nil {
		task := s.cache.listPerformanceFlight.DoChan(fmt.Sprint(minutes, ":", missing), refresh)
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case done := <-task:
			raw, err = done.Val, done.Err
		}
	} else {
		raw, err = refresh()
	}
	if err != nil {
		return result, err
	}
	fresh, ok := raw.(listUsageRows)
	if !ok {
		return result, fmt.Errorf("unexpected account performance result type %T", raw)
	}
	for id, stats := range fresh {
		result[id] = stats
	}
	return result, nil
}

// AccountListUsageWithObservations 在副本上填充最新观测，不回写共享快照或账号状态。
func AccountListUsageWithObservations(stats *usagestats.AccountHourlyUsageStats, account *domain.Account, now time.Time) *usagestats.AccountHourlyUsageStats {
	if stats == nil || stats.Performance == nil {
		return stats
	}
	row, p := *stats, *stats.Performance
	row.Performance = &p
	start := now.Add(-time.Duration(p.WindowMinutes) * time.Minute)
	if account.Platform == domain.PlatformOpenAI {
		p.SchedulerDelta = gatewayprotocol.AccountPerformanceScoreDelta(account.ID, now)
	}
	p.Transport = usagestats.SnapshotAccountTransportSince(account.ID, start, now)
	addQualityObservations(&p, account, start, now)
	return &row
}

func addQualityObservations(p *usagestats.AccountPerformanceStats, account *domain.Account, start, now time.Time) {
	record := func(entry map[string]any) {
		answer, _ := entry["answer_outcome"].(string)
		if answer != "passed" && answer != "wrong" {
			return
		}
		raw, _ := entry["checked_at"].(string)
		checkedAt, err := time.Parse(time.RFC3339Nano, raw)
		// 展示和策略都按 [start, now) 计数，避免同一窗口出现两个分母。
		if err != nil || !checkedAt.Before(now) {
			return
		}
		age := now.Sub(checkedAt)
		if !checkedAt.Before(start) {
			p.QualityWindow.Total++
			if answer == "wrong" {
				p.QualityWindow.Wrong++
			}
		}
		for _, window := range [...]struct {
			minutes time.Duration
			counts  *usagestats.AccountPerformanceQuality
		}{{30, &p.Quality30m}, {60, &p.Quality60m}, {180, &p.Quality180m}} {
			if age <= window.minutes*time.Minute {
				window.counts.Total++
				if answer == "wrong" {
					window.counts.Wrong++
				}
			}
		}
	}
	switch history := account.Extra[domain.AccountQualityHistoryExtraKey].(type) {
	case []any:
		for _, item := range history {
			if entry, ok := item.(map[string]any); ok {
				record(entry)
			}
		}
	case []map[string]any:
		for _, entry := range history {
			record(entry)
		}
	}
}
