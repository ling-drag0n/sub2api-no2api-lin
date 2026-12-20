package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	dbaccountgroup "github.com/DR-lin-eng/sub2api-no2api/ent/accountgroup"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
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

// SaveQualityProbeResult 只接受发起探测时的调度归属和计数版本。
// 普通观测只需一次条件更新。需要停调或恢复时，结果与调度 outbox 在同一事务提交。
func (r *accountRepository) SaveQualityProbeResult(ctx context.Context, observed *domain.Account, updates map[string]any, pause *bool) (appaccounts.QualityProbeSaveResult, error) {
	if observed == nil {
		return appaccounts.QualityProbeSkipped, domain.ErrAccountNilInput
	}
	payload, err := json.Marshal(updates)
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	expected, err := json.Marshal(map[string]any{
		"owner":   observed.Extra[domain.AccountAutoEnableSourceExtraKey],
		"streak":  observed.Extra[domain.AccountQualityAnswerStreakExtraKey],
		"checked": observed.Extra["account_quality_last_checked_at"],
		"mapping": observed.Credentials["model_mapping"],
	})
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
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
	result, err := client.ExecContext(ctx, `
		UPDATE accounts AS a
		SET extra = COALESCE(a.extra, '{}'::jsonb) || $1::jsonb, updated_at = NOW()
		WHERE a.id = $2 AND a.deleted_at IS NULL AND a.status = $3
			AND (a.expires_at IS NULL OR a.expires_at > NOW())
			AND a.schedulable = $4 AND a.platform = $5 AND a.type = $6
			AND jsonb_build_object(
				'owner', a.extra -> 'account_auto_enable_source',
				'streak', a.extra -> 'account_quality_answer_streak',
				'checked', a.extra -> 'account_quality_last_checked_at',
				'mapping', a.credentials -> 'model_mapping'
			) = $7::jsonb
	`, string(payload), observed.ID, domain.StatusActive, observed.Schedulable, observed.Platform, observed.Type, string(expected))
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return appaccounts.QualityProbeSkipped, err
	}
	saved := appaccounts.QualityProbeSaved
	if affected == 0 {
		saved = appaccounts.QualityProbeSkipped
		// 人工接管保留本次答题点，但不带回旧计数。已有更新的探测结果时整条跳过。
		_, err = client.ExecContext(ctx, `
			UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) ||
				jsonb_build_object('account_quality_history', $1::jsonb -> 'account_quality_history',
					'account_quality_last_checked_at', $1::jsonb -> 'account_quality_last_checked_at'),
				updated_at = NOW()
			WHERE id = $2 AND deleted_at IS NULL
				AND COALESCE(extra -> 'account_quality_last_checked_at', 'null'::jsonb) = $3::jsonb -> 'checked'
		`, string(payload), observed.ID, string(expected))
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
		for _, groupID := range groups {
			available, err := r.qualityGroupHasBackup(ctx, groupID, observed)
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
		return appaccounts.QualityProbeSkipped, err
	}
	return appaccounts.QualityProbeSaved, nil
}

func (r *accountRepository) qualityGroupHasBackup(ctx context.Context, groupID int64, observed *domain.Account) (bool, error) {
	// 复用调度筛选，额度周期交给领域规则判断。只读必要字段，不加载整组凭据。
	const batch = 16
	query := r.schedulableAccountsQuery(ctx, time.Now()).Where(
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
			a := domain.Account{Type: candidate.Type, Extra: candidate.Extra}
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
func (r *accountRepository) BindQualityGroups(ctx context.Context, observed *domain.Account, groupIDs []int64, markers map[string]any) (bool, error) {
	if observed == nil {
		return false, domain.ErrAccountNilInput
	}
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
	if locked.Status != domain.StatusActive ||
		!locked.Schedulable ||
		(locked.ExpiresAt != nil && !locked.ExpiresAt.After(time.Now())) ||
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
