package repository

import (
	"context"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

// 页面和实时证据仅共用样本定义，不共享查询结果。无效样本置 NULL，保留真实的零值。
const accountPerformanceSamplesSQL = `
	recent AS (
		SELECT account_id, user_id, created_at, input_tokens, cache_creation_tokens, cache_read_tokens,
			output_tokens, duration_ms, stream, first_token_ms,
			COALESCE(image_count, 0) = 0 AND COALESCE(video_count, 0) = 0 AS no_media_count,
			COALESCE(image_output_tokens, 0) = 0 AND COALESCE(billing_mode, '') NOT IN ('image', 'video')
				AND COALESCE(request_type, 0) NOT IN ($4, $5) AS text_mode
		FROM usage_logs
		WHERE account_id = ANY($1) AND created_at >= $2 AND created_at < $3
	), samples AS (
		SELECT account_id, user_id, created_at, input_tokens, cache_creation_tokens, cache_read_tokens,
			CASE WHEN no_media_count THEN first_token_ms END AS legacy_ttft,
			CASE WHEN no_media_count AND text_mode AND output_tokens >= 2 AND duration_ms > 0
				THEN output_tokens * 1000.0 / duration_ms END AS tps,
			CASE WHEN no_media_count AND text_mode AND stream AND output_tokens >= 2
				AND first_token_ms BETWEEN 0 AND duration_ms THEN first_token_ms END AS ttft,
			CASE WHEN no_media_count AND text_mode AND input_tokens >= 0
				AND cache_creation_tokens >= 0 AND cache_read_tokens >= 0
				THEN cache_read_tokens::float8 / NULLIF(input_tokens::bigint + cache_creation_tokens + cache_read_tokens, 0)
				END AS hit_rate
		FROM recent
	)`

// 列表保留原始计数，均值按请求等权，分位数按用户等权。账号恢复不截断展示窗口。
const accountListPerformanceSQL = `
	WITH requested AS (
		SELECT DISTINCT unnest($1::bigint[]) AS account_id
	),` + accountPerformanceSamplesSQL + `, per_user AS (
		SELECT account_id, user_id, COUNT(*) AS requests, SUM(input_tokens) AS input_tokens,
			SUM(cache_creation_tokens) AS created, SUM(cache_read_tokens) AS hits,
			SUM(legacy_ttft) AS legacy_total, COUNT(legacy_ttft) AS legacy_n,
			SUM(tps) AS tps_total, COUNT(tps) AS tps_n,
			SUM(ttft) AS ttft_total, COUNT(ttft) AS ttft_n,
			SUM(hit_rate) AS rate_total, COUNT(hit_rate) AS rate_n
		FROM samples GROUP BY account_id, user_id
	), per_account AS (
		SELECT account_id, SUM(requests) AS requests, SUM(input_tokens) AS input_tokens,
			SUM(created) AS created, SUM(hits) AS hits,
			SUM(legacy_total) / NULLIF(SUM(legacy_n), 0) AS legacy_ttft,
			SUM(tps_total) / NULLIF(SUM(tps_n), 0) AS avg_tps, SUM(tps_n) AS tps_n,
			SUM(ttft_total) / NULLIF(SUM(ttft_n), 0) AS avg_ttft, SUM(ttft_n) AS ttft_n,
			SUM(rate_total) / NULLIF(SUM(rate_n), 0) AS avg_rate, SUM(rate_n) AS rate_n,
			percentile_cont(0.25) WITHIN GROUP (ORDER BY ttft_total::float8 / NULLIF(ttft_n, 0)) AS p25_ttft,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY rate_total / NULLIF(rate_n, 0)) AS p95_rate
		FROM per_user GROUP BY account_id
	), errors AS (
		SELECT account_id, COUNT(*) AS failures,
			COUNT(*) FILTER (WHERE status_code < 500) AS error_4xx,
			COUNT(*) FILTER (WHERE status_code BETWEEN 500 AND 599) AS error_5xx
		FROM ops_error_logs
		WHERE account_id = ANY($1) AND created_at >= $2 AND created_at < $3
			AND is_count_tokens = FALSE AND status_code >= 400
		GROUP BY account_id
	)
	SELECT account_id, COALESCE(requests, 0), COALESCE(input_tokens, 0), COALESCE(created, 0),
		COALESCE(hits, 0), legacy_ttft, COALESCE(failures, 0), COALESCE(error_4xx, 0), COALESCE(error_5xx, 0),
		avg_tps, COALESCE(tps_n, 0), avg_ttft, p25_ttft, COALESCE(ttft_n, 0),
		avg_rate, p95_rate, COALESCE(rate_n, 0)
	FROM requested LEFT JOIN per_account USING (account_id) LEFT JOIN errors USING (account_id)`

func (r *usageLogRepository) GetAccountListHourlyUsageStatsBatch(ctx context.Context, accountIDs []int64, start, end time.Time) (map[int64]*usagestats.AccountHourlyUsageStats, error) {
	result := make(map[int64]*usagestats.AccountHourlyUsageStats, len(accountIDs))
	if len(accountIDs) == 0 {
		return result, nil
	}
	rows, err := r.sql.QueryContext(ctx, accountListPerformanceSQL, pgsql.Array(accountIDs), start, end,
		domain.RequestTypeCyberBlocked, domain.RequestTypeLive)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, failures int64
		p := &usagestats.AccountPerformanceStats{CapturedAt: end, WindowMinutes: int(end.Sub(start) / time.Minute)}
		stats := &usagestats.AccountHourlyUsageStats{Performance: p}
		if err := rows.Scan(&id, &stats.SuccessfulRequests, &stats.InputTokens, &stats.CacheCreationTokens,
			&stats.CacheReadTokens, &stats.AvgFirstTokenMs, &failures, &stats.Error4xx, &stats.Error5xx,
			&p.AvgTPS, &p.TPSSamples, &p.AvgTTFTMs, &p.P25TTFTMs, &p.TTFTSamples,
			&p.AvgCacheHitRate, &p.P95CacheHitRate, &p.CacheSamples); err != nil {
			return nil, err
		}
		stats.TotalRequests = stats.SuccessfulRequests + failures
		if stats.TotalRequests > 0 {
			stats.SuccessRate = float64(stats.SuccessfulRequests) / float64(stats.TotalRequests)
		}
		if prompt := stats.InputTokens + stats.CacheCreationTokens + stats.CacheReadTokens; prompt > 0 {
			rate := float64(stats.CacheReadTokens) / float64(prompt)
			stats.CacheHitRate = &rate
		}
		result[id] = stats
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
