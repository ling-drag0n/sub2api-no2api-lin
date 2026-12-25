package repository

import (
	"context"
	"encoding/json"
	"fmt"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

var codexUsageKeys = pgsql.Array(openaiupstream.CodexUsageExtraKeys())

// 旧版响应头时间可能带本地时区。按时间点比较，不能按 RFC3339 字符串排序。
func codexTimestampSQL(value string) string {
	return "(CASE WHEN " + value + " ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T' THEN (" + value + ")::timestamptz END)"
}

// 所有额度写入在 UPDATE 锁住的当前行上择新。迟到的整包仍可补齐另一窗，
// 但不能让旧的 100% 覆盖已恢复的窗口，或把另一窗的相对重置时间后移。
func codexUsagePatchSQL(extra, patch string) string {
	const rawKeys = `ARRAY['codex_usage_updated_at', 'codex_rate_limit_snapshot', 'codex_primary_over_secondary_percent',
		'codex_primary_used_percent', 'codex_primary_window_minutes', 'codex_primary_reset_after_seconds',
		'codex_secondary_used_percent', 'codex_secondary_window_minutes', 'codex_secondary_reset_after_seconds']`
	var anchors, stale string
	for _, window := range []string{"5h", "7d"} {
		// 首次更新旧行时，先固定原有窗口的采样时间。
		anchors += fmt.Sprintf(`CASE WHEN legacy_at IS NOT NULL AND prev ? 'codex_%[1]s_used_percent'
			THEN jsonb_build_object('codex_%[1]s_observed_at', legacy_at) ELSE '{}'::jsonb END || `, window)
		previous := fmt.Sprintf("COALESCE(prev->>'codex_%[1]s_observed_at', CASE WHEN prev ? 'codex_%[1]s_used_percent' THEN legacy_at END)", window)
		incoming := codexTimestampSQL("incoming->>'codex_" + window + "_observed_at'")
		stale += fmt.Sprintf(`
			- CASE WHEN COALESCE(%[3]s, incoming_at) < %[2]s
				THEN ARRAY['codex_%[1]s_observed_at', 'codex_%[1]s_used_percent', 'codex_%[1]s_reset_at',
					'codex_%[1]s_reset_after_seconds', 'codex_%[1]s_window_minutes'] ELSE '{}'::text[] END`, window, codexTimestampSQL(previous), incoming)
	}
	return `(SELECT ` + anchors + `(incoming` + stale + `
		- CASE WHEN incoming_at < ` + codexTimestampSQL("prev->>'codex_usage_updated_at'") + `
			THEN ` + rawKeys + ` ELSE '{}'::text[] END)
		FROM (SELECT prev, incoming, ` + codexTimestampSQL("incoming->>'codex_usage_updated_at'") + ` AS incoming_at,
			CASE WHEN NOT prev ?| ARRAY['codex_5h_observed_at','codex_7d_observed_at']
				THEN prev->>'codex_usage_updated_at' END AS legacy_at
			FROM (SELECT ` + extra + ` AS prev, ` + patch + ` AS incoming) AS samples) AS timed)`
}

// 与 OpenAIQuotaWorkspaceID 一致：工作区优先使用 ChatGPT 账号，旧导入记录使用组织 ID。
// 只比较持证主体，令牌轮换和代理切换都不应丢掉额度。
func codexWorkspaceSQL(credentials string) string {
	return "LOWER(COALESCE(NULLIF(BTRIM(" + credentials + "->>'chatgpt_account_id'), ''), BTRIM(" + credentials + "->>'organization_id'), ''))"
}

func codexUserSQL(credentials string) string {
	return "COALESCE(BTRIM(" + credentials + "->>'chatgpt_user_id'), '')"
}

func codexOwnerChangedSQL(before, after string) string {
	return "(" + codexWorkspaceSQL(before) + " <> " + codexWorkspaceSQL(after) +
		" OR " + codexUserSQL(before) + " <> " + codexUserSQL(after) + ")"
}

// 只失效直属影子上的额度观测。调用方先锁定母账号，并在同一事务发布影子调度事件。
func clearCodexShadowUsageSQL(owner, keys string) string {
	return `UPDATE accounts SET extra = extra - ` + keys + `::text[], updated_at = NOW()
		WHERE parent_account_id = ` + owner + ` AND deleted_at IS NULL AND extra ?| ` + keys + `::text[]
		RETURNING id`
}

// SaveOpenAIUsageSnapshot 用一条语句校验持证者并合并窗口。先锁母账号再写影子，
// 避免换授权清空后，旧连接的最后一帧又把旧工作区的用量填回来。
// 返回值表示持证主体仍匹配。晚到的旧采样不覆盖窗口，也不因此打断仍有效的实时连接。
func (r *accountRepository) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	payload, err := json.Marshal(updates)
	if err != nil {
		return false, err
	}
	// 整包与积分按 fetched_at 排序。旧整包若带独立采样时间，仍允许补齐缺失的窗口。
	patch := codexUsagePatchSQL("a.extra", `CASE WHEN a.extra #> '{codex_rate_limit_snapshot,fetched_at}' >
		COALESCE($5::jsonb #> '{codex_rate_limit_snapshot,fetched_at}', $5::jsonb #> '{codex_credits_snapshot,fetched_at}')
		THEN CASE WHEN $5::jsonb ? 'codex_usage_updated_at'
			THEN $5::jsonb - 'codex_rate_limit_snapshot' - 'codex_credits_snapshot' ELSE '{}'::jsonb END
		ELSE $5::jsonb END`)
	result, err := clientFromContext(ctx, r.client).ExecContext(ctx, `
		WITH owner AS (
			SELECT id FROM accounts
			WHERE id = $2 AND parent_account_id IS NULL AND deleted_at IS NULL
				AND platform = 'openai' AND type = 'oauth' AND status = 'active'
				AND `+codexWorkspaceSQL("credentials")+` = LOWER(BTRIM($3))
				AND `+codexUserSQL("credentials")+` = $4
			FOR NO KEY UPDATE
		)
		UPDATE accounts AS a SET extra = COALESCE(a.extra, '{}'::jsonb) || `+patch+`,
			updated_at = NOW()
		FROM owner WHERE a.id = $1 AND COALESCE(a.parent_account_id, a.id) = owner.id
			AND a.deleted_at IS NULL AND a.platform = 'openai' AND a.type = 'oauth' AND a.status = 'active'
	`, target.AccountID, target.OwnerID, target.Workspace, target.User, string(payload))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err == nil && n > 0 && dbent.TxFromContext(ctx) == nil {
		r.syncSchedulerAccountSnapshot(ctx, target.AccountID)
	}
	return n > 0, err
}
