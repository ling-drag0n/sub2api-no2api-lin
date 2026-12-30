package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

func (r *accountRepository) ListSchedulable(ctx context.Context) ([]domain.Account, error) {
	accounts, err := r.schedulableAccountsQuery(ctx, time.Now()).All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableAccountLoads(ctx context.Context) ([]domain.AccountWithConcurrency, error) {
	accounts, err := r.schedulableAccountsQuery(ctx, time.Now()).
		Select(
			dbaccount.FieldID,
			dbaccount.FieldConcurrency,
			dbaccount.FieldLoadFactor,
		).
		All(ctx)
	if err != nil {
		return nil, err
	}

	loads := make([]domain.AccountWithConcurrency, 0, len(accounts))
	for _, account := range accounts {
		projection := domain.Account{
			ID:          account.ID,
			Concurrency: account.Concurrency,
			LoadFactor:  account.LoadFactor,
		}
		loads = append(loads, domain.AccountWithConcurrency{
			ID:             account.ID,
			MaxConcurrency: projection.EffectiveLoadFactor(),
		})
	}
	return loads, nil
}

func (r *accountRepository) schedulableAccountsQuery(ctx context.Context, now time.Time) *dbent.AccountQuery {
	return r.client.Account.Query().
		Where(
			dbaccount.StatusEQ(domain.StatusActive),
			accountSchedulingSwitchPredicate(ctx),
			schedulableTempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			schedulableRateLimitPredicate(now),
		).
		Order(dbent.Asc(dbaccount.FieldPriority))
}

func (r *accountRepository) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]domain.Account, error) {
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      domain.StatusActive,
		schedulable: true,
	})
}

func (r *accountRepository) ListSchedulableCapacityByGroupIDs(ctx context.Context, groupIDs []int64) ([]domain.GroupAccountCapacityRow, error) {
	groupIDs = uniquePositiveInt64s(groupIDs)
	if len(groupIDs) == 0 {
		return []domain.GroupAccountCapacityRow{}, nil
	}
	if r.sql == nil {
		rows := make([]domain.GroupAccountCapacityRow, 0)
		for _, groupID := range groupIDs {
			accounts, err := r.ListSchedulableByGroupID(ctx, groupID)
			if err != nil {
				return nil, err
			}
			for i := range accounts {
				acc := &accounts[i]
				rows = append(rows, domain.GroupAccountCapacityRow{
					GroupID:             groupID,
					AccountID:           acc.ID,
					Concurrency:         acc.Concurrency,
					Extra:               copyJSONMap(acc.Extra),
					SessionWindowStart:  acc.SessionWindowStart,
					SessionWindowEnd:    acc.SessionWindowEnd,
					SessionWindowStatus: acc.SessionWindowStatus,
				})
			}
		}
		return rows, nil
	}

	rows, err := r.sql.QueryContext(ctx, fmt.Sprintf(`
		SELECT
			ag.group_id,
			a.id AS account_id,
			a.concurrency,
			COALESCE(a.extra, '{}'::jsonb)::text AS extra,
			a.session_window_start,
			a.session_window_end,
			COALESCE(a.session_window_status, '') AS session_window_status
		FROM account_groups ag
		JOIN accounts a ON a.id = ag.account_id
		WHERE ag.group_id = ANY($1)
			AND a.deleted_at IS NULL
			AND a.status = $2
			AND a.schedulable = TRUE
			AND %s
			AND (a.expires_at IS NULL OR a.expires_at > $3 OR a.auto_pause_on_expired = FALSE)
			AND (a.overload_until IS NULL OR a.overload_until <= $3)
			AND %s
		ORDER BY ag.group_id ASC, ag.priority ASC, a.priority ASC, a.id ASC
	`, strings.ReplaceAll(accountSchedulableTempUnschedulableSQL(), "NOW()", "$3"), strings.ReplaceAll(accountSchedulableRateLimitSQL(), "NOW()", "$3")), pgsql.Array(groupIDs), domain.StatusActive, time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.GroupAccountCapacityRow, 0)
	for rows.Next() {
		var row domain.GroupAccountCapacityRow
		var extraRaw string
		if err := rows.Scan(
			&row.GroupID,
			&row.AccountID,
			&row.Concurrency,
			&extraRaw,
			&row.SessionWindowStart,
			&row.SessionWindowEnd,
			&row.SessionWindowStatus,
		); err != nil {
			return nil, err
		}
		if extraRaw != "" && extraRaw != "null" {
			var extra map[string]any
			if err := json.Unmarshal([]byte(extraRaw), &extra); err != nil {
				return nil, err
			}
			row.Extra = extra
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *accountRepository) ListSchedulableByPlatform(ctx context.Context, platform string) ([]domain.Account, error) {
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformEQ(platform),
			dbaccount.StatusEQ(domain.StatusActive),
			accountSchedulingSwitchPredicate(ctx),
			schedulableTempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			schedulableRateLimitPredicate(now),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]domain.Account, error) {
	// 单平台查询复用多平台逻辑，保持过滤条件与排序策略一致。
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      domain.StatusActive,
		schedulable: true,
		platforms:   []string{platform},
	})
}

