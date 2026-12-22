package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged 只为仍匹配本次
// 刷新凭据的 owner 延长冷却，不改变 Grok 或通用账号更新流程。
func (r *accountRepository) SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	until time.Time,
	reason string,
) (bool, error) {
	if r == nil || r.sql == nil {
		return false, errors.New("account repository SQL executor is not configured")
	}
	expectedJSON, err := json.Marshal(normalizeJSONMap(expectedCredentials))
	if err != nil {
		return false, err
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
		UPDATE accounts AS a
		SET temp_unschedulable_until = $1,
			temp_unschedulable_reason = $2,
			updated_at = NOW()
		WHERE a.id = $3
			AND a.deleted_at IS NULL
			AND a.platform = $4
			AND a.type = $5
			AND a.status = $6
			AND a.credentials = $7::jsonb
			AND a.proxy_id IS NOT DISTINCT FROM $8
			AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1)
			AND a.parent_account_id IS NULL
			AND NOT EXISTS (
				SELECT 1 FROM settings WHERE key = $10 AND value = 'false'
			)
		RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`,
		until,
		reason,
		id,
		domain.PlatformOpenAI,
		domain.AccountTypeOAuth,
		domain.StatusActive,
		string(expectedJSON),
		expectedProxyID,
		domain.SchedulerOutboxEventAccountChanged,
		domain.SettingKeyGlobalTempUnschedulableEnabled,
	)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, id)
	return true, nil
}
