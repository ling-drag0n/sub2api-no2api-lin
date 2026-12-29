package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/ent/apikey"
	"github.com/DR-lin-eng/sub2api-no2api/ent/group"
	dbpredicate "github.com/DR-lin-eng/sub2api-no2api/ent/predicate"
	"github.com/DR-lin-eng/sub2api-no2api/ent/schema/mixins"
	"github.com/DR-lin-eng/sub2api-no2api/ent/user"
	"github.com/DR-lin-eng/sub2api-no2api/ent/userallowedgroup"
	"github.com/DR-lin-eng/sub2api-no2api/ent/usersubscription"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/identity"
	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

type apiKeyRepository struct {
	authBloom ports.APIKeyAuthBloomCache
	client    *dbent.Client
	sql       sqlExecutor
}

func NewAPIKeyRepository(client *dbent.Client, sqlDB *sql.DB) ports.APIKeyRepository {
	return newAPIKeyRepositoryWithSQL(client, sqlDB)
}

func newAPIKeyRepositoryWithSQL(client *dbent.Client, sqlq sqlExecutor) *apiKeyRepository {
	return &apiKeyRepository{client: client, sql: sqlq}
}

func (r *apiKeyRepository) activeQuery() *dbent.APIKeyQuery {
	// 默认过滤已软删除记录，避免删除后仍被查询到。
	return r.client.APIKey.Query().Where(apikey.DeletedAtIsNil())
}

func (r *apiKeyRepository) Create(ctx context.Context, key *domain.APIKey) error {
	if r.authBloom != nil {
		return r.createWithAuthBloom(ctx, key)
	}
	return r.createAPIKey(ctx, r.client, key)
}

// CreateWithinUserLimit counts the owner's non-deleted user keys (the internal
// Media Studio key is excluded) and inserts under a per-user transaction lock,
// so concurrent creations cannot exceed maxActive.
func (r *apiKeyRepository) CreateWithinUserLimit(ctx context.Context, key *domain.APIKey, maxActive int, admit func(context.Context) error) error {
	if existing := dbent.TxFromContext(ctx); existing != nil {
		return r.createWithinUserLimitTx(ctx, existing.Client(), key, maxActive, admit)
	}
	tx, err := r.client.Tx(ctx)
	if errors.Is(err, dbent.ErrTxStarted) {
		// r.client is already transaction-bound; the lock joins that transaction.
		return r.createWithinUserLimitTx(ctx, r.client, key, maxActive, admit)
	}
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ctx = dbent.NewTxContext(ctx, tx)
	if err := r.createWithinUserLimitTx(ctx, tx.Client(), key, maxActive, admit); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *apiKeyRepository) createWithinUserLimitTx(ctx context.Context, client *dbent.Client, key *domain.APIKey, maxActive int, admit func(context.Context) error) error {
	if maxActive > 0 {
		if client.Driver().Dialect() != dialect.SQLite {
			if _, err := client.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('sub2api:apikey-create:'||$1::text, 0))", key.UserID); err != nil {
				return err
			}
		}
		count, err := client.APIKey.Query().Where(
			apikey.DeletedAtIsNil(),
			apikey.UserIDEQ(key.UserID),
			apikey.Not(apikey.NameEqualFold(domain.MediaStudioAPIKeyName)),
		).Count(ctx)
		if err != nil {
			return err
		}
		if count >= maxActive {
			return domain.ErrAPIKeyCountExceeded
		}
	}
	if err := checkAPIKeyGroupAdmission(ctx, client, key); err != nil {
		return err
	}
	if admit != nil {
		if err := admit(ctx); err != nil {
			return err
		}
	}
	if r.authBloom != nil {
		return r.createWithAuthBloom(ctx, key)
	}
	return r.createAPIKey(ctx, client, key)
}

// 创建、改组都在同一事务重新确认授权，避免写回预检后已经撤销的绑定。
// 锁顺序为用户、分组、授权或订阅、Key。分组行共享锁允许其他用户并发选组。
func checkAPIKeyGroupAdmission(ctx context.Context, client *dbent.Client, key *domain.APIKey) error {
	if len(key.GroupBindings) == 0 && key.GroupID == nil {
		return nil
	}
	ownerQuery := client.User.Query().Where(user.IDEQ(key.UserID))
	if client.Driver().Dialect() != dialect.SQLite {
		ownerQuery.ForUpdate()
	}
	owner, err := ownerQuery.Select(user.FieldRestrictPublicGroups).Only(ctx)
	if err != nil {
		return translatePersistenceError(err, domain.ErrUserNotFound, nil)
	}
	ids := make([]int64, 0, len(key.GroupBindings))
	for _, binding := range key.GroupBindings {
		ids = append(ids, binding.GroupID)
	}
	if len(ids) == 0 {
		ids = append(ids, *key.GroupID)
	}
	groups, err := lockGroupRows(ctx, client, ids)
	if err != nil {
		return err
	}
	if len(groups) != len(ids) {
		return domain.ErrGroupNotAllowed
	}
	var restricted []int64
	for _, g := range groups {
		if g.Status != domain.StatusActive {
			return domain.ErrGroupNotAllowed
		}
		if len(groups) > 1 && (g.Platform != groups[0].Platform || g.SubscriptionType == domain.SubscriptionTypeSubscription) {
			return domain.ErrAPIKeyGroupBindingsInvalid
		}
		if g.SubscriptionType == domain.SubscriptionTypeSubscription {
			sub := client.UserSubscription.Query().Where(
				usersubscription.UserIDEQ(key.UserID), usersubscription.GroupIDEQ(g.ID),
				usersubscription.StatusEQ(domain.SubscriptionStatusActive), usersubscription.ExpiresAtGT(time.Now()),
			)
			if client.Driver().Dialect() != dialect.SQLite {
				sub.ForShare()
			}
			if _, err := sub.FirstID(ctx); err != nil {
				return translatePersistenceError(err, domain.ErrGroupNotAllowed, nil)
			}
		} else if owner.RestrictPublicGroups || g.IsExclusive {
			restricted = append(restricted, g.ID)
		}
	}
	if len(restricted) > 0 {
		grants := client.UserAllowedGroup.Query().Where(
			userallowedgroup.UserIDEQ(key.UserID), userallowedgroup.GroupIDIn(restricted...),
		).Order(userallowedgroup.ByGroupID())
		if client.Driver().Dialect() != dialect.SQLite {
			grants.ForShare()
		}
		rows, err := grants.Select(userallowedgroup.FieldGroupID).All(ctx)
		if err != nil {
			return err
		}
		if len(rows) != len(restricted) {
			return domain.ErrGroupNotAllowed
		}
	}
	return nil
}