func (r *accountRepository) ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]domain.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	// 仅返回可调度的活跃账号，并过滤处于过载/限流窗口的账号。
	// 代理与分组信息统一在 accountsToService 中批量加载，避免 N+1 查询。
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformIn(platforms...),
			dbaccount.StatusEQ(domain.StatusActive),
			accountSchedulingSwitchPredicate(ctx),
			schedulableTempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			schedulableRateLimitPredicate(now),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]domain.Account, error) {
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformEQ(platform),
			dbaccount.StatusEQ(domain.StatusActive),
			accountSchedulingSwitchPredicate(ctx),
			dbaccount.Not(dbaccount.HasAccountGroups()),
			schedulableTempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			schedulableRateLimitPredicate(now),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]domain.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformIn(platforms...),
			dbaccount.StatusEQ(domain.StatusActive),
			accountSchedulingSwitchPredicate(ctx),
			dbaccount.Not(dbaccount.HasAccountGroups()),
			schedulableTempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			schedulableRateLimitPredicate(now),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]domain.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	// 复用按分组查询逻辑，保证分组优先级 + 账号优先级的排序与筛选一致。
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      domain.StatusActive,
		schedulable: true,
		platforms:   platforms,
	})
}

// ListModelAvailabilityCandidates returns the persistently configured account
// pool used to decide whether a model is supported. Unlike scheduling queries,
// it intentionally ignores transient runtime state (rate limits, overload,
// temporary unschedulability, and expiry windows).
func (r *accountRepository) ListModelAvailabilityCandidates(
	ctx context.Context,
	groupID *int64,
	platforms []string,
	includeGrouped bool,
) ([]domain.Account, error) {
	if len(platforms) == 0 {
		return []domain.Account{}, nil
	}
	if groupID != nil {
		return r.queryAccountsByGroup(ctx, *groupID, accountGroupQueryOptions{
			status:               domain.StatusActive,
			schedulable:          true,
			ignoreTransientState: true,
			platforms:            platforms,
		})
	}

	preds := []dbpredicate.Account{
		dbaccount.StatusEQ(domain.StatusActive),
		accountSchedulingSwitchPredicate(ctx),
		dbaccount.PlatformIn(platforms...),
	}
	if !includeGrouped {
		preds = append(preds, dbaccount.Not(dbaccount.HasAccountGroups()))
	}
	accounts, err := r.client.Account.Query().
		Where(preds...).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	// 网关和人工连接测试均可能后返回较短的 429。OpenAI 只延长当前窗口，其他平台保持原语义。
	return r.setRateLimited(ctx, id, resetAt, dbaccount.Or(
		dbaccount.PlatformNEQ(domain.PlatformOpenAI),
		dbaccount.RateLimitResetAtIsNil(),
		dbaccount.RateLimitResetAtLT(resetAt),
	))
}

// SetRateLimitedIfLater atomically extends an account-level rate limit. Grok
// requests may finish concurrently, so an older response must not overwrite a
// later reset boundary observed by another request or instance.
func (r *accountRepository) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	return r.setRateLimited(ctx, id, resetAt, dbaccount.Or(
		dbaccount.RateLimitResetAtIsNil(),
		dbaccount.RateLimitResetAtLT(resetAt),
	))
}

