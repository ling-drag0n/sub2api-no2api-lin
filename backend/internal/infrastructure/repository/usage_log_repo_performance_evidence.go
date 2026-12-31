package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

// 评分刷新仅需要账号 ID、已判定的探针记录及恢复时间，不拉取凭据、代理或分组。
func (r *usageLogRepository) ListOpenAIPerformanceCandidates(ctx context.Context, after int64, limit int) ([]domain.Account, error) {
	rows, err := r.sql.QueryContext(ctx, `
		SELECT id, jsonb_build_object(
			'account_quality_history', extra->'account_quality_history',
			'account_inspection_resumed_at', extra->'account_inspection_resumed_at')
		FROM accounts WHERE id > $1 AND platform = $2 AND status = $3
			AND deleted_at IS NULL AND schedulable = TRUE
		ORDER BY id LIMIT $4`, after, domain.PlatformOpenAI, domain.StatusActive, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []domain.Account
	for rows.Next() {
		var account domain.Account
		var extra []byte
		if err := rows.Scan(&account.ID, &extra); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(extra, &account.Extra); err != nil {
			return nil, err
		}
		result = append(result, account)
	}
	return result, rows.Err()
}

// 与原巡检相同，仅信任数值型毫秒时间戳。以未删除账号为主表，区分已删除和有账号但无样本。
const accountPerformanceEvidenceSQL = `
	WITH account_windows AS (
		SELECT id, GREATEST($2::timestamptz, CASE
			WHEN jsonb_typeof(extra->'account_inspection_resumed_at') = 'number'
				AND extra->>'account_inspection_resumed_at' ~ '^[0-9]{1,15}$'
				THEN to_timestamp((extra->>'account_inspection_resumed_at')::bigint / 1000.0)
			END) AS health_start
		FROM accounts
		WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL
	),` + accountPerformanceSamplesSQL + `
	SELECT aw.id, AVG(s.tps), COUNT(s.tps), AVG(s.ttft), COUNT(s.ttft), AVG(s.hit_rate), COUNT(s.hit_rate)
	FROM account_windows aw
	LEFT JOIN samples s ON s.account_id = aw.id AND s.created_at >= aw.health_start
	GROUP BY aw.id`

// GetAccountPerformanceEvidenceBatch 为巡检和调度批量读取实时证据，不计算展示分位数或运维错误。
func (r *usageLogRepository) GetAccountPerformanceEvidenceBatch(ctx context.Context, ids []int64, start, end time.Time) (map[int64]*usagestats.AccountPerformanceStats, error) {
	result := make(map[int64]*usagestats.AccountPerformanceStats, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := r.sql.QueryContext(ctx, accountPerformanceEvidenceSQL, pgsql.Array(ids), start, end,
		domain.RequestTypeCyberBlocked, domain.RequestTypeLive)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		p := &usagestats.AccountPerformanceStats{CapturedAt: end, WindowMinutes: int(end.Sub(start) / time.Minute)}
		if err := rows.Scan(&id, &p.AvgTPS, &p.TPSSamples, &p.AvgTTFTMs, &p.TTFTSamples, &p.AvgCacheHitRate, &p.CacheSamples); err != nil {
			return nil, err
		}
		result[id] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