func (r *apiKeyRepository) createAPIKey(ctx context.Context, client *dbent.Client, key *domain.APIKey) error {
	if err := prepareAPIKeyGroupsForWrite(key, key.GroupID != nil, len(key.GroupBindings) > 0); err != nil {
		return err
	}
	builder := client.APIKey.Create().
		SetUserID(key.UserID).
		SetKey(key.Key).
		SetName(key.Name).
		SetStatus(key.Status).
		SetNillableGroupID(key.GroupID).
		SetGroupBindings(apiKeyGroupBindingsToDomain(key.GroupBindings)).
		SetNillableLastUsedAt(key.LastUsedAt).
		SetQuota(key.Quota).
		SetQuotaUsed(key.QuotaUsed).
		SetNillableExpiresAt(key.ExpiresAt).
		SetConcurrencyLimit(key.ConcurrencyLimit).
		SetRateLimit5h(key.RateLimit5h).
		SetRateLimit1d(key.RateLimit1d).
		SetRateLimit7d(key.RateLimit7d)

	if len(key.IPWhitelist) > 0 {
		builder.SetIPWhitelist(key.IPWhitelist)
	}
	if len(key.IPBlacklist) > 0 {
		builder.SetIPBlacklist(key.IPBlacklist)
	}

	created, err := builder.Save(ctx)
	if err == nil {
		key.ID = created.ID
		key.LastUsedAt = created.LastUsedAt
		key.CreatedAt = created.CreatedAt
		key.UpdatedAt = created.UpdatedAt
	}
	return translatePersistenceError(err, nil, domain.ErrAPIKeyExists)
}

func (r *apiKeyRepository) GetByID(ctx context.Context, id int64) (*domain.APIKey, error) {
	client := clientFromContext(ctx, r.client)
	m, err := client.APIKey.Query().Where(apikey.DeletedAtIsNil()).
		Where(apikey.IDEQ(id)).
		WithUser().
		WithGroup().
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, domain.ErrAPIKeyNotFound
		}
		return nil, err
	}
	keys := []domain.APIKey{*apiKeyEntityToService(m)}
	if err := r.hydrateAPIKeyBindingGroups(ctx, keys); err != nil {
		return nil, err
	}
	return &keys[0], nil
}

// GetKeyAndOwnerID 根据 API Key ID 获取其 key 与所有者（用户）ID。
// 相比 GetByID，此方法性能更优，因为：
//   - 使用 Select() 只查询必要字段，减少数据传输量
//   - 不加载完整的 API Key 实体及其关联数据（User、Group 等）
//   - 适用于删除等只需 key 与用户 ID 的场景
func (r *apiKeyRepository) GetKeyAndOwnerID(ctx context.Context, id int64) (string, int64, error) {
	m, err := r.activeQuery().
		Where(apikey.IDEQ(id)).
		Select(apikey.FieldKey, apikey.FieldUserID).
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return "", 0, domain.ErrAPIKeyNotFound
		}
		return "", 0, err
	}
	return m.Key, m.UserID, nil
}

func (r *apiKeyRepository) GetByKey(ctx context.Context, key string) (*domain.APIKey, error) {
	m, err := r.activeQuery().
		Where(apikey.KeyEQ(key)).
		WithUser(func(q *dbent.UserQuery) {
			q.WithAllowedGroups(func(gq *dbent.GroupQuery) {
				gq.Select(group.FieldID)
			})
		}).
		WithGroup().
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, domain.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return apiKeyEntityToService(m), nil
}

func (r *apiKeyRepository) GetByKeyForAuth(ctx context.Context, key string) (*domain.APIKey, error) {
	m, err := r.activeQuery().
		Where(apikey.KeyEQ(key)).
		Select(
			apikey.FieldID,
			apikey.FieldUserID,
			apikey.FieldGroupID,
			apikey.FieldGroupBindings,
			apikey.FieldName,
			apikey.FieldStatus,
			apikey.FieldIPWhitelist,
			apikey.FieldIPBlacklist,
			apikey.FieldQuota,
			apikey.FieldQuotaUsed,
			apikey.FieldExpiresAt,
			apikey.FieldConcurrencyLimit,
			apikey.FieldRateLimit5h,
			apikey.FieldRateLimit1d,
			apikey.FieldRateLimit7d,
		).
		WithUser(func(q *dbent.UserQuery) {
			q.Select(
				user.FieldID,
				user.FieldEmail,
				user.FieldUsername,
				user.FieldStatus,
				user.FieldRole,
				user.FieldBalance,
				user.FieldConcurrency,
				user.FieldRequestSchedulingTier,
				user.FieldRestrictPublicGroups,
				user.FieldBalanceNotifyEnabled,
				user.FieldBalanceNotifyThresholdType,
				user.FieldBalanceNotifyThreshold,
				user.FieldBalanceNotifyExtraEmails,
				user.FieldTotalRecharged,
				user.FieldSignupSource,
				user.FieldLastLoginAt,
				user.FieldLastActiveAt,
				user.FieldRpmLimit,
			)
			q.WithAllowedGroups(func(gq *dbent.GroupQuery) {
				gq.Select(group.FieldID)
			})
		}).
		WithGroup(func(q *dbent.GroupQuery) {
			q.Select(
				group.FieldID,
				group.FieldName,
				group.FieldPlatform,
				group.FieldIsExclusive,
				group.FieldStatus,
				group.FieldSubscriptionType,
				group.FieldRateMultiplier,
				group.FieldDailyLimitUsd,
				group.FieldWeeklyLimitUsd,
				group.FieldMonthlyLimitUsd,
				group.FieldAllowImageGeneration,
				group.FieldAllowBatchImageGeneration,
				group.FieldImageCountBilling,
				group.FieldImageRateIndependent,
				group.FieldImageRateMultiplier,
				group.FieldImagePrice1k,
				group.FieldImagePrice2k,
				group.FieldImagePrice4k,
				group.FieldImagePrice8k,
				group.FieldVideoRateIndependent,
				group.FieldVideoRateMultiplier,
				group.FieldVideoPrice480p,
				group.FieldVideoPrice720p,
				group.FieldVideoPrice1080p,
				group.FieldWebSearchPricePerCall,
				group.FieldSearchPricePer1k,
				group.FieldLongContextPricingEnabled,
				group.FieldDeepseekPeakPricingEnabled,
				group.FieldModelPricing,
				group.FieldClaudeCodeOnly,
				group.FieldFallbackGroupID,
				group.FieldFallbackGroupIDOnInvalidRequest,
				group.FieldModelRoutingEnabled,
				group.FieldModelRouting,
				group.FieldMcpXMLInject,
				group.FieldSupportedModelScopes,
				group.FieldAllowMessagesDispatch,
				group.FieldAllowLive,
				group.FieldDefaultMappedModel,
				group.FieldMessagesDispatchModelConfig,
				group.FieldModelsListConfig,
				group.FieldModelAllowlist,
				group.FieldRpmLimit,
				group.FieldMaxReasoningEffort,
				group.FieldReasoningEffortMappings,
				group.FieldMaxReasoningEffortOverLimit,
				group.FieldForceOpenaiFast,
				group.FieldForceOpenaiUltrafast,
				group.FieldFreeOpenaiFast,
				group.FieldPeakRateEnabled,
				group.FieldPeakStart,
				group.FieldPeakEnd,
				group.FieldPeakRateMultiplier,
				group.FieldProfitControlEnabled,
				group.FieldProfitMinMargin,
				group.FieldProfitSafetyBuffer,
				group.FieldRequirePrivacySet,
			)
		}).
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, domain.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return apiKeyEntityToService(m), nil
}