func (r *accountRepository) setRateLimited(ctx context.Context, id int64, resetAt time.Time, guard dbpredicate.Account) error {
	now := time.Now()
	updated, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id), guard).
		SetRateLimitedAt(now).
		SetRateLimitResetAt(resetAt).
		Save(ctx)
	if err != nil {
		return err
	}
	if updated == 0 {
		// This instance may not have observed the later value written elsewhere.
		// Refresh its local scheduler snapshot even though no outbox event is needed.
		r.syncSchedulerAccountSnapshot(ctx, id)
		return nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue extended rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// ClearRateLimitIfObserved clears exactly the Grok rate-limit generation seen
// by a successful request. Matching both timestamps prevents a stale success
// from erasing a later clear/re-arm generation with an equal or shorter reset.
func (r *accountRepository) ClearRateLimitIfObserved(ctx context.Context, id int64, observedLimitedAt, observedResetAt time.Time) (bool, error) {
	updated, err := r.client.Account.Update().
		Where(
			dbaccount.IDEQ(id),
			dbaccount.PlatformEQ(domain.PlatformGrok),
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			dbaccount.RateLimitedAtEQ(observedLimitedAt),
			dbaccount.RateLimitResetAtEQ(observedResetAt),
		).
		ClearRateLimitedAt().
		ClearRateLimitResetAt().
		Save(ctx)
	if err != nil {
		return false, err
	}
	if updated == 0 {
		r.syncSchedulerAccountSnapshot(ctx, id)
		return false, nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue observed rate-limit clear failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return true, nil
}

func modelRateLimitPayload(resetAt time.Time, reason ...string) ([]byte, error) {
	now := time.Now().UTC()
	// JSONB 条件恢复按原始起止时间匹配，不截短 Retry-After，也不合并同秒的不同冷却。
	payload := map[string]string{
		"rate_limited_at":     now.Format(time.RFC3339Nano),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339Nano),
	}
	if len(reason) > 0 {
		if value := strings.TrimSpace(reason[0]); value != "" {
			payload["reason"] = value
		}
	}
	return json.Marshal(payload)
}

func (r *accountRepository) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	return r.setModelRateLimit(ctx, id, scope, resetAt, false, reason...)
}

func (r *accountRepository) ClearAnthropicOAuthRateLimitIfObserved(ctx context.Context, id int64, observedLimitedAt, observedResetAt time.Time) (bool, error) {
	updated, err := r.client.Account.Update().
		Where(
			dbaccount.IDEQ(id),
			dbaccount.PlatformEQ(domain.PlatformAnthropic),
			dbaccount.TypeEQ(domain.AccountTypeOAuth),
			dbaccount.RateLimitedAtEQ(observedLimitedAt),
			dbaccount.RateLimitResetAtEQ(observedResetAt),
		).
		ClearRateLimitedAt().
		ClearRateLimitResetAt().
		Save(ctx)
	if err != nil {
		return false, err
	}
	if updated > 0 {
		if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue Anthropic rate-limit clear failed: account=%d err=%v", id, err)
		}
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return updated > 0, nil
}

// SetModelRateLimitIfLater extends a model cooldown in the same SQL statement.
// Explicit resets and recovery continue to use SetModelRateLimit.
func (r *accountRepository) SetModelRateLimitIfLater(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	return r.setModelRateLimit(ctx, id, scope, resetAt, true, reason...)
}

