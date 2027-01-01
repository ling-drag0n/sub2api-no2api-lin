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

const cacheConversationSQL = "NULLIF(cache_observation->>'conversation', '')"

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
	conditions, args = appendUsageLogModelWhereCondition(conditions, args, f.CacheUpstreamModel, usagestats.ModelSourceUpstream)
	// 只按出站时记录的事实筛选，旧快照缺字段不等同于明确的 none 或 unknown。
	for _, field := range []struct{ name, value string }{
		{"transport", f.CacheTransport}, {"key_source", f.CacheKeySource}, {"mode", f.CacheMode},
	} {
		if field.value != "" {
			conditions = append(conditions, fmt.Sprintf("cache_observation->>'%s' = $%d", field.name, len(args)+1))
			args = append(args, field.value)
		}
	}
	switch f.CacheConversation {
	case "identified":
		conditions = append(conditions, cacheConversationSQL+" IS NOT NULL")
	case "unidentified":
		conditions = append(conditions, "cache_observation IS NOT NULL", cacheConversationSQL+" IS NULL")
	}
	return cacheHistoryJoin + buildWhere(conditions), args
}

// 出站与会话覆盖率包含缺读量的快照；首字耗时只统计命中率样本中有计时的请求。
func (r *usageLogRepository) GetCacheAnalysis(ctx context.Context, filters UsageLogFilters, granularity string, loc *time.Location) ([]usagestats.CacheAnalysisBucket, error) {
	conditions, args := usageLogFilterConditions(filters)
	filterSQL, args := cacheAnalysisFilterSQL(filters, conditions, args)
	query := fmt.Sprintf(`
		SELECT date_trunc($%d, created_at, $%d), route, transport,
			COUNT(*) FILTER (WHERE included),
			COUNT(*) FILTER (WHERE NOT included),
			COUNT(*) FILTER (WHERE historical),
			COUNT(*) FILTER (WHERE dispatched),
			COUNT(*) FILTER (WHERE identified),
			COUNT(*) FILTER (WHERE included AND total_input >= 32768),
			COALESCE(SUM(total_input) FILTER (WHERE included), 0),
			COALESCE(SUM(cache_read_tokens) FILTER (WHERE included), 0),
			COALESCE(SUM(ttft) FILTER (WHERE included), 0),
			COUNT(ttft) FILTER (WHERE included)
		FROM (
			SELECT created_at, %s AS route, %s AS total_input, cache_read_tokens,
				CASE WHEN first_token_ms >= 0 AND (duration_ms IS NULL OR first_token_ms <= duration_ms)
					THEN first_token_ms END AS ttft,
				%s AS included, cache_observation IS NULL AS historical,
				COALESCE(cache_observation->>'transport', '') AS transport,
				cache_observation->>'started_at' IS NOT NULL AS dispatched,
				%s IS NOT NULL AS identified
			FROM usage_logs %s
		) scoped
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, len(args)+1, len(args)+2, cacheRouteSQL, cacheInputSQL, cacheSampleSQL, cacheConversationSQL, filterSQL)
	args = append(args, granularity, loc.String())
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	buckets := make([]usagestats.CacheAnalysisBucket, 0)
	for rows.Next() {
		var b usagestats.CacheAnalysisBucket
		if err := rows.Scan(&b.Time, &b.Route, &b.Transport, &b.Requests, &b.MissingRequests, &b.HistoricalRequests,
			&b.DispatchRequests, &b.IdentifiedRequests, &b.LongRequests, &b.TotalInput, &b.CacheRead,
			&b.FirstTokenMsSum, &b.FirstTokenSamples); err != nil {
			return nil, err
		}
		b.Time = b.Time.In(loc)
		buckets = append(buckets, b)
	}
	return buckets, rows.Err()
}
