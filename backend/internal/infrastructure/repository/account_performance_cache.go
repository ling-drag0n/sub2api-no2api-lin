package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/redis/go-redis/v9"
)

const (
	accountPerformanceCacheTTL     = 180 * time.Second
	accountPerformanceCacheTimeout = 300 * time.Millisecond
)

type accountPerformanceCache struct {
	client *redis.Client
	prefix string
}

func NewAccountPerformanceCache(rdb *redis.Client, cfg *config.Config) ports.AccountPerformanceCache {
	if rdb == nil || cfg == nil || cfg.Database.DBName == "" {
		return nil
	}
	db := cfg.Database
	// 只用数据库地址和库名隔离共享 Redis 中的快照，轮换凭据不改变命名空间。
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", db.Host, db.Port, db.DBName)))
	return &accountPerformanceCache{
		client: rdb.WithTimeout(accountPerformanceCacheTimeout),
		prefix: fmt.Sprintf("account-performance:v1:%x:", hash[:16]),
	}
}

func (c *accountPerformanceCache) key(id int64, minutes int) string {
	return fmt.Sprintf("%s%d:%d", c.prefix, minutes, id)
}

// 只序列化数据库汇总。运行时连接、探针、健康和陈旧标记不在 Redis 节点间共享。
type accountPerformanceSnapshot struct {
	AccountID       int64                               `json:"account_id"`
	Usage           *usagestats.AccountHourlyUsageStats `json:"usage"`
	WindowMinutes   int                                 `json:"window_minutes"`
	CapturedAt      time.Time                           `json:"captured_at"`
	AvgTPS          *float64                            `json:"avg_tps"`
	TPSSamples      int64                               `json:"tps_samples"`
	AvgTTFTMs       *float64                            `json:"avg_ttft_ms"`
	P25TTFTMs       *float64                            `json:"p25_ttft_ms"`
	TTFTSamples     int64                               `json:"ttft_samples"`
	AvgCacheHitRate *float64                            `json:"avg_cache_hit_rate"`
	P95CacheHitRate *float64                            `json:"p95_cache_hit_rate"`
	CacheSamples    int64                               `json:"cache_samples"`
}

func (c *accountPerformanceCache) LoadAccountPerformance(ctx context.Context, ids []int64, windowMinutes int) (map[int64]*usagestats.AccountHourlyUsageStats, error) {
	result := make(map[int64]*usagestats.AccountHourlyUsageStats, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, accountPerformanceCacheTimeout)
	defer cancel()
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = c.key(id, windowMinutes)
	}
	values, err := c.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		raw, ok := value.(string)
		if !ok || len(raw) > 4096 {
			continue
		}
		var snapshot accountPerformanceSnapshot
		if json.Unmarshal([]byte(raw), &snapshot) != nil || snapshot.AccountID != ids[i] ||
			snapshot.WindowMinutes != windowMinutes || snapshot.CapturedAt.IsZero() || snapshot.Usage == nil ||
			snapshot.TPSSamples < 0 || snapshot.TTFTSamples < 0 || snapshot.CacheSamples < 0 {
			continue
		}
		snapshot.Usage.Performance = &usagestats.AccountPerformanceStats{
			CapturedAt: snapshot.CapturedAt, WindowMinutes: windowMinutes,
			AvgTPS: snapshot.AvgTPS, TPSSamples: snapshot.TPSSamples,
			AvgTTFTMs: snapshot.AvgTTFTMs, P25TTFTMs: snapshot.P25TTFTMs, TTFTSamples: snapshot.TTFTSamples,
			AvgCacheHitRate: snapshot.AvgCacheHitRate, P95CacheHitRate: snapshot.P95CacheHitRate, CacheSamples: snapshot.CacheSamples,
		}
		result[ids[i]] = snapshot.Usage
	}
	return result, nil
}

func (c *accountPerformanceCache) StoreAccountPerformance(ctx context.Context, rows map[int64]*usagestats.AccountHourlyUsageStats, windowMinutes int) error {
	ctx, cancel := context.WithTimeout(ctx, accountPerformanceCacheTimeout)
	defer cancel()
	pipe := c.client.Pipeline()
	for id, row := range rows {
		if id <= 0 || row == nil || row.Performance == nil {
			continue
		}
		p := row.Performance
		if p.WindowMinutes != windowMinutes || p.CapturedAt.IsZero() || p.Stale {
			continue
		}
		usage := *row
		usage.Performance, usage.Health = nil, nil
		data, err := json.Marshal(accountPerformanceSnapshot{
			AccountID: id, Usage: &usage, WindowMinutes: windowMinutes, CapturedAt: p.CapturedAt,
			AvgTPS: p.AvgTPS, TPSSamples: p.TPSSamples,
			AvgTTFTMs: p.AvgTTFTMs, P25TTFTMs: p.P25TTFTMs, TTFTSamples: p.TTFTSamples,
			AvgCacheHitRate: p.AvgCacheHitRate, P95CacheHitRate: p.P95CacheHitRate, CacheSamples: p.CacheSamples,
		})
		if err != nil {
			return err
		}
		pipe.Set(ctx, c.key(id, windowMinutes), data, accountPerformanceCacheTTL)
	}
	if pipe.Len() == 0 {
		return nil
	}
	_, err := pipe.Exec(ctx)
	return err
}