func (r *accountRepository) setModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, onlyExtend bool, reason ...string) error {
	if scope == "" {
		return nil
	}
	raw, err := modelRateLimitPayload(resetAt, reason...)
	if err != nil {
		return err
	}

	// 同模型的明确 429 只能被更晚的明确期限替代。兜底不得覆盖尚未到期的上游指令。
	var keepAfter *time.Time
	if len(reason) > 0 && domain.IsOpenAIQuotaModelRateLimitReason(reason[0]) {
		cutoff := resetAt
		if reason[0] != domain.OpenAIModelRateLimitReason {
			cutoff = time.Now()
		}
		keepAfter = &cutoff
	}

	client := clientFromContext(ctx, r.client)
	// 兼容旧快照，按 PostgreSQL 的微秒精度比较。无有效截止时间时允许写入。
	const currentReset = `(jsonb_path_query_first_tz(to_jsonb(replace(replace(regexp_replace(
		extra->'model_rate_limits'->$1->>'rate_limit_reset_at', '(\.[0-9]{6})[0-9]+', '\1'),
		'T', ' '), 'Z', '+00:00')), '$.datetime()', '{}', true) #>> '{}')::timestamptz`
	query := `UPDATE accounts SET
			extra = jsonb_set(
				jsonb_set(COALESCE(extra, '{}'::jsonb), '{model_rate_limits}'::text[], COALESCE(extra->'model_rate_limits', '{}'::jsonb), true),
				ARRAY['model_rate_limits', $1]::text[],
				CASE WHEN $4::timestamptz IS NOT NULL AND extra->'model_rate_limits'->$1->>'reason' = $5
					AND ` + currentReset + ` >= $4
					THEN extra->'model_rate_limits'->$1 ELSE $2::jsonb END,
				true
			),
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL`
	args := []any{scope, raw, id, keepAfter, domain.OpenAIModelRateLimitReason}
	if onlyExtend {
		query += ` AND COALESCE(` + currentReset + ` < $6::timestamptz, true)`
		args = append(args, resetAt)
	}
	result, err := client.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		if onlyExtend {
			r.syncSchedulerAccountSnapshot(ctx, id)
			return nil
		}
		return domain.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue model rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) SetOverloaded(ctx context.Context, id int64, until time.Time) error {
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetOverloadUntil(until).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue overload failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	result, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = $1,
			temp_unschedulable_reason = $2,
			updated_at = NOW()
		WHERE id = $3
			AND deleted_at IS NULL
			AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until < $1)
			AND NOT EXISTS (
				SELECT 1 FROM settings
				WHERE key = $4 AND value = 'false'
			)
	`, until, reason, id, domain.SettingKeyGlobalTempUnschedulableEnabled)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected <= 0 {
		return nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue temp unschedulable failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) SetGrokCredentialTempUnschedulableIfMatch(
	ctx context.Context,
	id int64,
	snapshot ports.GrokCredentialMutationSnapshot,
	until time.Time,
	reason string,
) (bool, error) {
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
		UPDATE accounts AS a
		SET temp_unschedulable_until = CASE
				WHEN a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1 THEN $1
				ELSE a.temp_unschedulable_until
			END,
			temp_unschedulable_reason = $2,
			updated_at = NOW()
		WHERE a.id = $3
			AND a.deleted_at IS NULL
			AND a.status = $4
			AND a.platform = $5
			AND a.type = $6
			AND a.schedulable IS TRUE
			AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())
			AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= NOW())
			AND (a.overload_until IS NULL OR a.overload_until <= NOW())
			AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > NOW())
			AND a.credentials = $7::jsonb
			AND a.proxy_id IS NOT DISTINCT FROM $8
		RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`, until, reason, id, domain.StatusActive, domain.PlatformGrok, domain.AccountTypeOAuth,
		snapshot.CredentialsJSON, snapshot.ProxyID, domain.SchedulerOutboxEventAccountChanged)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, id)
	return true, nil
}

