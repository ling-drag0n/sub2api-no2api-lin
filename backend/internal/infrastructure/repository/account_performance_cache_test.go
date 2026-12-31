package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAccountPerformanceCacheSharesOnlyDatabaseMetrics(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cfg := &config.Config{Database: config.DatabaseConfig{Host: "test.example", Port: 5432, DBName: "performance_test"}}
	cache := NewAccountPerformanceCache(client, cfg)
	now := time.Now().UTC()
	zero, rate, tps := 0.0, 0.92, 34.2
	p := &usagestats.AccountPerformanceStats{
		CapturedAt: now, WindowMinutes: 45,
		AvgTPS: &tps, TPSSamples: 1, AvgCacheHitRate: &zero, P95CacheHitRate: &zero, CacheSamples: 2,
		QualityWindow: usagestats.AccountPerformanceQuality{Total: 8, Wrong: 3},
		Transport:     usagestats.AccountTransportStats{HTTPResponses: 101, HTTPErrors: 5},
	}
	row := &usagestats.AccountHourlyUsageStats{
		TotalRequests: 10, SuccessfulRequests: 9, SuccessRate: 0.9,
		CacheHitRate: &rate, Error4xx: 1, Performance: p,
		Health: &usagestats.AccountHealthStats{FailedRequests: 3},
	}
	rows := map[int64]*usagestats.AccountHourlyUsageStats{
		9: row, 10: {Performance: &usagestats.AccountPerformanceStats{CapturedAt: now, WindowMinutes: 45}},
		11: nil, 12: {Performance: &usagestats.AccountPerformanceStats{CapturedAt: now, WindowMinutes: 45, Stale: true}},
		13: {Performance: &usagestats.AccountPerformanceStats{CapturedAt: now, WindowMinutes: 30}},
	}
	require.NoError(t, cache.StoreAccountPerformance(t.Context(), rows, 45))
	require.Len(t, server.Keys(), 2)
	require.Same(t, p, row.Performance)
	require.Equal(t, 3, p.QualityWindow.Wrong)
	require.Equal(t, int64(101), p.Transport.HTTPResponses)
	require.NotNil(t, row.Health)
	for _, key := range server.Keys() {
		require.NotContains(t, key, cfg.Database.Host)
		require.NotContains(t, key, cfg.Database.DBName)
		raw, err := server.Get(key)
		require.NoError(t, err)
		require.NotContains(t, raw, "quality")
		require.NotContains(t, raw, "transport")
		require.NotContains(t, raw, "health")
		require.Equal(t, 180*time.Second, server.TTL(key))
	}
	ids := []int64{10, 12, 13, 9, 11}
	cfg.Database.User = "other_login"
	second := NewAccountPerformanceCache(client, cfg)
	got, err := second.LoadAccountPerformance(t.Context(), ids, 45)
	require.NoError(t, err)
	require.Len(t, got, 2)
	want, metrics := *row, *p
	metrics.QualityWindow = usagestats.AccountPerformanceQuality{}
	metrics.Transport = usagestats.AccountTransportStats{}
	want.Health, want.Performance = nil, &metrics
	require.Equal(t, &want, got[9])
	require.Equal(t, rows[10], got[10])
	got, err = second.LoadAccountPerformance(t.Context(), ids, 30)
	require.NoError(t, err)
	require.Empty(t, got)
	cfg.Database.DBName = "other_database"
	got, err = NewAccountPerformanceCache(client, cfg).LoadAccountPerformance(t.Context(), ids, 45)
	require.NoError(t, err)
	require.Empty(t, got)
	server.FastForward(180 * time.Second)
	got, err = second.LoadAccountPerformance(t.Context(), ids, 45)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestAccountPerformanceCacheSkipsCorruptValuesAndPropagatesCancellation(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cfg := &config.Config{Database: config.DatabaseConfig{DBName: "metrics"}}
	cache, ok := NewAccountPerformanceCache(client, cfg).(*accountPerformanceCache)
	require.True(t, ok)
	rows := map[int64]*usagestats.AccountHourlyUsageStats{
		1: {Performance: &usagestats.AccountPerformanceStats{WindowMinutes: 60, CapturedAt: time.Now().UTC()}},
	}
	require.NoError(t, cache.StoreAccountPerformance(t.Context(), rows, 60))
	raw, err := server.Get(cache.key(1, 60))
	require.NoError(t, err)
	require.NoError(t, server.Set(cache.key(2, 60), "broken"))
	require.NoError(t, server.Set(cache.key(3, 60), raw))
	require.NoError(t, server.Set(cache.key(1, 15), raw))
	got, err := cache.LoadAccountPerformance(t.Context(), []int64{2, 1, 3}, 60)
	require.NoError(t, err)
	require.Equal(t, rows, got)
	got, err = cache.LoadAccountPerformance(t.Context(), []int64{1}, 15)
	require.NoError(t, err)
	require.Empty(t, got)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = cache.LoadAccountPerformance(ctx, []int64{1}, 60)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, cache.StoreAccountPerformance(ctx, rows, 60), context.Canceled)
}
