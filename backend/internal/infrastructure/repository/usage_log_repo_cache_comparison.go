package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

// 单次批量查当前页的上轮。以本轮实际发出前已经完成的最近一轮为准，
// 排除并发重叠、不同用户/密钥/分组以及仅共享缓存键的请求。
var previousCacheTurnsSQL = `
SELECT cur.id, prev.account_id,
       ` + resolveModelDimensionExpressionWithAlias(usagestats.ModelSourceUpstream, "prev") + `,
       prev.input_tokens::bigint + prev.cache_creation_tokens + prev.cache_read_tokens,
       prev.cache_read_tokens, prev.cache_observation, prev.service_tier, prev.reasoning_effort
FROM usage_logs cur
JOIN LATERAL (
    SELECT p.account_id, p.upstream_model, p.model,
           p.input_tokens, p.cache_creation_tokens, p.cache_read_tokens, p.cache_observation,
           p.service_tier, p.reasoning_effort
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
		if err := rows.Scan(&id, &prev.AccountID, &prev.Model, &prev.TotalInput, &prev.CacheRead, &raw, &prev.ServiceTier, &prev.ReasoningEffort); err != nil {
			return err
		}
		var other domain.CacheObservation
		if err := json.Unmarshal(raw, &other); err != nil {
			continue
		}
		prev.Route, prev.Transport, prev.State = other.Route, other.Transport, other.State
		prev.CompletedAt = time.UnixMicro(other.CompletedAt).UTC()
		prev.Mode, prev.KeySource = other.Mode, other.KeySource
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
	record("account", row.AccountID == prev.AccountID)
	compare("route", obs.Route, prev.Route)
	// 旧快照以 SHA-256 空串的前 12 字节表示未带键或工具；缺字段则是未采集。
	const emptyDigest = "e3b0c44298fc1c149afbf4c8"
	compareOptional := func(name, a, b string) {
		if (a == "" && obs.DispatchAttempts == 0) || (b == "" && other.DispatchAttempts == 0) {
			return
		}
		if a == emptyDigest {
			a = ""
		}
		if b == emptyDigest {
			b = ""
		}
		if a != "" || b != "" {
			record(name, a == b)
		}
	}
	compareOptional("session", obs.Session, other.Session)
	compareOptional("client_key", obs.ClientKey, other.ClientKey)
	compareOptional("key", obs.Key, other.Key)
	compare("model", row.EffectiveUpstreamModel(), prev.Model)
	compareOptional("tools", obs.Tools, other.Tools)
	compare("prefix", obs.Prefix, other.Prefix)
	compare("transport", obs.Transport, other.Transport)
	compare("client_prefix", obs.ClientPrefix, other.ClientPrefix)
	compareOptional("client_tools", obs.ClientTools, other.ClientTools)
	compareOptional("client_instructions", obs.ClientInstructions, other.ClientInstructions)
	compareOptional("instructions", obs.Instructions, other.Instructions)
	compareOptional("format", obs.Format, other.Format)
	compare("mode", obs.Mode, other.Mode)
	compare("key_source", obs.KeySource, other.KeySource)
	if row.ServiceTier != nil && prev.ServiceTier != nil {
		compare("service_tier", *row.ServiceTier, *prev.ServiceTier)
	}
	if row.ReasoningEffort != nil && prev.ReasoningEffort != nil {
		compare("reasoning_effort", *row.ReasoningEffort, *prev.ReasoningEffort)
	}
}