func (r *accountRepository) ClearAllTempUnschedulable(ctx context.Context) ([]int64, error) {
	rows, err := r.sql.QueryContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = NULL,
			temp_unschedulable_reason = NULL,
			updated_at = NOW()
		WHERE deleted_at IS NULL
			AND (temp_unschedulable_until IS NOT NULL OR temp_unschedulable_reason IS NOT NULL)
		RETURNING id
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	accountIDs := make([]int64, 0)
	for rows.Next() {
		var accountID int64
		if err := rows.Scan(&accountID); err != nil {
			return nil, err
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(accountIDs) == 0 {
		return accountIDs, nil
	}

	payload := map[string]any{"account_ids": accountIDs}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountBulkChanged, nil, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear all temp unschedulable failed: err=%v", err)
	}
	r.syncSchedulerAccountSnapshots(ctx, accountIDs)
	return accountIDs, nil
}

func (r *accountRepository) ClearTempUnschedulable(ctx context.Context, id int64) error {
	_, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = NULL,
			temp_unschedulable_reason = NULL,
			updated_at = NOW()
		WHERE id = $1
			AND deleted_at IS NULL
	`, id)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear temp unschedulable failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) ClearRateLimit(ctx context.Context, id int64) error {
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		ClearRateLimitedAt().
		ClearRateLimitResetAt().
		ClearOverloadUntil().
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) ClearAntigravityQuotaScopes(ctx context.Context, id int64) error {
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(
		ctx,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) - 'antigravity_quota_scopes', updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
		id,
	)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear quota scopes failed: account=%d err=%v", id, err)
	}
	return nil
}

func (r *accountRepository) ClearModelRateLimits(ctx context.Context, id int64) error {
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(
		ctx,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) - 'model_rate_limits', updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
		id,
	)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear model rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// ClearModelRateLimitIfUnchanged removes one model_rate_limits scope only while
// its stored reason, rate_limited_at and rate_limit_reset_at still equal the
// snapshot the caller observed. A limit written concurrently by another request
// changes rate_limited_at, so it is never cleared by a stale recovery signal.
func (r *accountRepository) ClearModelRateLimitIfUnchanged(ctx context.Context, id int64, expected domain.ModelRateLimitSnapshot) (bool, error) {
	scope := strings.TrimSpace(expected.Scope)
	if id <= 0 || scope == "" || expected.Reason == "" || expected.RateLimitedAt == "" || expected.RateLimitResetAt == "" {
		return false, nil
	}
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(ctx, `
		WITH updated AS (
		UPDATE accounts SET
			extra = jsonb_set(extra, '{model_rate_limits}'::text[], (extra->'model_rate_limits') - $1::text, true),
			updated_at = NOW()
		WHERE id = $2
			AND deleted_at IS NULL
			AND extra->'model_rate_limits'->$1->>'reason' = $3
			AND extra->'model_rate_limits'->$1->>'rate_limited_at' = $4
			AND extra->'model_rate_limits'->$1->>'rate_limit_reset_at' = $5
		RETURNING id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $6, updated.id, NULL, NULL FROM updated
	`, scope, id, expected.Reason, expected.RateLimitedAt, expected.RateLimitResetAt, domain.SchedulerOutboxEventAccountChanged)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return true, nil
}

func (r *accountRepository) UpdateSessionWindow(ctx context.Context, id int64, start, end *time.Time, status string) error {
	builder := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetSessionWindowStatus(status)
	if start != nil {
		builder.SetSessionWindowStart(*start)
	}
	if end != nil {
		builder.SetSessionWindowEnd(*end)
	}
	_, err := builder.Save(ctx)
	if err != nil {
		return err
	}
	// 触发调度器缓存更新（仅当窗口时间有变化时）
	if start != nil || end != nil {
		if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue session window update failed: account=%d err=%v", id, err)
		}
	}
	return nil
}

func (r *accountRepository) UpdateSessionWindowEnd(ctx context.Context, id int64, end time.Time) error {
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetSessionWindowStart(end.Add(-5 * time.Hour)).
		SetSessionWindowEnd(end).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue session window end update failed: account=%d err=%v", id, err)
	}
	return nil
}

func (r *accountRepository) SetSchedulable(ctx context.Context, id int64, schedulable bool) error {
	// 普通开关（包括余额不足停调）接管调度后，旧探针不再拥有恢复权。
	return r.SetSchedulableWithReason(ctx, id, schedulable, "")
}

func hasProtectedSchedulingState(extra map[string]any) bool {
	source := extra[domain.AccountAutoEnableSourceExtraKey]
	return source == domain.AccountAutoEnableSourceQualityProbe || source == domain.AccountAutoEnableSourceManual ||
		source == domain.AccountAutoEnableSourceInspection
}

// 其他策略接管时撤销探针恢复权，保留独立的额度熔断标记。
const qualityPauseKeysToRevokeSQL = `(CASE WHEN extra ->> '` + domain.AccountAutoEnableSourceExtraKey + `' IN ('` + domain.AccountAutoEnableSourceQualityProbe + `', '` + domain.AccountAutoEnableSourceManual + `')
	THEN ARRAY['` + domain.AccountAutoEnableSourceExtraKey + `', '` + domain.AccountSchedulingDisabledReasonExtraKey + `']
	ELSE ARRAY[]::text[] END)`

// 手动停调时不沿用旧计数。即使还没完成首次复测，再次关闭也能让在途结果失效。
const manualPauseExtraSQL = `jsonb_build_object(
	'` + domain.AccountAutoEnableSourceExtraKey + `', '` + domain.AccountAutoEnableSourceManual + `',
	'` + domain.AccountQualityAnswerStreakExtraKey + `', jsonb_build_object('reset_at', clock_timestamp())
)`

const manualPauseIfActiveSQL = `(CASE WHEN status = '` + domain.StatusActive + `' THEN ` + manualPauseExtraSQL + ` ELSE '{}'::jsonb END)`

// SetSchedulableWithReason atomically updates the scheduling flag, its
// administrator-visible reason, and the scheduler outbox event.
func (r *accountRepository) SetSchedulableWithReason(ctx context.Context, id int64, schedulable bool, reason string) error {
	return r.SetSchedulableWithReasonAndAutoEnable(ctx, id, schedulable, reason, "", nil)
}

// SetSchedulableWithReasonAndAutoEnable atomically updates the persistent
// scheduling state and its optional OAuth quota recovery marker.
// 人工或其他策略接管后只重置探针连续计数，历史点保留。
func (r *accountRepository) SetSchedulableWithReasonAndAutoEnable(
	ctx context.Context,
	id int64,
	schedulable bool,
	reason string,
	autoEnableSource string,
	autoEnableAt *time.Time,
) error {
	return r.setSchedulingState(ctx, id, schedulable, reason, autoEnableSource, autoEnableAt, nil)
}

// 延迟返回的旧请求不能覆盖管理员停调、已换绑的订阅或其他策略的暂停。
func (r *accountRepository) PauseSIWCUsageLimit(ctx context.Context, observed *domain.Account) error {
	if !observed.IsOpenAISIWC() || !observed.Schedulable || observed.Status != domain.StatusActive {
		return domain.ErrAccountPauseSuperseded
	}
	subject := strings.TrimSpace(observed.GetCredential("siwc_subject"))
	clientID := strings.TrimSpace(observed.GetCredential("client_id"))
	hostID := strings.TrimSpace(observed.GetCredential("siwc_host_id"))
	// 与 ValidateOpenAIOAuthRefreshPrincipal 使用同一组身份字段，缺失时不按 ID 猜测。
	if subject == "" || clientID == "" || hostID == "" {
		return domain.ErrAccountPauseSuperseded
	}
	identityJSON, err := json.Marshal(map[string]any{
		"siwc_subject":   subject,
		"client_id":      clientID,
		"siwc_host_id":   hostID,
		"_token_version": observed.Credentials["_token_version"],
	})
	if err != nil {
		return err
	}
	identity := string(identityJSON)
	return r.setSchedulingState(ctx, observed.ID, false, "SIWC 共享额度已用尽",
		domain.AccountPauseSourceSIWCUsageLimit, nil, identity)
}

func (r *accountRepository) setSchedulingState(ctx context.Context, id int64, schedulable bool, reason, autoEnableSource string, autoEnableAt *time.Time, siwcIdentity any) error {
	if r == nil || r.sql == nil {
		return fmt.Errorf("account repository SQL executor is unavailable")
	}
	var autoEnableAtUnix int64
	if autoEnableAt != nil {
		autoEnableAtUnix = autoEnableAt.Unix()
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a
			SET schedulable = $1,
				extra = (
					CASE
						WHEN $2 = '' THEN COALESCE(a.extra, '{}'::jsonb) - $3
						ELSE jsonb_set(COALESCE(a.extra, '{}'::jsonb), ARRAY[$3]::text[], to_jsonb($2::text), true)
					END
					- $4
					- $5
					- $10::text
				)
				|| CASE WHEN $6 = '' THEN '{}'::jsonb
					WHEN $6 = '`+domain.AccountAutoEnableSourceManual+`' THEN `+manualPauseIfActiveSQL+`
					ELSE jsonb_build_object($4, $6) END
				|| CASE WHEN $7 = 0 THEN '{}'::jsonb ELSE jsonb_build_object($5, $7) END,
				updated_at = NOW()
			WHERE a.id = $8
				AND a.deleted_at IS NULL
				AND ($11::jsonb IS NULL OR (
					a.schedulable AND a.status = 'active' AND a.platform = 'openai' AND a.type = 'oauth'
					AND lower(btrim(a.credentials->>'auth_mode')) = 'siwc'
					AND a.credentials @> ($11::jsonb - '_token_version')
					AND (a.credentials->>'_token_version') IS NOT DISTINCT FROM ($11::jsonb->>'_token_version')
				))
				-- 请求返回时账号可能已被人工或其他策略停调。熔断只可首次停调或续写自己的暂停。
				AND ($6 <> '`+domain.AccountAutoEnableSourceOpenAIOAuthFailure+`' OR (
					a.platform = 'openai' AND a.type = 'oauth' AND a.status = 'active'
					AND (a.schedulable OR a.extra ->> $4 = $6)
				))
			RETURNING a.id
		), guard_revoked AS (
			UPDATE external_authorization_registrations AS guard
			SET pause_version = NULL, updated_at = NOW()
			FROM updated
			WHERE guard.account_id = updated.id
			RETURNING guard.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`,
		schedulable,
		reason,
		domain.AccountSchedulingDisabledReasonExtraKey,
		gatewayprotocol.AccountAutoEnableSourceExtraKey,
		gatewayprotocol.AccountAutoEnableAtExtraKey,
		autoEnableSource,
		autoEnableAtUnix,
		id,
		domain.SchedulerOutboxEventAccountChanged,
		domain.AccountQualityAnswerStreakExtraKey,
		siwcIdentity,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		if autoEnableSource == domain.AccountAutoEnableSourceOpenAIOAuthFailure || siwcIdentity != nil {
			return domain.ErrAccountPauseSuperseded
		}
		return domain.ErrAccountNotFound
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, id)
	return nil
}

// 同一条语句保存调度变化、实际发生时间和 outbox。恢复时必须匹配发题时的来源。
func (r *accountRepository) setQualityProbePaused(ctx context.Context, observed *domain.Account, paused bool) (bool, error) {
	if r == nil || r.sql == nil {
		return false, fmt.Errorf("account repository SQL executor is unavailable")
	}
	source := domain.AccountAutoEnableSourceQualityProbe
	if !paused && observed.ManuallyPaused() {
		source = domain.AccountAutoEnableSourceManual
	} else if !paused && observed.SIWCUsagePaused() {
		source = domain.AccountPauseSourceSIWCUsageLimit
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a
			SET schedulable = NOT $1::boolean,
				extra = CASE WHEN $1 THEN
					COALESCE(a.extra, '{}'::jsonb) || jsonb_build_object($2::text, $3::text, $4::text, $5::text, $10::text, clock_timestamp())
				ELSE
					(a.extra - $2::text - $4::text) || jsonb_build_object($11::text, clock_timestamp())
				END,
				updated_at = NOW()
			WHERE a.id = $6
				AND a.deleted_at IS NULL
				AND a.status = $7
				AND (a.expires_at IS NULL OR a.expires_at > NOW())
				AND a.schedulable = $1
				AND a.extra ->> $8::text IS NULL
				AND CASE WHEN $1 THEN COALESCE(a.extra ->> $2, '') = ''
					ELSE a.extra ->> $2 = $3 END
			RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`,
		paused,
		gatewayprotocol.AccountAutoEnableSourceExtraKey,
		source,
		domain.AccountSchedulingDisabledReasonExtraKey,
		"质量探针：连续答错达到停调阈值",
		observed.ID,
		domain.StatusActive,
		gatewayprotocol.AccountAutoEnableAtExtraKey,
		domain.SchedulerOutboxEventAccountChanged,
		domain.AccountQualityPausedAtExtraKey,
		domain.AccountQualityResumedAtExtraKey,
	)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, observed.ID)
	return true, nil
}

// AutoEnableOpenAIOAuthAccountIfMarked restores one account only while the
// OAuth failure-circuit marker is still present. A concurrent manual pause
// clears that marker and therefore wins this compare-and-set race.
// 额度恢复仅解除熔断停调，独立的 429 冷却仍按自身截止时间生效。
func (r *accountRepository) AutoEnableOpenAIOAuthAccountIfMarked(ctx context.Context, id int64) (bool, error) {
	if r == nil || r.sql == nil {
		return false, fmt.Errorf("account repository SQL executor is unavailable")
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a
			SET schedulable = TRUE,
				extra = COALESCE(a.extra, '{}'::jsonb) - $1 - $2 - $3,
				updated_at = NOW()
			WHERE a.id = $4
				AND a.deleted_at IS NULL
				AND a.platform = $5
				AND a.type = $6
				AND a.status = $7
				AND a.schedulable = FALSE
				AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > NOW())
				AND a.extra ->> $2 = $8
			RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`,
		domain.AccountSchedulingDisabledReasonExtraKey,
		gatewayprotocol.AccountAutoEnableSourceExtraKey,
		gatewayprotocol.AccountAutoEnableAtExtraKey,
		id,
		domain.PlatformOpenAI,
		domain.AccountTypeOAuth,
		domain.StatusActive,
		gatewayprotocol.AccountAutoEnableSourceOpenAIOAuthFailure,
		domain.SchedulerOutboxEventAccountChanged,
	)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, id)
	return true, nil
}