func (r *apiKeyRepository) Update(ctx context.Context, key *domain.APIKey, fields domain.APIKeyUpdateFields) error {
	client := clientFromContext(ctx, r.client)
	if !fields.GroupID && !fields.GroupBindings {
		return r.updateWithClient(ctx, client, key, fields)
	}

	// 复用管理员授权事务或已有事务 client。行锁必须保持到整次更新提交。
	tx, err := client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}

	if err := prepareAPIKeyGroupsForWrite(key, fields.GroupID, fields.GroupBindings); err != nil {
		return err
	}
	if err := checkAPIKeyGroupAdmission(ctx, client, key); err != nil {
		return err
	}
	query := client.APIKey.Query().Where(apikey.IDEQ(key.ID), apikey.UserIDEQ(key.UserID), apikey.DeletedAtIsNil())
	if client.Driver().Dialect() != dialect.SQLite {
		query.ForUpdate()
	}
	current, err := query.Select(apikey.FieldGroupID, apikey.FieldGroupBindings).Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return domain.ErrAPIKeyNotFound
		}
		return err
	}
	if key.GroupWriteVersion != "" && key.GroupWriteVersion != apiKeyEntityToService(current).GroupVersion() {
		return domain.ErrAPIKeyGroupConflict
	}
	if err := r.updateWithClient(ctx, client, key, fields); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

func (r *apiKeyRepository) updateWithClient(ctx context.Context, client *dbent.Client, key *domain.APIKey, fields domain.APIKeyUpdateFields) error {
	// 空掩码代表调用方不改任何列，直接返回，避免产生一次无意义的整行写。
	if fields.IsEmpty() {
		return nil
	}

	// 使用原子操作：将软删除检查与更新合并到同一语句，避免竞态条件。
	// 之前的实现先检查 Exist 再 UpdateOneID，若在两步之间发生软删除，
	// 则会更新已删除的记录。
	// 这里选择 Update().Where()，确保只有未软删除记录能被更新。
	// 同时显式设置 updated_at，避免二次查询带来的并发可见性问题。
	now := time.Now()
	builder := client.APIKey.Update().
		Where(apikey.IDEQ(key.ID), apikey.DeletedAtIsNil()).
		SetUpdatedAt(now)
	if fields.Name {
		builder.SetName(key.Name)
	}
	if fields.Status {
		builder.SetStatus(key.Status)
	}
	if fields.Quota {
		builder.SetQuota(key.Quota)
	}
	if fields.QuotaUsed {
		builder.SetQuotaUsed(key.QuotaUsed)
	}
	if fields.ConcurrencyLimit {
		builder.SetConcurrencyLimit(key.ConcurrencyLimit)
	}
	if fields.RateLimits {
		builder.
			SetRateLimit5h(key.RateLimit5h).
			SetRateLimit1d(key.RateLimit1d).
			SetRateLimit7d(key.RateLimit7d)
	}
	if fields.RateLimitUsage {
		builder.
			SetUsage5h(key.Usage5h).
			SetUsage1d(key.Usage1d).
			SetUsage7d(key.Usage7d)

		// Rate limit window start times
		if key.Window5hStart != nil {
			builder.SetWindow5hStart(*key.Window5hStart)
		} else {
			builder.ClearWindow5hStart()
		}
		if key.Window1dStart != nil {
			builder.SetWindow1dStart(*key.Window1dStart)
		} else {
			builder.ClearWindow1dStart()
		}
		if key.Window7dStart != nil {
			builder.SetWindow7dStart(*key.Window7dStart)
		} else {
			builder.ClearWindow7dStart()
		}
	}
	if fields.GroupID || fields.GroupBindings {
		if err := prepareAPIKeyGroupsForWrite(key, fields.GroupID, fields.GroupBindings); err != nil {
			return err
		}
		builder.SetGroupBindings(apiKeyGroupBindingsToDomain(key.GroupBindings))
		if key.GroupID != nil {
			builder.SetGroupID(*key.GroupID)
		} else {
			builder.ClearGroupID()
		}
	}

	// Expiration time
	if fields.ExpiresAt {
		if key.ExpiresAt != nil {
			builder.SetExpiresAt(*key.ExpiresAt)
		} else {
			builder.ClearExpiresAt()
		}
	}

	// IP 限制字段
	if fields.IPRules {
		if len(key.IPWhitelist) > 0 {
			builder.SetIPWhitelist(key.IPWhitelist)
		} else {
			builder.ClearIPWhitelist()
		}
		if len(key.IPBlacklist) > 0 {
			builder.SetIPBlacklist(key.IPBlacklist)
		} else {
			builder.ClearIPBlacklist()
		}
	}

	affected, err := builder.Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		// 更新影响行数为 0，说明记录不存在或已被软删除。
		return domain.ErrAPIKeyNotFound
	}

	// 使用同一时间戳回填，避免并发删除导致二次查询失败。
	key.UpdatedAt = now
	return nil
}

func (r *apiKeyRepository) Delete(ctx context.Context, id int64) error {
	// 存在唯一键约束 生成tombstone key 用来释放原key，长度远小于 128，满足 schema 限制
	tombstoneKey := fmt.Sprintf("__deleted__%d__%d", id, time.Now().UnixNano())
	// 显式软删除：避免依赖 Hook 行为，确保 deleted_at 一定被设置。
	affected, err := r.client.APIKey.Update().
		Where(apikey.IDEQ(id), apikey.DeletedAtIsNil()).
		SetKey(tombstoneKey).
		SetDeletedAt(time.Now()).
		Save(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return domain.ErrAPIKeyNotFound
		}
		return err
	}
	if affected == 0 {
		exists, err := r.client.APIKey.Query().
			Where(apikey.IDEQ(id)).
			Exist(mixins.SkipSoftDelete(ctx))
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		return domain.ErrAPIKeyNotFound
	}
	return nil
}

// DeleteWithAudit keeps the legacy method name for rolling-upgrade compatibility.
// It atomically tombstones and soft-deletes the key without retaining credential
// material. Tombstoning releases the unique key value for safe reuse.
func (r *apiKeyRepository) DeleteWithAudit(ctx context.Context, id int64) error {
	tombstoneKey := fmt.Sprintf("__deleted__%d__%d", id, time.Now().UnixNano())

	if existingTx := dbent.TxFromContext(ctx); existingTx != nil {
		return r.deleteWithTombstone(ctx, existingTx.Client(), id, tombstoneKey)
	}

	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	exec := r.client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		exec = tx.Client()
	}

	if err := r.deleteWithTombstone(ctx, exec, id, tombstoneKey); err != nil {
		return err
	}

	if tx != nil {
		return tx.Commit()
	}
	return nil
}

