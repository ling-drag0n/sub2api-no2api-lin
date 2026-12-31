package ports

import (
	"context"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

// AccountPerformanceCache 仅供账号管理页面复用数据库聚合，不能作为巡检或调度证据。
type AccountPerformanceCache interface {
	LoadAccountPerformance(ctx context.Context, ids []int64, windowMinutes int) (map[int64]*usagestats.AccountHourlyUsageStats, error)
	StoreAccountPerformance(ctx context.Context, rows map[int64]*usagestats.AccountHourlyUsageStats, windowMinutes int) error
}