// AutoEnableOpenAIOAuthAccountsAfterQuotaReset restores a bounded batch whose
// upstream-confirmed quota reset deadline has elapsed.
// 锁定本轮已到期的标记；正在重新熔断或被人工接管的账号留给下一轮复核。
func (r *accountRepository) AutoEnableOpenAIOAuthAccountsAfterQuotaReset(ctx context.Context, now time.Time, limit int) ([]int64, error) {
	if r == nil || r.sql == nil {
		return nil, fmt.Errorf("account repository SQL executor is unavailable")
	}
	if limit <= 0 {
		return []int64{}, nil
	}
	rows, err := r.sql.QueryContext(ctx, `
		WITH candidates AS MATERIALIZED (
			SELECT a.id
			FROM accounts AS a
			WHERE a.deleted_at IS NULL
				AND a.platform = $1
				AND a.type = $2
				AND a.status = $3
				AND a.schedulable = FALSE
				AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > $7)
				AND a.extra ->> $4 = $5
				AND CASE
					WHEN jsonb_typeof(a.extra -> $6) = 'number'
						AND a.extra ->> $6 ~ '^[0-9]{1,19}$'
					THEN (a.extra ->> $6)::numeric <= EXTRACT(EPOCH FROM $7)
					ELSE FALSE
				END
			ORDER BY a.id
			LIMIT $8
			FOR UPDATE SKIP LOCKED
		), updated AS (
			UPDATE accounts AS a
			SET schedulable = TRUE,
				extra = COALESCE(a.extra, '{}'::jsonb) - $9 - $4 - $6,
				updated_at = NOW()
			FROM candidates
			WHERE a.id = candidates.id
			RETURNING a.id
		), outboxed AS (
			INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
			SELECT $10, updated.id, NULL, NULL FROM updated
			RETURNING account_id
		)
		SELECT id FROM updated ORDER BY id
	`,
		domain.PlatformOpenAI,
		domain.AccountTypeOAuth,
		domain.StatusActive,
		gatewayprotocol.AccountAutoEnableSourceExtraKey,
		gatewayprotocol.AccountAutoEnableSourceOpenAIOAuthFailure,
		gatewayprotocol.AccountAutoEnableAtExtraKey,
		now,
		limit,
		domain.AccountSchedulingDisabledReasonExtraKey,
		domain.SchedulerOutboxEventAccountChanged,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	accountIDs := make([]int64, 0)
	for rows.Next() {
		var accountID int64
		if err := rows.Scan(&accountID); err != nil {
			return nil, err
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(accountIDs) == 0 {
		return accountIDs, nil
	}
	r.syncSchedulerAccountSnapshots(ctx, accountIDs)
	return accountIDs, nil
}

func (r *accountRepository) AutoPauseExpiredAccounts(ctx context.Context, now time.Time) (int64, error) {
	rows, err := r.sql.QueryContext(ctx, `
		UPDATE accounts
		SET schedulable = FALSE,
			updated_at = NOW()
		WHERE deleted_at IS NULL
			AND schedulable = TRUE
			AND auto_pause_on_expired = TRUE
			AND expires_at IS NOT NULL
			AND expires_at <= $1
		RETURNING id
	`, now)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = rows.Close()
	}()

	accountIDs := make([]int64, 0)
	for rows.Next() {
		var accountID int64
		if err := rows.Scan(&accountID); err != nil {
			return 0, err
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	if len(accountIDs) > 0 {
		// 只刷新本次暂停的账号及其所属分组，避免少量账号到期触发所有调度桶重建。
		payload := map[string]any{"account_ids": accountIDs}
		if err := enqueueSchedulerOutbox(ctx, r.sql, domain.SchedulerOutboxEventAccountBulkChanged, nil, nil, payload); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue auto pause account changes failed: err=%v", err)
		}
	}
	return int64(len(accountIDs)), nil
}