func (r *apiKeyRepository) deleteWithTombstone(ctx context.Context, exec *dbent.Client, id int64, tombstoneKey string) error {
	res, err := exec.ExecContext(ctx, `
		UPDATE api_keys
		SET key = $1, deleted_at = NOW(), updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL`, tombstoneKey, id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		// 并发/重复删除:记录已存在(已软删)则幂等返回 nil(defer 回滚空事务),否则 NotFound。
		exists, existErr := r.client.APIKey.Query().
			Where(apikey.IDEQ(id)).
			Exist(mixins.SkipSoftDelete(ctx))
		if existErr != nil {
			return existErr
		}
		if exists {
			return nil
		}
		return domain.ErrAPIKeyNotFound
	}
	return nil
}

func (r *apiKeyRepository) apiKeyListByUserIDQuery(userID int64, filters domain.APIKeyListFilters) *dbent.APIKeyQuery {
	q := r.activeQuery().Where(apikey.UserIDEQ(userID))

	if filters.Search != "" {
		q = q.Where(apikey.Or(
			apikey.NameContainsFold(filters.Search),
			apikey.KeyContainsFold(filters.Search),
		))
	}
	if filters.Status != "" {
		q = q.Where(apikey.StatusEQ(filters.Status))
	}
	if filters.GroupID != nil {
		if *filters.GroupID == 0 {
			q = q.Where(apikey.GroupIDIsNil())
		} else {
			q = q.Where(apiKeyBoundToGroupPredicate(*filters.GroupID))
		}
	}

	return q
}

func (r *apiKeyRepository) ListByUserID(ctx context.Context, userID int64, params pagination.PaginationParams, filters domain.APIKeyListFilters) ([]domain.APIKey, *pagination.PaginationResult, error) {
	q := r.apiKeyListByUserIDQuery(userID, filters)

	total, err := q.Count(ctx)
	if err != nil {
		return nil, nil, err
	}

	keysQuery := q.
		WithGroup().
		Offset(params.Offset()).
		Limit(params.Limit())
	for _, order := range apiKeyListOrder(params) {
		keysQuery = keysQuery.Order(order)
	}

	keys, err := keysQuery.All(ctx)
	if err != nil {
		return nil, nil, err
	}

	outKeys := make([]domain.APIKey, 0, len(keys))
	for i := range keys {
		outKeys = append(outKeys, *apiKeyEntityToService(keys[i]))
	}
	if err := r.hydrateAPIKeyBindingGroups(ctx, outKeys); err != nil {
		return nil, nil, err
	}
	if err := r.attachLastUsedIPs(ctx, outKeys); err != nil {
		return nil, nil, err
	}

	return outKeys, paginationResultFromTotal(int64(total), params), nil
}

