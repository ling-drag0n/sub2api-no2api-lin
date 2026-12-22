package repository

import (
	"context"
	"encoding/json"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

var codexUsageKeys = pgsql.Array(openaiupstream.CodexUsageExtraKeys())

// 与 quotaWorkspaceID 一致：工作区优先使用 ChatGPT 账号，旧导入记录使用组织 ID。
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
	result, err := clientFromContext(ctx, r.client).ExecContext(ctx, `
		WITH owner AS (
			SELECT id FROM accounts
			WHERE id = $2 AND parent_account_id IS NULL AND deleted_at IS NULL
				AND platform = 'openai' AND type = 'oauth' AND status = 'active'
				AND `+codexWorkspaceSQL("credentials")+` = LOWER(BTRIM($3))
				AND `+codexUserSQL("credentials")+` = $4
			FOR NO KEY UPDATE
		)
		UPDATE accounts AS a SET extra = COALESCE(a.extra, '{}'::jsonb) ||
			CASE WHEN a.extra #> '{codex_rate_limit_snapshot,fetched_at}' >
				COALESCE($5::jsonb #> '{codex_rate_limit_snapshot,fetched_at}', $5::jsonb #> '{codex_credits_snapshot,fetched_at}')
				THEN '{}'::jsonb ELSE $5::jsonb END,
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
