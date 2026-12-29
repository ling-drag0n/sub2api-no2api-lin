package repository

import (
	"context"
	"testing"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupVersionSQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	owner := mustCreateAPIKeyRepoUser(t, ctx, client, "group-version@example.test")
	primary, err := client.Group.Create().SetName("primary").Save(ctx)
	require.NoError(t, err)
	fallback, err := client.Group.Create().SetName("fallback").SetStatus(domain.StatusDisabled).
		SetI18n(domain.GroupI18n{"zh": {Name: "备选"}}).Save(ctx)
	require.NoError(t, err)
	key := &domain.APIKey{UserID: owner.ID, Key: "sk-version-sqlite", Name: "before", Status: domain.StatusActive}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: primary.ID}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: fallback.ID}},
	})
	require.NoError(t, repo.Create(ctx, key))
	stale, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, fallback.Name, stale.GroupBindings[1].DisplayName)
	require.Nil(t, stale.GroupBindings[1].Group)
	require.NoError(t, stale.ExpectGroupVersion(nil))
	keys, _, err := repo.ListByUserID(ctx, owner.ID, pagination.PaginationParams{Page: 1, PageSize: 10}, domain.APIKeyListFilters{})
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Equal(t, "备选", keys[0].GroupBindings[1].DisplayI18n["zh"].Name)
	require.Equal(t, stale.GroupVersion(), keys[0].GroupVersion())

	// 只改备选倍率也必须产生冲突，即使 group_id 没有变。
	require.NoError(t, key.ExpectGroupVersion(nil))
	limit := 1.2
	key.GroupBindings[1].MaxRateMultiplier = &limit
	fields := domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true}
	// 历史停用绑定仍可读，实质修改该绑定时必须重新满足授权条件。
	require.ErrorIs(t, repo.Update(ctx, key, fields), domain.ErrGroupNotAllowed)
	require.NoError(t, client.Group.UpdateOneID(fallback.ID).SetStatus(domain.StatusActive).Exec(ctx))
	require.NoError(t, repo.Update(ctx, key, fields))
	stale.AssignGroup(nil)
	stale.Name = "stale"
	fields.Name = true
	require.ErrorIs(t, repo.Update(ctx, stale, fields), domain.ErrAPIKeyGroupConflict)
	current, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, "before", current.Name)
	require.Equal(t, key.GroupVersion(), current.GroupVersion())

	// 外层事务负责提交和回滚，仓储不能提前提交。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, current.ExpectGroupVersion(nil))
	current.AssignGroup(nil)
	require.NoError(t, repo.Update(dbent.NewTxContext(ctx, tx), current, fields))
	require.NoError(t, tx.Rollback())
	afterRollback, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, key.GroupVersion(), afterRollback.GroupVersion())
}