func (r *apiKeyRepository) ListAllByUserID(ctx context.Context, userID int64, filters domain.APIKeyListFilters) ([]domain.APIKey, error) {
	keys, err := r.apiKeyListByUserIDQuery(userID, filters).
		WithGroup().
		Order(dbent.Asc(apikey.FieldID)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	outKeys := make([]domain.APIKey, 0, len(keys))
	for i := range keys {
		outKeys = append(outKeys, *apiKeyEntityToService(keys[i]))
	}
	if err := r.hydrateAPIKeyBindingGroups(ctx, outKeys); err != nil {
		return nil, err
	}
	if err := r.attachLastUsedIPs(ctx, outKeys); err != nil {
		return nil, err
	}
	return outKeys, nil
}

func (r *apiKeyRepository) attachLastUsedIPs(ctx context.Context, keys []domain.APIKey) error {
	if len(keys) == 0 || r.sql == nil {
		return nil
	}

	apiKeyIDs := make([]int64, 0, len(keys))
	for i := range keys {
		apiKeyIDs = append(apiKeyIDs, keys[i].ID)
	}

	lastUsedIPs, err := r.latestUsageLogIPs(ctx, apiKeyIDs)
	if err != nil {
		return err
	}
	for i := range keys {
		if ip, ok := lastUsedIPs[keys[i].ID]; ok {
			keys[i].LastUsedIP = &ip
		}
	}
	return nil
}

func (r *apiKeyRepository) latestUsageLogIPs(ctx context.Context, apiKeyIDs []int64) (result map[int64]string, err error) {
	if len(apiKeyIDs) == 0 || r.sql == nil {
		return map[int64]string{}, nil
	}

	query, args := latestUsageLogIPsQuery(apiKeyIDs, r.client.Driver().Dialect())
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	out := make(map[int64]string, len(apiKeyIDs))
	for rows.Next() {
		var apiKeyID int64
		var ipAddress string
		if err := rows.Scan(&apiKeyID, &ipAddress); err != nil {
			return nil, err
		}
		out[apiKeyID] = ipAddress
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func latestUsageLogIPsQuery(apiKeyIDs []int64, dialectName string) (string, []any) {
	if dialectName == dialect.Postgres {
		// Keep each key lookup bounded to one ordered index probe instead of ranking its full history.
		return `
		SELECT requested.api_key_id, latest.ip_address
		FROM unnest($1::bigint[]) AS requested(api_key_id)
		CROSS JOIN LATERAL (
			SELECT ul.ip_address
			FROM usage_logs AS ul
			WHERE ul.api_key_id = requested.api_key_id
				AND ul.ip_address IS NOT NULL
				AND ul.ip_address <> ''
			ORDER BY ul.created_at DESC, ul.id DESC
			LIMIT 1
		) AS latest`, []any{pgsql.Array(apiKeyIDs)}
	}

	placeholders := make([]string, len(apiKeyIDs))
	args := make([]any, len(apiKeyIDs))
	for i, id := range apiKeyIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	return fmt.Sprintf(`
		SELECT api_key_id, ip_address
		FROM (
			SELECT api_key_id, ip_address,
				ROW_NUMBER() OVER (PARTITION BY api_key_id ORDER BY created_at DESC, id DESC) AS rn
			FROM usage_logs
			WHERE api_key_id IN (%s)
				AND ip_address IS NOT NULL
				AND ip_address <> ''
		) ranked
		WHERE rn = 1`, strings.Join(placeholders, ", ")), args
}

func (r *apiKeyRepository) VerifyOwnership(ctx context.Context, userID int64, apiKeyIDs []int64) ([]int64, error) {
	if len(apiKeyIDs) == 0 {
		return []int64{}, nil
	}

	ids, err := r.client.APIKey.Query().
		Where(apikey.UserIDEQ(userID), apikey.IDIn(apiKeyIDs...), apikey.DeletedAtIsNil()).
		IDs(ctx)
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (r *apiKeyRepository) CountByUserID(ctx context.Context, userID int64) (int64, error) {
	count, err := r.activeQuery().Where(apikey.UserIDEQ(userID)).Count(ctx)
	return int64(count), err
}

func (r *apiKeyRepository) ExistsByKey(ctx context.Context, key string) (bool, error) {
	count, err := r.activeQuery().Where(apikey.KeyEQ(key)).Count(ctx)
	return count > 0, err
}

func (r *apiKeyRepository) ListByGroupID(ctx context.Context, groupID int64, params pagination.PaginationParams) ([]domain.APIKey, *pagination.PaginationResult, error) {
	q := r.activeQuery().Where(apiKeyBoundToGroupPredicate(groupID))

	total, err := q.Count(ctx)
	if err != nil {
		return nil, nil, err
	}

	keysQuery := q.
		WithUser().
		Offset(params.Offset()).
		Limit(params.Limit())
	for _, order := range apiKeyListOrder(params) {
		keysQuery = keysQuery.Order(order)
	}

	keys, err := keysQuery.All(ctx)
	if err != nil {
		return nil, nil, err
	}

	outKeys := make([]domain.APIKey, 0, len(keys))
	for i := range keys {
		outKeys = append(outKeys, *apiKeyEntityToService(keys[i]))
	}
	if err := r.hydrateAPIKeyBindingGroups(ctx, outKeys); err != nil {
		return nil, nil, err
	}

	return outKeys, paginationResultFromTotal(int64(total), params), nil
}

// SearchAPIKeys searches API keys by user ID and/or keyword (name)
func (r *apiKeyRepository) SearchAPIKeys(ctx context.Context, userID int64, keyword string, limit int) ([]domain.APIKey, error) {
	q := r.activeQuery()
	if userID > 0 {
		q = q.Where(apikey.UserIDEQ(userID))
	}

	if keyword != "" {
		q = q.Where(apikey.NameContainsFold(keyword))
	}

	keys, err := q.Limit(limit).Order(dbent.Desc(apikey.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}

	outKeys := make([]domain.APIKey, 0, len(keys))
	for i := range keys {
		outKeys = append(outKeys, *apiKeyEntityToService(keys[i]))
	}
	if err := r.hydrateAPIKeyBindingGroups(ctx, outKeys); err != nil {
		return nil, err
	}
	return outKeys, nil
}

// ClearGroupIDByGroupID removes the group from every ordered binding list and
// promotes the next candidate into the legacy group_id column.
func (r *apiKeyRepository) ClearGroupIDByGroupID(ctx context.Context, groupID int64) (int64, error) {
	return clearAPIKeyGroupBindings(ctx, clientFromContext(ctx, r.client), groupID, false)
}

// 两个删除入口在分组事务内调用。先锁定受影响的 Key，避免用旧快照覆盖并发改组。
// 管理端级联删除时，若没有备选则保留已删除组的 ID，防止该 Key 意外获得无分组调度权限。
func clearAPIKeyGroupBindings(ctx context.Context, client *dbent.Client, groupID int64, keepLastBinding bool) (int64, error) {
	query := `
		WITH candidates AS (
			SELECT id, group_bindings FROM api_keys
			WHERE deleted_at IS NULL
			  AND (group_id = $1 OR group_bindings @> jsonb_build_array(jsonb_build_object('group_id', $1::bigint)))
			ORDER BY id FOR UPDATE
		), filtered AS (
			SELECT c.id, COALESCE((
				SELECT jsonb_agg(e.binding ORDER BY e.ord)
				FROM jsonb_array_elements(c.group_bindings) WITH ORDINALITY AS e(binding, ord)
				WHERE (e.binding->>'group_id')::bigint <> $1
			), '[]'::jsonb) AS bindings
			FROM candidates c
		)
		UPDATE api_keys k
		SET group_bindings = f.bindings,
		    group_id = CASE WHEN jsonb_array_length(f.bindings) > 0
		                    THEN (f.bindings->0->>'group_id')::bigint
		                    WHEN $2::boolean THEN k.group_id
		                    ELSE NULL END,
		    updated_at = NOW()
		FROM filtered f WHERE k.id = f.id`
	args := []any{groupID, keepLastBinding}
	if client.Driver().Dialect() == dialect.SQLite {
		query = `
		WITH candidates AS (
			SELECT id, group_bindings FROM api_keys
			WHERE deleted_at IS NULL
			  AND (group_id = ? OR EXISTS (
				SELECT 1 FROM json_each(COALESCE(group_bindings, '[]'))
				WHERE CAST(json_extract(value, '$.group_id') AS INTEGER) = ?
			  ))
			ORDER BY id
		), filtered AS (
			SELECT c.id, COALESCE((
				SELECT json_group_array(json(ordered.value))
				FROM (
					SELECT e.value
					FROM json_each(COALESCE(c.group_bindings, '[]')) AS e
					WHERE CAST(json_extract(e.value, '$.group_id') AS INTEGER) <> ?
					ORDER BY CAST(e.key AS INTEGER)
				) AS ordered
			), '[]') AS bindings
			FROM candidates c
		)
		UPDATE api_keys AS k
		SET group_bindings = f.bindings,
			group_id = CASE WHEN json_array_length(f.bindings) > 0
				THEN CAST(json_extract(f.bindings, '$[0].group_id') AS INTEGER)
				WHEN ? THEN k.group_id
				ELSE NULL END,
			updated_at = CURRENT_TIMESTAMP
		FROM filtered AS f WHERE k.id = f.id`
		args = []any{groupID, groupID, groupID, keepLastBinding}
	}
	result, err := client.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CountByGroupID 获取分组的 API Key 数量
func (r *apiKeyRepository) CountByGroupID(ctx context.Context, groupID int64) (int64, error) {
	count, err := r.activeQuery().Where(apiKeyBoundToGroupPredicate(groupID)).Count(ctx)
	return int64(count), err
}

func (r *apiKeyRepository) ListKeysByUserID(ctx context.Context, userID int64) ([]string, error) {
	keys, err := r.activeQuery().
		Where(apikey.UserIDEQ(userID)).
		Select(apikey.FieldKey).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (r *apiKeyRepository) ListKeysByGroupID(ctx context.Context, groupID int64) ([]string, error) {
	keys, err := r.activeQuery().
		Where(apiKeyBoundToGroupPredicate(groupID)).
		Select(apikey.FieldKey).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func apiKeyBoundToGroupPredicate(groupID int64) dbpredicate.APIKey {
	jsonPredicate := dbpredicate.APIKey(func(selector *entsql.Selector) {
		column := selector.C(apikey.FieldGroupBindings)
		selector.Where(entsql.P(func(builder *entsql.Builder) {
			switch builder.Dialect() {
			case dialect.Postgres:
				payload := fmt.Sprintf(`[{"group_id":%d}]`, groupID)
				builder.WriteString("COALESCE(").Ident(column).WriteString(", '[]'::jsonb) @> ").Arg(payload).WriteString("::jsonb")
			case dialect.SQLite:
				builder.WriteString("EXISTS (SELECT 1 FROM json_each(COALESCE(").Ident(column).WriteString(", '[]')) WHERE CAST(json_extract(value, '$.group_id') AS INTEGER) = ").Arg(groupID).WriteByte(')')
			default:
				payload := fmt.Sprintf(`[{"group_id":%d}]`, groupID)
				builder.WriteString("JSON_CONTAINS(").Ident(column).Comma().Arg(payload).WriteByte(')')
			}
		}))
	})
	return apikey.Or(apikey.GroupIDEQ(groupID), jsonPredicate)
}

func normalizePersistedAPIKeyGroupBindings(bindings []domain.APIKeyGroupBinding, groupID *int64) []domain.APIKeyGroupBinding {
	if len(bindings) == 0 && groupID != nil && *groupID > 0 {
		return []domain.APIKeyGroupBinding{{GroupID: *groupID}}
	}
	return bindings
}

// IncrementQuotaUsed 使用 Ent 原子递增 quota_used 字段并返回新值
func (r *apiKeyRepository) IncrementQuotaUsed(ctx context.Context, id int64, amount float64) (float64, error) {
	updated, err := r.client.APIKey.UpdateOneID(id).
		Where(apikey.DeletedAtIsNil()).
		AddQuotaUsed(amount).
		Save(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return 0, domain.ErrAPIKeyNotFound
		}
		return 0, err
	}
	return updated.QuotaUsed, nil
}

// IncrementQuotaUsedAndGetState atomically increments quota_used, conditionally marks the key
// as quota_exhausted, and returns the latest quota state in one round trip.
func (r *apiKeyRepository) IncrementQuotaUsedAndGetState(ctx context.Context, id int64, amount float64) (*identity.APIKeyQuotaUsageState, error) {
	query := `
		UPDATE api_keys
		SET
			quota_used = quota_used + $1,
			status = CASE
				WHEN quota > 0 AND quota_used + $1 >= quota THEN $2
				ELSE status
			END,
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL
		RETURNING quota_used, quota, key, status
	`

	state := &identity.APIKeyQuotaUsageState{}
	if err := scanSingleRow(ctx, r.sql, query, []any{amount, identity.StatusAPIKeyQuotaExhausted, id}, &state.QuotaUsed, &state.Quota, &state.Key, &state.Status); err != nil {
		if err == sql.ErrNoRows {
			return nil, domain.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return state, nil
}

func (r *apiKeyRepository) UpdateLastUsed(ctx context.Context, id int64, usedAt time.Time) error {
	affected, err := r.client.APIKey.Update().
		Where(apikey.IDEQ(id), apikey.DeletedAtIsNil()).
		SetLastUsedAt(usedAt).
		SetUpdatedAt(usedAt).
		Save(ctx)
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrAPIKeyNotFound
	}
	return nil
}

func (r *apiKeyRepository) BatchUpdateLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	query, args := buildAPIKeyLastUsedBatchQuery(updates)
	_, err := r.sql.ExecContext(ctx, query, args...)
	return err
}

func buildAPIKeyLastUsedBatchQuery(updates map[int64]time.Time) (string, []any) {
	args := make([]any, 0, len(updates)*2)
	var query strings.Builder
	query.Grow(160 + len(updates)*32)
	_, _ = query.WriteString("UPDATE api_keys AS target SET last_used_at = GREATEST(COALESCE(target.last_used_at, source.used_at), source.used_at), updated_at = GREATEST(target.updated_at, source.used_at) FROM (VALUES ")
	arg := 1
	row := 0
	for id, usedAt := range updates {
		if row > 0 {
			_ = query.WriteByte(',')
		}
		_, _ = query.WriteString("($")
		_, _ = query.WriteString(strconv.Itoa(arg))
		_, _ = query.WriteString("::bigint,$")
		_, _ = query.WriteString(strconv.Itoa(arg + 1))
		_, _ = query.WriteString("::timestamptz)")
		args = append(args, id, usedAt)
		arg += 2
		row++
	}
	_, _ = query.WriteString(") AS source(id, used_at) WHERE target.id = source.id AND target.deleted_at IS NULL")
	return query.String(), args
}

// IncrementRateLimitUsage atomically increments all rate limit usage counters and initializes
// window start times via COALESCE if not already set.
func (r *apiKeyRepository) IncrementRateLimitUsage(ctx context.Context, id int64, cost float64) error {
	_, err := r.sql.ExecContext(ctx, `
		UPDATE api_keys SET
			usage_5h = CASE WHEN window_5h_start IS NOT NULL AND window_5h_start + INTERVAL '5 hours' <= NOW() THEN $1 ELSE usage_5h + $1 END,
			usage_1d = CASE WHEN window_1d_start IS NOT NULL AND window_1d_start + INTERVAL '24 hours' <= NOW() THEN $1 ELSE usage_1d + $1 END,
			usage_7d = CASE WHEN window_7d_start IS NOT NULL AND window_7d_start + INTERVAL '7 days' <= NOW() THEN $1 ELSE usage_7d + $1 END,
			window_5h_start = CASE WHEN window_5h_start IS NULL OR window_5h_start + INTERVAL '5 hours' <= NOW() THEN NOW() ELSE window_5h_start END,
			window_1d_start = CASE WHEN window_1d_start IS NULL OR window_1d_start + INTERVAL '24 hours' <= NOW() THEN date_trunc('day', NOW()) ELSE window_1d_start END,
			window_7d_start = CASE WHEN window_7d_start IS NULL OR window_7d_start + INTERVAL '7 days' <= NOW() THEN date_trunc('day', NOW()) ELSE window_7d_start END,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL`,
		cost, id)
	return err
}

// ResetRateLimitWindows resets expired rate limit windows atomically.
func (r *apiKeyRepository) ResetRateLimitWindows(ctx context.Context, id int64) error {
	_, err := r.sql.ExecContext(ctx, `
		UPDATE api_keys SET
			usage_5h = CASE WHEN window_5h_start IS NOT NULL AND window_5h_start + INTERVAL '5 hours' <= NOW() THEN 0 ELSE usage_5h END,
			window_5h_start = CASE WHEN window_5h_start IS NOT NULL AND window_5h_start + INTERVAL '5 hours' <= NOW() THEN NOW() ELSE window_5h_start END,
			usage_1d = CASE WHEN window_1d_start IS NOT NULL AND window_1d_start + INTERVAL '24 hours' <= NOW() THEN 0 ELSE usage_1d END,
			window_1d_start = CASE WHEN window_1d_start IS NOT NULL AND window_1d_start + INTERVAL '24 hours' <= NOW() THEN date_trunc('day', NOW()) ELSE window_1d_start END,
			usage_7d = CASE WHEN window_7d_start IS NOT NULL AND window_7d_start + INTERVAL '7 days' <= NOW() THEN 0 ELSE usage_7d END,
			window_7d_start = CASE WHEN window_7d_start IS NOT NULL AND window_7d_start + INTERVAL '7 days' <= NOW() THEN date_trunc('day', NOW()) ELSE window_7d_start END,
			updated_at = NOW()
		WHERE id = $1 AND deleted_at IS NULL`,
		id)
	return err
}

// GetRateLimitData returns the current rate limit usage and window start times for an API key.
func (r *apiKeyRepository) GetRateLimitData(ctx context.Context, id int64) (result *domain.APIKeyRateLimitData, err error) {
	rows, err := r.sql.QueryContext(ctx, `
		SELECT usage_5h, usage_1d, usage_7d, window_5h_start, window_1d_start, window_7d_start
		FROM api_keys
		WHERE id = $1 AND deleted_at IS NULL`,
		id)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	if !rows.Next() {
		return nil, domain.ErrAPIKeyNotFound
	}
	data := &domain.APIKeyRateLimitData{}
	if err := rows.Scan(&data.Usage5h, &data.Usage1d, &data.Usage7d, &data.Window5hStart, &data.Window1dStart, &data.Window7dStart); err != nil {
		return nil, err
	}
	return data, rows.Err()
}

func apiKeyEntityToService(m *dbent.APIKey) *domain.APIKey {
	if m == nil {
		return nil
	}
	out := &domain.APIKey{
		ID:               m.ID,
		UserID:           m.UserID,
		Key:              m.Key,
		Name:             m.Name,
		Status:           m.Status,
		IPWhitelist:      m.IPWhitelist,
		IPBlacklist:      m.IPBlacklist,
		LastUsedAt:       m.LastUsedAt,
		CreatedAt:        m.CreatedAt,
		UpdatedAt:        m.UpdatedAt,
		GroupID:          m.GroupID,
		GroupBindings:    apiKeyGroupBindingsFromDomain(m.GroupBindings, m.GroupID),
		Quota:            m.Quota,
		QuotaUsed:        m.QuotaUsed,
		ExpiresAt:        m.ExpiresAt,
		ConcurrencyLimit: m.ConcurrencyLimit,
		RateLimit5h:      m.RateLimit5h,
		RateLimit1d:      m.RateLimit1d,
		RateLimit7d:      m.RateLimit7d,
		Usage5h:          m.Usage5h,
		Usage1d:          m.Usage1d,
		Usage7d:          m.Usage7d,
		Window5hStart:    m.Window5hStart,
		Window1dStart:    m.Window1dStart,
		Window7dStart:    m.Window7dStart,
	}
	if m.Edges.User != nil {
		out.User = userEntityToService(m.Edges.User)
		if allowed := m.Edges.User.Edges.AllowedGroups; len(allowed) > 0 {
			out.User.AllowedGroups = make([]int64, 0, len(allowed))
			for _, g := range allowed {
				if g != nil {
					out.User.AllowedGroups = append(out.User.AllowedGroups, g.ID)
				}
			}
		}
	}
	if m.Edges.Group != nil {
		out.Group = groupEntityToService(m.Edges.Group)
	}
	return out
}

// 仅列表和详情需要展示历史备选分组。复用已加载的主组，按页补查名称和译文。
func (r *apiKeyRepository) hydrateAPIKeyBindingGroups(ctx context.Context, keys []domain.APIKey) error {
	pending := make(map[int64][]*domain.APIKeyRuntimeGroupBinding)
	for i := range keys {
		key := &keys[i]
		for j := range key.GroupBindings {
			binding := &key.GroupBindings[j]
			if key.Group != nil && key.Group.ID == binding.GroupID {
				binding.Group = key.Group
			} else if binding.Group == nil && binding.GroupID > 0 {
				pending[binding.GroupID] = append(pending[binding.GroupID], binding)
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	groupIDs := make([]int64, 0, len(pending))
	for id := range pending {
		groupIDs = append(groupIDs, id)
	}
	groups, err := clientFromContext(ctx, r.client).Group.Query().
		Where(group.IDIn(groupIDs...), group.DeletedAtIsNil()).
		Select(group.FieldID, group.FieldName, group.FieldI18n).All(ctx)
	if err != nil {
		return err
	}
	for _, item := range groups {
		// 名称投影不能当作有权限和计费配置的完整路由分组。
		for _, binding := range pending[item.ID] {
			binding.DisplayName, binding.DisplayI18n = item.Name, item.I18n
		}
	}
	return nil
}

// 旧调用方可以只写一列。显式给出两列时拒绝矛盾输入，防止静默改变路由。
func prepareAPIKeyGroupsForWrite(key *domain.APIKey, hasID, hasBindings bool) error {
	if hasID && key.GroupID != nil && *key.GroupID <= 0 {
		return domain.ErrAPIKeyGroupBindingsInvalid
	}
	if hasBindings {
		bindings := key.GroupBindings
		if hasID && ((len(bindings) == 0) != (key.GroupID == nil) ||
			(len(bindings) > 0 && bindings[0].GroupID != *key.GroupID)) {
			return domain.ErrAPIKeyGroupBindingsInvalid
		}
		if len(bindings) > 0 && bindings[0].GroupID <= 0 {
			return domain.ErrAPIKeyGroupBindingsInvalid
		}
		key.SetGroupBindings(bindings)
	} else if hasID {
		if key.GroupID == nil {
			key.SetGroupBindings(nil)
		} else if len(key.GroupBindings) == 0 || key.GroupBindings[0].GroupID != *key.GroupID {
			group := key.Group
			if group != nil && group.ID != *key.GroupID {
				group = nil
			}
			key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{{
				APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: *key.GroupID},
				Group:              group,
			}})
		}
	}
	return nil
}

func apiKeyGroupBindingsToDomain(bindings []domain.APIKeyRuntimeGroupBinding) []domain.APIKeyGroupBinding {
	if len(bindings) == 0 {
		return []domain.APIKeyGroupBinding{}
	}
	out := make([]domain.APIKeyGroupBinding, 0, len(bindings))
	for i := range bindings {
		out = append(out, bindings[i].APIKeyGroupBinding)
	}
	return out
}

func apiKeyGroupBindingsFromDomain(bindings []domain.APIKeyGroupBinding, legacyGroupID *int64) []domain.APIKeyRuntimeGroupBinding {
	// 兼容迁移 394 之前的旧写端：group_id 是权威主组，冲突时禁止把
	// 旧 JSON 候选继续暴露给鉴权。若目标已在候选中，保留目标的倍率保护；
	// 单候选切换时沿用旧候选的倍率上限；解绑不恢复历史候选。
	if legacyGroupID == nil || *legacyGroupID <= 0 {
		return nil
	}
	primaryID := *legacyGroupID
	if len(bindings) == 0 {
		bindings = []domain.APIKeyGroupBinding{{GroupID: primaryID}}
	} else if bindings[0].GroupID != primaryID {
		var target *domain.APIKeyGroupBinding
		for i := range bindings {
			if bindings[i].GroupID == primaryID {
				copy := bindings[i]
				target = &copy
				break
			}
		}
		if target == nil && len(bindings) == 1 {
			target = &domain.APIKeyGroupBinding{GroupID: primaryID, MaxRateMultiplier: bindings[0].MaxRateMultiplier}
		}
		if target == nil {
			target = &domain.APIKeyGroupBinding{GroupID: primaryID}
		}
		bindings = []domain.APIKeyGroupBinding{*target}
	}
	out := make([]domain.APIKeyRuntimeGroupBinding, 0, len(bindings))
	seen := make(map[int64]struct{}, len(bindings))
	for i := range bindings {
		if bindings[i].GroupID <= 0 {
			continue
		}
		if _, ok := seen[bindings[i].GroupID]; ok {
			continue
		}
		seen[bindings[i].GroupID] = struct{}{}
		out = append(out, domain.APIKeyRuntimeGroupBinding{APIKeyGroupBinding: bindings[i]})
	}
	return out
}

func userEntityToService(u *dbent.User) *domain.User {
	if u == nil {
		return nil
	}
	out := &domain.User{
		ID:                         u.ID,
		Email:                      u.Email,
		Username:                   u.Username,
		Notes:                      u.Notes,
		PasswordHash:               u.PasswordHash,
		Role:                       u.Role,
		Balance:                    u.Balance,
		FrozenBalance:              u.FrozenBalance,
		Concurrency:                u.Concurrency,
		SchedulingTier:             appscheduler.NormalizeRequestSchedulingTier(domain.RequestSchedulingTier(u.RequestSchedulingTier)),
		Status:                     u.Status,
		SignupSource:               u.SignupSource,
		LastLoginAt:                u.LastLoginAt,
		LastActiveAt:               u.LastActiveAt,
		TotpSecretEncrypted:        u.TotpSecretEncrypted,
		TotpEnabled:                u.TotpEnabled,
		TotpEnabledAt:              u.TotpEnabledAt,
		BalanceNotifyEnabled:       u.BalanceNotifyEnabled,
		BalanceNotifyThresholdType: u.BalanceNotifyThresholdType,
		BalanceNotifyThreshold:     u.BalanceNotifyThreshold,
		TotalRecharged:             u.TotalRecharged,
		RPMLimit:                   u.RpmLimit,
		RestrictPublicGroups:       u.RestrictPublicGroups,
		CreatedAt:                  u.CreatedAt,
		UpdatedAt:                  u.UpdatedAt,
		DeletedAt:                  u.DeletedAt,
	}
	// Parse extra emails JSON (supports both old []string and new []NotifyEmailEntry format)
	if u.BalanceNotifyExtraEmails != "" && u.BalanceNotifyExtraEmails != "[]" {
		out.BalanceNotifyExtraEmails = appsettings.ParseNotifyEmails(u.BalanceNotifyExtraEmails)
	}
	return out
}

func groupEntityToService(g *dbent.Group) *domain.Group {
	if g == nil {
		return nil
	}
	var modelPricing []domain.ChannelModelPricing
	if len(g.ModelPricing) > 0 {
		if err := json.Unmarshal(g.ModelPricing, &modelPricing); err != nil {
			slog.Warn("failed to decode group model pricing", "group_id", g.ID, "error", err)
		}
	}
	return &domain.Group{
		ID:                              g.ID,
		Name:                            g.Name,
		Description:                     derefString(g.Description),
		I18n:                            g.I18n,
		Platform:                        g.Platform,
		RateMultiplier:                  g.RateMultiplier,
		IsExclusive:                     g.IsExclusive,
		Status:                          g.Status,
		Hydrated:                        true,
		DuplicateOperationID:            derefString(g.DuplicateOperationID),
		SubscriptionType:                g.SubscriptionType,
		DailyLimitUSD:                   g.DailyLimitUsd,
		WeeklyLimitUSD:                  g.WeeklyLimitUsd,
		MonthlyLimitUSD:                 g.MonthlyLimitUsd,
		AllowImageGeneration:            g.AllowImageGeneration,
		OpenAIForceImageTool:            g.OpenaiForceImageTool,
		AllowBatchImageGeneration:       g.AllowBatchImageGeneration,
		ImageCountBilling:               g.ImageCountBilling,
		ImageRateIndependent:            g.ImageRateIndependent,
		ImageRateMultiplier:             g.ImageRateMultiplier,
		ImagePrice1K:                    g.ImagePrice1k,
		ImagePrice2K:                    g.ImagePrice2k,
		ImagePrice4K:                    g.ImagePrice4k,
		ImagePrice8K:                    g.ImagePrice8k,
		BatchImageDiscountMultiplier:    g.BatchImageDiscountMultiplier,
		BatchImageHoldMultiplier:        g.BatchImageHoldMultiplier,
		VideoRateIndependent:            g.VideoRateIndependent,
		VideoRateMultiplier:             g.VideoRateMultiplier,
		VideoPrice480P:                  g.VideoPrice480p,
		VideoPrice720P:                  g.VideoPrice720p,
		VideoPrice1080P:                 g.VideoPrice1080p,
		WebSearchPricePerCall:           g.WebSearchPricePerCall,
		SearchPricePer1k:                g.SearchPricePer1k,
		LongContextPricingEnabled:       g.LongContextPricingEnabled,
		DeepSeekPeakPricingEnabled:      g.DeepseekPeakPricingEnabled,
		ModelPricing:                    modelPricing,
		DefaultValidityDays:             g.DefaultValidityDays,
		ClaudeCodeOnly:                  g.ClaudeCodeOnly,
		IsDistillationGroup:             g.IsDistillationGroup,
		FallbackGroupID:                 g.FallbackGroupID,
		FallbackGroupIDOnInvalidRequest: g.FallbackGroupIDOnInvalidRequest,
		ModelRouting:                    g.ModelRouting,
		ModelRoutingEnabled:             g.ModelRoutingEnabled,
		MCPXMLInject:                    g.McpXMLInject,
		SupportedModelScopes:            g.SupportedModelScopes,
		SortOrder:                       g.SortOrder,
		AllowMessagesDispatch:           g.AllowMessagesDispatch,
		AllowLive:                       g.AllowLive,
		RequireOAuthOnly:                g.RequireOauthOnly,
		RequirePrivacySet:               g.RequirePrivacySet,
		DefaultMappedModel:              g.DefaultMappedModel,
		MessagesDispatchModelConfig:     g.MessagesDispatchModelConfig,
		ModelsListConfig:                g.ModelsListConfig,
		ModelAllowlist:                  domain.GroupModelAllowlistFromDomain(g.ModelAllowlist),
		RPMLimit:                        g.RpmLimit,
		MaxReasoningEffort:              g.MaxReasoningEffort,
		ReasoningEffortMappings:         g.ReasoningEffortMappings,
		MaxReasoningEffortOverLimit:     g.MaxReasoningEffortOverLimit,
		ForceOpenAIFast:                 g.ForceOpenaiFast,
		ForceOpenAIUltrafast:            g.ForceOpenaiUltrafast,
		FreeOpenAIFast:                  g.FreeOpenaiFast,
		PeakRateEnabled:                 g.PeakRateEnabled,
		PeakStart:                       g.PeakStart,
		PeakEnd:                         g.PeakEnd,
		PeakRateMultiplier:              g.PeakRateMultiplier,
		ProfitControlEnabled:            g.ProfitControlEnabled,
		ProfitMinMargin:                 g.ProfitMinMargin,
		ProfitSafetyBuffer:              g.ProfitSafetyBuffer,
		CreatedAt:                       g.CreatedAt,
		UpdatedAt:                       g.UpdatedAt,
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
