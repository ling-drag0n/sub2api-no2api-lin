package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbaccountgroup "github.com/DR-lin-eng/sub2api-no2api/ent/accountgroup"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// 原分组 ID 沿用旧格式。另存每个绑定的实际优先级，避免恢复时把 7、35 重排成 1、2。
const qualityOriginalPrioritiesKey = "account_quality_original_group_priorities"

func (r *accountRepository) syncQualitySnapshotAfterCommit(ctx context.Context, id int64) {
	if r.schedulerCache == nil {
		return
	}
	if outer := dbent.TxFromContext(ctx); outer != nil {
		outer.OnCommit(func(next dbent.Committer) dbent.Committer {
			return dbent.CommitFunc(func(commitCtx context.Context, tx *dbent.Tx) error {
				if err := next.Commit(commitCtx, tx); err != nil {
					return err
				}
				r.syncSchedulerAccountSnapshotDetached(commitCtx, id)
				return nil
			})
		})
		return
	}
	// 仅持有事务客户端时没有可在提交后独立读取的连接，交由 outbox 同步。
	if _, bound := r.sql.(*dbent.Tx); !bound {
		r.syncSchedulerAccountSnapshotDetached(ctx, id)
	}
}

// 同一行可能已重新授权或换了代理。只有同一目标的结果才能写历史、推进计数或执行动作。
const qualityProbeTargetSQL = `a.id = $2 AND a.deleted_at IS NULL AND a.parent_account_id IS NULL
	AND a.platform = $3 AND a.type = $4 AND a.credentials = $5::jsonb
	AND a.proxy_id IS NOT DISTINCT FROM $6`

// 首参是本次写入值，$2–$6 与 qualityProbeTargetSQL 一一对应。
func qualityProbeTargetArgs(a *domain.Account, value any) ([]any, error) {
	credentials, err := json.Marshal(normalizeJSONMap(a.Credentials))
	if err != nil {
		return nil, err
	}
	return []any{value, a.ID, a.Platform, a.Type, string(credentials), a.ProxyID}, nil
}

