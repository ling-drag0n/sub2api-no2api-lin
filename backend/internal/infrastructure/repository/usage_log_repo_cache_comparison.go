package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

// 单次批量查当前页的上轮。以本轮实际发出前已经完成的最近一轮为准，
// 排除并发重叠、不同用户/密钥/分组以及仅共享缓存键的请求。
const previousCacheTurnsSQL = `
SELECT cur.id, prev.account_id,
       COALESCE(NULLIF(prev.upstream_model, ''), prev.model),
       prev.input_tokens::bigint + prev.cache_creation_tokens + prev.cache_read_tokens,
       prev.cache_read_tokens, prev.cache_observation
FROM usage_logs cur
JOIN LATERAL (
    SELECT p.account_id, p.upstream_model, p.model,
           p.input_tokens, p.cache_creation_tokens, p.cache_read_tokens, p.cache_observation
    FROM usage_logs p
    WHERE p.api_key_id = cur.api_key_id
      AND p.cache_observation->>'conversation' = cur.cache_observation->>'conversation'
      AND p.user_id = cur.user_id AND p.group_id IS NOT DISTINCT FROM cur.group_id
      AND p.inbound_endpoint = cur.inbound_endpoint
      AND p.id <> cur.id
      AND (p.cache_observation->>'completed_at')::bigint <= (cur.cache_observation->>'started_at')::bigint
    ORDER BY (p.cache_observation->>'completed_at')::bigint DESC, p.id DESC LIMIT 1
) prev ON true
WHERE cur.id = ANY($1::bigint[])`

func (r *usageLogRepository) hydrateCacheComparisons(ctx context.Context, logs []domain.UsageLog) error {
	byID := make(map[int64]*domain.UsageLog)
	var ids []int64
	for i := range logs {
		row := &logs[i]
		obs := row.CacheObservation
		if obs != nil && obs.Conversation != "" && obs.StartedAt > 0 {
			byID[row.ID] = row
			ids = append(ids, row.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := r.sql.QueryContext(ctx, previousCacheTurnsSQL, pgsql.Array(ids))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var prev domain.PreviousCacheTurn
		var raw []byte
		if err := rows.Scan(&id, &prev.AccountID, &prev.Model, &prev.TotalInput, &prev.CacheRead, &raw); err != nil {
			return err
		}
		var other domain.CacheObservation
		if err := json.Unmarshal(raw, &other); err != nil {
			continue
		}
		prev.Transport, prev.State = other.Transport, other.State
		prev.CompletedAt = time.UnixMicro(other.CompletedAt).UTC()
		compareCacheTurns(byID[id], &prev, other)
	}
	return rows.Err()
}

func compareCacheTurns(row *domain.UsageLog, prev *domain.PreviousCacheTurn, other domain.CacheObservation) {
	d := &domain.CacheComparison{Previous: prev}
	row.CacheComparison = d
	obs := row.CacheObservation
	record := func(name string, same bool) {
		if same {
			d.Unchanged = append(d.Unchanged, name)
		} else {
			d.Changed = append(d.Changed, name)
		}
	}
	compare := func(name, a, b string) {
		if a != "" && b != "" {
			record(name, a == b)
		}
	}
	model := row.Model
	if row.UpstreamModel != nil && *row.UpstreamModel != "" {
		model = *row.UpstreamModel
	}
	record("account", row.AccountID == prev.AccountID)
	compare("session", obs.Session, other.Session)
	compare("key", obs.Key, other.Key)
	compare("model", model, prev.Model)
	compare("tools", obs.Tools, other.Tools)
	compare("prefix", obs.Prefix, other.Prefix)
	compare("transport", obs.Transport, other.Transport)
}
