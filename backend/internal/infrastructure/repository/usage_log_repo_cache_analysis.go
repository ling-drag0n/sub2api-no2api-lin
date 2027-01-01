package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

const cacheInputSQL = "(input_tokens::bigint + cache_creation_tokens + cache_read_tokens)"

// 明细、导出和命中率使用同一组样本。缺失读量的请求仅计入覆盖率分母。
const cacheSampleSQL = "cache_observation->>'state' IS DISTINCT FROM 'absent'"

// 只给没有观测快照的历史记录补当前授权类型。新记录不依赖账号后续换绑或删除。
const cacheHistoryJoin = `
	LEFT JOIN (
		SELECT id AS historical_account_id,
			CASE WHEN lower(btrim(credentials->>'auth_mode')) = 'siwc' THEN 'siwc' ELSE 'native' END AS historical_kind
		FROM accounts WHERE platform = 'openai' AND type = 'oauth'
	) AS cache_accounts ON cache_observation IS NULL AND account_id = historical_account_id
`

const cacheRouteSQL = `(CASE WHEN cache_observation IS NOT NULL THEN cache_observation->>'route'
	ELSE historical_kind || CASE inbound_endpoint
		WHEN '/v1/chat/completions' THEN '_chat'
		WHEN '/v1/responses' THEN '_responses'
	END
END)`

func cacheAnalysisFilterSQL(f UsageLogFilters, conditions []string, args []any) (string, []any) {
	conditions = append(conditions,
		"request_type IN (1, 2, 3)",
		"COALESCE(image_count, 0) = 0 AND COALESCE(video_count, 0) = 0",
		cacheInputSQL+" > 0",
	)
	if f.CacheRoute == "" || f.CacheRoute == "all" {
		conditions = append(conditions, cacheRouteSQL+" IN ('native_chat', 'native_responses', 'siwc_chat', 'siwc_responses')")
	} else {
		conditions = append(conditions, fmt.Sprintf("%s = $%d", cacheRouteSQL, len(args)+1))
		args = append(args, f.CacheRoute)
	}
	switch f.CacheInput {
	case "lt8k":
		conditions = append(conditions, cacheInputSQL+" < 8192")
	case "8k_32k":
		conditions = append(conditions, cacheInputSQL+" BETWEEN 8192 AND 32767")
	case "32k_100k":
		conditions = append(conditions, cacheInputSQL+" BETWEEN 32768 AND 99999")
	case "gte100k":
		conditions = append(conditions, cacheInputSQL+" >= 100000")
	}
	return cacheHistoryJoin + buildWhere(conditions), args
}

// 一个分组查询同时统计命中率和上报覆盖率；无快照的历史用量不推断为已上报。
func (r *usageLogRepository) GetCacheAnalysis(ctx context.Context, filters UsageLogFilters, granularity string, loc *time.Location) ([]usagestats.CacheAnalysisBucket, error) {
	conditions, args := usageLogFilterConditions(filters)
	filterSQL, args := cacheAnalysisFilterSQL(filters, conditions, args)
	query := fmt.Sprintf(`
		SELECT date_trunc($%d, created_at, $%d), route,
			COUNT(*) FILTER (WHERE included),
			COUNT(*) FILTER (WHERE NOT included),
			COUNT(*) FILTER (WHERE historical),
			COUNT(*) FILTER (WHERE included AND total_input >= 32768),
			COALESCE(SUM(total_input) FILTER (WHERE included), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE included), 0)
		FROM (
			SELECT created_at, %s AS route, %s AS total_input, cache_read_tokens,
				%s AS included, cache_observation IS NULL AS historical
			FROM usage_logs %s
		) scoped
		GROUP BY 1, 2 ORDER BY 1, 2`, len(args)+1, len(args)+2, cacheRouteSQL, cacheInputSQL, cacheSampleSQL, filterSQL)
	args = append(args, granularity, loc.String())
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	buckets := make([]usagestats.CacheAnalysisBucket, 0)
	for rows.Next() {
		var b usagestats.CacheAnalysisBucket
		if err := rows.Scan(&b.Time, &b.Route, &b.Requests, &b.MissingRequests, &b.HistoricalRequests,
			&b.LongRequests, &b.TotalInput, &b.CacheRead); err != nil {
			return nil, err
		}
		b.Time = b.Time.In(loc)
		buckets = append(buckets, b)
	}
	return buckets, rows.Err()
}