// SetQualityProbeCooldown 将目标校验、冷却和调度事件放在同一条语句中。
// 不依赖 updated_at，避免用量、最后使用时间等无关更新吞掉真实的故障。
func (r *accountRepository) SetQualityProbeCooldown(ctx context.Context, a *domain.Account, cooldown scheduler.QualityProbeCooldown) (bool, error) {
	args, err := qualityProbeTargetArgs(a, cooldown.Until)
	if err != nil {
		return false, err
	}
	args = append(args, domain.StatusActive, domain.SchedulerOutboxEventAccountChanged)
	var fields, guard string
	switch {
	case cooldown.Model != "":
		raw, err := modelRateLimitPayload(cooldown.Until, cooldown.Reason)
		if err != nil {
			return false, err
		}
		limits, _ := a.Extra[domain.ModelRateLimitsKey].(map[string]any)
		seen, err := json.Marshal(limits[cooldown.Model])
		if err != nil {
			return false, err
		}
		args[0] = string(raw)
		args = append(args, cooldown.Model, string(seen))
		fields = `extra = jsonb_set(COALESCE(a.extra, '{}'::jsonb), '{model_rate_limits}',
			COALESCE(a.extra -> 'model_rate_limits', '{}'::jsonb) || jsonb_build_object($9::text, $1::jsonb))`
		guard = `COALESCE(a.extra -> 'model_rate_limits' -> $9::text, 'null'::jsonb) = $10::jsonb`
	case cooldown.Kind == scheduler.ProbeRateLimit:
		fields = `rate_limited_at = NOW(), rate_limit_reset_at = $1`
		guard = `a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at < $1`
	case cooldown.Kind == scheduler.ProbeOverload:
		fields = `overload_until = $1`
		guard = `a.overload_until IS NULL OR a.overload_until < $1`
	case cooldown.Kind == scheduler.ProbeTemporary || cooldown.Kind == scheduler.ProbeOAuth401:
		args = append(args, cooldown.Reason)
		fields = `temp_unschedulable_until = $1, temp_unschedulable_reason = $9`
		guard = `a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1`
	default:
		return false, errors.New("invalid quality probe cooldown")
	}
	if cooldown.Kind == scheduler.ProbeTemporary || cooldown.Kind == scheduler.ProbeOAuth401 {
		guard = `(` + guard + `) AND NOT EXISTS (SELECT 1 FROM settings WHERE key = '` + domain.SettingKeyGlobalTempUnschedulableEnabled + `' AND value = 'false')`
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a SET `+fields+`, updated_at = NOW()
			WHERE `+qualityProbeTargetSQL+` AND a.status = $7 AND (`+guard+`)
			RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id) SELECT $8, id FROM updated
	`, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	r.syncQualitySnapshotAfterCommit(ctx, a.ID)
	return true, nil
}

// SaveQualityProbeResult 只接受发起探测时的调度归属和计数版本。
// 普通观测只需一次条件更新。需要停调或恢复时，结果与调度 outbox 在同一事务提交。
func (r *accountRepository) SaveQualityProbeResult(ctx context.Context, target *appaccounts.QualityProbeTarget, updates map[string]any, pause *bool) (appaccounts.QualityProbeSaveResult, error) {
	if target == nil {
		return appaccounts.QualityProbeSkipped, domain.ErrAccountNilInput
	}
	observed := &target.Account
	payload, err := json.Marshal(updates)
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	args, err := qualityProbeTargetArgs(observed, string(payload))
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	// 比较发题模型及调度器认可的归一化键、家族键，不受无关模型并发限流影响。
	limits, _ := observed.Extra[domain.ModelRateLimitsKey].(map[string]any)
	scopes := map[string]any{target.MappedModel: limits[target.MappedModel]}
	for _, key := range observed.ModelRateLimitScopes(ctx, target.RequestedModel) {
		scopes[key] = limits[key]
	}
	// 绘图期间实时额度可能已刷新。只比较将被本轮覆盖的字段（时间戳只有秒精度），
	// 有更新就保留实时快照，不影响答卷和调度判断。
	seenUsage := make(map[string]any, len(target.UsageUpdates))
	for key := range target.UsageUpdates {
		seenUsage[key] = observed.Extra[key]
	}
	expected, err := json.Marshal(map[string]any{
		"quality": map[string]any{
			"owner":   observed.Extra[domain.AccountAutoEnableSourceExtraKey],
			"streak":  observed.Extra[domain.AccountQualityAnswerStreakExtraKey],
			"checked": observed.Extra[domain.AccountQualityLastCheckedExtraKey],
		},
		"limits": scopes, "seen_usage": seenUsage, "usage": normalizeJSONMap(target.UsageUpdates),
	})
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	args = append(args, string(expected))
	client := clientFromContext(ctx, r.client)
	var tx *dbent.Tx
	if pause != nil && dbent.TxFromContext(ctx) == nil {
		tx, err = client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return appaccounts.QualityProbeSkipped, err
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			client = tx.Client()
		}
	}
	// 复测失败可能已写入冷却。允许同一停调来源清零成功次数，累计或恢复仍须通过冷却检查。
	resetSIWC := pause == nil && observed.SIWCUsagePaused() && updates[domain.AccountQualityPassesExtraKey] == 0
	result, err := client.ExecContext(ctx, `
		UPDATE accounts AS a
		SET extra = COALESCE(a.extra, '{}'::jsonb) || $1::jsonb ||
			CASE WHEN $7::jsonb -> 'usage' = '{}'::jsonb OR EXISTS (
				SELECT 1 FROM jsonb_each($7::jsonb -> 'seen_usage') AS field
				WHERE COALESCE(a.extra -> field.key, 'null'::jsonb) <> field.value
			) THEN '{}'::jsonb ELSE `+codexUsagePatchSQL("a.extra", "$7::jsonb -> 'usage'")+` END,
			updated_at = NOW()
		WHERE `+qualityProbeTargetSQL+` AND a.status = $8 AND a.schedulable = $9
			AND (a.expires_at IS NULL OR a.expires_at > NOW())
			AND jsonb_build_object(
				'owner', a.extra -> '`+domain.AccountAutoEnableSourceExtraKey+`',
				'streak', a.extra -> '`+domain.AccountQualityAnswerStreakExtraKey+`',
				'checked', a.extra -> '`+domain.AccountQualityLastCheckedExtraKey+`'
			) = $7::jsonb -> 'quality'
			AND ($10::boolean OR (
				(a.overload_until IS NULL OR a.overload_until <= NOW())
				AND `+accountSchedulableRateLimitSQL()+`
				AND `+accountSchedulableTempUnschedulableSQL()+`
				AND NOT EXISTS (
					SELECT 1 FROM jsonb_each($7::jsonb -> 'limits') AS scope
					WHERE COALESCE(a.extra -> 'model_rate_limits' -> scope.key, 'null'::jsonb) <> scope.value
				)
			))
	`, append(args, domain.StatusActive, observed.Schedulable, resetSIWC)...)
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	saved := appaccounts.QualityProbeSaved
	if affected == 0 {
		// 冷却只冻结计数；人工接管会清除或替换计数指纹。和历史写入一起判断，避免回读竞态。
		var sameStreak bool
		err = scanSingleRow(ctx, client, `
			UPDATE accounts AS a SET extra = COALESCE(extra, '{}'::jsonb) ||
				jsonb_build_object(
					'`+domain.AccountQualityHistoryExtraKey+`', $1::jsonb -> '`+domain.AccountQualityHistoryExtraKey+`',
					'`+domain.AccountQualityLastCheckedExtraKey+`', $1::jsonb -> '`+domain.AccountQualityLastCheckedExtraKey+`'),
				updated_at = NOW()
			WHERE `+qualityProbeTargetSQL+`
				AND COALESCE(extra -> '`+domain.AccountQualityLastCheckedExtraKey+`', 'null'::jsonb) = $7::jsonb -> 'quality' -> 'checked'
			RETURNING COALESCE(extra -> '`+domain.AccountQualityAnswerStreakExtraKey+`', 'null'::jsonb) = $7::jsonb -> 'quality' -> 'streak'
		`, args, &sameStreak)
		if errors.Is(err, sql.ErrNoRows) {
			return appaccounts.QualityProbeSuperseded, nil
		}
		if err != nil {
			return appaccounts.QualityProbeSkipped, err
		}
		saved = appaccounts.QualityProbeSkipped
		if !sameStreak {
			saved = appaccounts.QualityProbeStreakReset
		}
	} else if pause != nil {
		// 使用当前事务的连接，不在提交前对外发布缓存快照。
		scoped := newAccountRepositoryWithSQL(client, client, nil)
		saved, err = scoped.applyQualityPause(ctx, observed, *pause)
	}
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return appaccounts.QualityProbeSkipped, err
		}
	}
	r.syncQualitySnapshotAfterCommit(ctx, observed.ID)
	return saved, nil
}

func (r *accountRepository) applyQualityPause(ctx context.Context, observed *domain.Account, pause bool) (appaccounts.QualityProbeSaveResult, error) {
	if pause {
		// 先按固定顺序锁定当前绑定的分组，再用新语句读取余量。
		// 同组并发停调时，等待者必须看到前一个事务已提交的结果。
		groups, err := queryLockedAccountIDs(ctx, r.client, `
			SELECT g.id FROM groups g
			JOIN account_groups ag ON ag.group_id = g.id
			WHERE ag.account_id = $1 AND g.deleted_at IS NULL AND g.status = $2
			ORDER BY g.id FOR NO KEY UPDATE OF g
		`, observed.ID, domain.StatusActive)
		if err != nil {
			return appaccounts.QualityProbeSkipped, err
		}
		var policy domain.OpsOpenAIAccountQuotaAutoPauseSettings
		if observed.IsOpenAI() && len(groups) > 0 {
			policy, err = r.quotaPauseSettings(ctx)
			if err != nil {
				return appaccounts.QualityProbeSkipped, err
			}
		}
		for _, groupID := range groups {
			available, err := r.qualityGroupHasBackup(ctx, groupID, observed, policy)
			if err != nil {
				return appaccounts.QualityProbeSkipped, err
			}
			if !available {
				return appaccounts.QualityProbeKeptLastAccount, nil
			}
		}
	}
	changed, err := r.setQualityProbePaused(ctx, observed, pause)
	if err != nil || !changed {
		return appaccounts.QualityProbeActionSkipped, err
	}
	return appaccounts.QualityProbeSaved, nil
}

func (r *accountRepository) qualityGroupHasBackup(ctx context.Context, groupID int64, observed *domain.Account, policy domain.OpsOpenAIAccountQuotaAutoPauseSettings) (bool, error) {
	// 复用调度筛选，额度周期交给领域规则判断。只读必要字段，不加载整组凭据。
	const batch = 16
	now := time.Now()
	query := r.schedulableAccountsQuery(ctx, now).Where(
		dbaccount.IDNEQ(observed.ID),
		dbaccount.PlatformEQ(observed.Platform),
		dbaccount.ParentAccountIDIsNil(),
		dbaccount.HasAccountGroupsWith(dbaccountgroup.GroupIDEQ(groupID)),
	).Order(dbent.Asc(dbaccount.FieldID)).Select(dbaccount.FieldType, dbaccount.FieldExtra)
	for offset := 0; ; offset += batch {
		candidates, err := query.Clone().Offset(offset).Limit(batch).All(ctx)
		if err != nil {
			return false, err
		}
		for _, candidate := range candidates {
			a := domain.Account{Platform: observed.Platform, Type: candidate.Type, Extra: candidate.Extra}
			if a.IsOpenAIOAuth() && scheduler.EvaluateOpenAIQuotaPause(&a, policy, now).Window != "" {
				continue
			}
			if !a.SupportsAccountQuota() || !a.IsQuotaExceeded() {
				return true, nil
			}
		}
		if len(candidates) < batch {
			return false, nil
		}
	}
}

// BindQualityGroups replaces the quality-routing bindings only while the
// account and its routing markers still match the probe snapshot. The account
// row and current join rows are locked in one transaction so an administrator
// changing groups during a probe wins instead of being overwritten by a stale
// probe result.
func (r *accountRepository) BindQualityGroups(ctx context.Context, target *appaccounts.QualityProbeTarget, groupIDs []int64, markers map[string]any) (bool, error) {
	if target == nil {
		return false, domain.ErrAccountNilInput
	}
	observed := &target.Account
	if r == nil || r.client == nil {
		return false, errors.New("account repository Ent client is unavailable")
	}

	baseCtx := ctx
	contextTx := dbent.TxFromContext(ctx)
	client := clientFromContext(ctx, r.client)
	var tx *dbent.Tx
	if contextTx == nil {
		var err error
		tx, err = r.client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return false, err
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			ctx = dbent.NewTxContext(ctx, tx)
			client = tx.Client()
		}
	}

	locked, err := client.Account.Query().
		Where(dbaccount.IDEQ(observed.ID), dbaccount.DeletedAtIsNil()).
		ForUpdate().
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	now := time.Now()
	current := accountEntityToService(locked)
	if locked.Status != domain.StatusActive ||
		!locked.Schedulable ||
		(locked.ExpiresAt != nil && !locked.ExpiresAt.After(now)) ||
		current.InSchedulingCooldown(now) || current.IsModelRateLimitedAt(ctx, target.RequestedModel, now) ||
		locked.ParentAccountID != nil || !reflect.DeepEqual(observed.ProxyID, locked.ProxyID) ||
		!reflect.DeepEqual(normalizeJSONMap(observed.Credentials), normalizeJSONMap(locked.Credentials)) ||
		locked.Platform != observed.Platform ||
		locked.Type != observed.Type {
		return false, nil
	}

	entries, err := client.AccountGroup.Query().
		Where(dbaccountgroup.AccountIDEQ(observed.ID)).
		Order(dbaccountgroup.ByPriority()).
		ForUpdate().
		All(ctx)
	if err != nil {
		return false, err
	}
	currentGroups := make([]int64, 0, len(entries))
	currentPriorities := make(map[int64]int, len(entries))
	for _, entry := range entries {
		currentGroups = append(currentGroups, entry.GroupID)
		currentPriorities[entry.GroupID] = entry.Priority
	}
	// 只比较 ID 集合会漏掉管理员调序或只改优先级的操作。
	if !slices.Equal(currentGroups, observed.GroupIDs) {
		return false, nil
	}
	for _, binding := range observed.AccountGroups {
		if priority, ok := currentPriorities[binding.GroupID]; !ok || priority != binding.Priority {
			return false, nil
		}
	}
	for _, key := range []string{
		domain.AccountQualityOriginalGroupsExtraKey,
		domain.AccountQualityRoutingGroupExtraKey,
		qualityOriginalPrioritiesKey,
	} {
		if !sameQualityExtraField(observed.Extra, locked.Extra, key) {
			return false, nil
		}
	}

	desiredGroups := uniquePositiveInt64s(groupIDs)
	var restorePriorities map[int64]int
	if _, firstMove := markers[domain.AccountQualityOriginalGroupsExtraKey]; firstMove {
		markers = maps.Clone(markers)
		markers[qualityOriginalPrioritiesKey] = currentPriorities
	} else if raw := locked.Extra[qualityOriginalPrioritiesKey]; markers == nil && raw != nil {
		// 旧迁移没有优先级快照，仍按原 ID 顺序恢复；新快照不完整则保留当前绑定。
		data, err := json.Marshal(raw)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, &restorePriorities); err != nil {
			return false, err
		}
		for _, id := range desiredGroups {
			if _, ok := restorePriorities[id]; !ok {
				return false, errors.New("missing original quality group priority")
			}
		}
	}
	groupsChanged := !slices.Equal(currentGroups, desiredGroups)
	markersChanged := qualityMarkersChanged(locked.Extra, markers)
	if markersChanged {
		var payload []byte
		if markers != nil {
			payload, err = json.Marshal(markers)
			if err != nil {
				return false, err
			}
			_, err = client.ExecContext(ctx, `
				UPDATE accounts
				SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb,
					updated_at = NOW()
				WHERE id = $2 AND deleted_at IS NULL
			`, string(payload), observed.ID)
		} else {
			_, err = client.ExecContext(ctx, `
				UPDATE accounts
				SET extra = (COALESCE(extra, '{}'::jsonb)
					- $1::text - $2::text - $3::text),
					updated_at = NOW()
				WHERE id = $4 AND deleted_at IS NULL
			`, domain.AccountQualityOriginalGroupsExtraKey, domain.AccountQualityRoutingGroupExtraKey, qualityOriginalPrioritiesKey, observed.ID)
		}
		if err != nil {
			return false, err
		}
	}

	if groupsChanged {
		if _, err := client.AccountGroup.Delete().
			Where(dbaccountgroup.AccountIDEQ(observed.ID)).
			Exec(ctx); err != nil {
			return false, err
		}
		if len(desiredGroups) > 0 {
			builders := make([]*dbent.AccountGroupCreate, 0, len(desiredGroups))
			for i, groupID := range desiredGroups {
				priority := i + 1
				if restorePriorities != nil {
					priority = restorePriorities[groupID]
				}
				builders = append(builders, client.AccountGroup.Create().
					SetAccountID(observed.ID).
					SetGroupID(groupID).
					SetPriority(priority))
			}
			if _, err := client.AccountGroup.CreateBulk(builders...).Save(ctx); err != nil {
				return false, err
			}
		}
		if err := enqueueSchedulerOutbox(
			ctx,
			client,
			domain.SchedulerOutboxEventAccountGroupsChanged,
			&observed.ID,
			nil,
			buildSchedulerGroupPayload(mergeGroupIDs(currentGroups, desiredGroups)),
		); err != nil {
			return false, err
		}
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return false, err
		}
	}
	if groupsChanged || markersChanged {
		r.syncQualitySnapshotAfterCommit(baseCtx, observed.ID)
	}
	return true, nil
}

func sameQualityExtraField(left, right map[string]any, key string) bool {
	leftValue, leftOK := left[key]
	rightValue, rightOK := right[key]
	if leftOK != rightOK {
		return false
	}
	if !leftOK {
		return true
	}
	leftJSON, leftErr := json.Marshal(leftValue)
	rightJSON, rightErr := json.Marshal(rightValue)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}

func qualityMarkersChanged(current map[string]any, markers map[string]any) bool {
	if markers == nil {
		_, originalExists := current[domain.AccountQualityOriginalGroupsExtraKey]
		_, routingExists := current[domain.AccountQualityRoutingGroupExtraKey]
		_, prioritiesExist := current[qualityOriginalPrioritiesKey]
		return originalExists || routingExists || prioritiesExist
	}
	for key := range markers {
		if !sameQualityExtraField(current, markers, key) {
			return true
		}
	}
	return false
}
