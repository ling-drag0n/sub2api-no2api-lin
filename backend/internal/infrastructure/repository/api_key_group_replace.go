package repository

import (
	"context"
	"errors"
	"math"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/ent/apikey"
	"github.com/DR-lin-eng/sub2api-no2api/ent/group"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// UpdateGroupIDByUserAndGroup 与用户授权共用事务。独立调用时也保证整批迁移原子提交。
func (r *apiKeyRepository) UpdateGroupIDByUserAndGroup(ctx context.Context, userID, oldGroupID, newGroupID int64) (int64, error) {
	if userID <= 0 || oldGroupID <= 0 || newGroupID <= 0 || oldGroupID == newGroupID {
		return 0, domain.ErrAPIKeyGroupBindingsInvalid
	}
	client := clientFromContext(ctx, r.client)
	tx, err := client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return 0, err
	}
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}

	query := client.APIKey.Query().
		Where(apikey.UserIDEQ(userID), apikey.DeletedAtIsNil(), apiKeyBoundToGroupPredicate(oldGroupID))
	groups, err := lockAPIKeyReplacementGroups(ctx, client, query.Clone(), oldGroupID, newGroupID)
	if err != nil {
		return 0, err
	}
	keys, err := query.Order(apikey.ByID()).ForUpdate().
		Select(apikey.FieldID, apikey.FieldGroupID, apikey.FieldGroupBindings).All(ctx)
	if err != nil {
		return 0, err
	}

	// 以加锁后的最新绑定为准。先验证整批，再写回，避免复用外层事务时部分迁移。
	for _, key := range keys {
		bindings := normalizePersistedAPIKeyGroupBindings(key.GroupBindings, key.GroupID)
		if key.GroupID == nil || len(bindings) == 0 || bindings[0].GroupID != *key.GroupID {
			return 0, domain.ErrAPIKeyGroupBindingsInvalid
		}
		for _, binding := range bindings {
			limit := binding.MaxRateMultiplier
			if binding.GroupID <= 0 || (limit != nil && (*limit <= 0 || math.IsNaN(*limit) || math.IsInf(*limit, 0))) {
				return 0, domain.ErrAPIKeyGroupBindingsInvalid
			}
			g := groups[binding.GroupID]
			if g == nil {
				return 0, domain.ErrGroupNotFound
			}
			// 目标必为标准组，保留任一订阅组都会组成不合法的混合绑定。
			if g.Platform != groups[newGroupID].Platform || g.SubscriptionType != domain.SubscriptionTypeStandard {
				return 0, domain.ErrAPIKeyGroupBindingsInvalid
			}
		}
		updated, changed := replaceAPIKeyGroupBinding(bindings, oldGroupID, newGroupID)
		if !changed {
			return 0, domain.ErrAPIKeyGroupBindingsInvalid
		}
		key.GroupBindings = updated
	}
	for _, key := range keys {
		if err := client.APIKey.UpdateOneID(key.ID).
			SetGroupID(key.GroupBindings[0].GroupID).SetGroupBindings(key.GroupBindings).Exec(ctx); err != nil {
			return 0, err
		}
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return 0, err
		}
	}
	return int64(len(keys)), nil
}

// 与删除分组保持相同锁顺序：先锁分组，再锁 Key。预读仅用于收集需要锁定的分组。
func lockAPIKeyReplacementGroups(ctx context.Context, client *dbent.Client, query *dbent.APIKeyQuery, oldGroupID, newGroupID int64) (map[int64]*dbent.Group, error) {
	keys, err := query.Select(apikey.FieldGroupBindings).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[int64]struct{}{oldGroupID: {}, newGroupID: {}}
	for _, key := range keys {
		for _, binding := range key.GroupBindings {
			ids[binding.GroupID] = struct{}{}
		}
	}
	groupIDs := make([]int64, 0, len(ids))
	for id := range ids {
		groupIDs = append(groupIDs, id)
	}
	rows, err := client.Group.Query().Where(group.IDIn(groupIDs...), group.DeletedAtIsNil()).
		Order(group.ByID()).ForShare().
		Select(group.FieldID, group.FieldPlatform, group.FieldStatus, group.FieldSubscriptionType, group.FieldIsExclusive).All(ctx)
	if err != nil {
		return nil, err
	}
	groups := make(map[int64]*dbent.Group, len(rows))
	for _, row := range rows {
		groups[row.ID] = row
	}
	old, target := groups[oldGroupID], groups[newGroupID]
	if old == nil || target == nil {
		return nil, domain.ErrGroupNotFound
	}
	if !old.IsExclusive || !target.IsExclusive || target.Status != domain.StatusActive ||
		old.SubscriptionType != domain.SubscriptionTypeStandard || target.SubscriptionType != domain.SubscriptionTypeStandard ||
		old.Platform == "" || old.Platform != target.Platform {
		return nil, domain.ErrAPIKeyGroupBindingsInvalid
	}
	return groups, nil
}

func replaceAPIKeyGroupBinding(bindings []domain.APIKeyGroupBinding, oldGroupID, newGroupID int64) ([]domain.APIKeyGroupBinding, bool) {
	out := make([]domain.APIKeyGroupBinding, 0, len(bindings))
	positions := make(map[int64]int, len(bindings))
	changed := false
	for _, binding := range bindings {
		if binding.GroupID == oldGroupID {
			binding.GroupID = newGroupID
			changed = true
		}
		if pos, exists := positions[binding.GroupID]; exists {
			// 重叠时保留最早位置和更严格的非空倍率上限，避免去重放宽计费保护。
			limit := out[pos].MaxRateMultiplier
			if binding.MaxRateMultiplier != nil && (limit == nil || *binding.MaxRateMultiplier < *limit) {
				out[pos].MaxRateMultiplier = binding.MaxRateMultiplier
			}
			continue
		}
		positions[binding.GroupID] = len(out)
		out = append(out, binding)
	}
	return out, changed
}
