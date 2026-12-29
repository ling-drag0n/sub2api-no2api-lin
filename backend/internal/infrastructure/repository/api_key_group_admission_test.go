package repository

import (
	"context"
	"testing"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupAdmissionRechecksAtWrite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := t.Context()
	owner := mustCreateAPIKeyRepoUser(t, ctx, client, "admission@example.test")
	primary, err := client.Group.Create().SetName("public").Save(ctx)
	require.NoError(t, err)
	target, err := client.Group.Create().SetName("exclusive").SetIsExclusive(true).Save(ctx)
	require.NoError(t, err)
	key := &domain.APIKey{UserID: owner.ID, Name: "key", Key: "sk-group-check", Status: domain.StatusActive}
	key.AssignGroup(&domain.Group{ID: target.ID})
	consumed := false
	err = repo.CreateWithinUserLimit(ctx, key, 0, func(ctx context.Context) error {
		consumed = true
		return nil
	})
	require.ErrorIs(t, err, domain.ErrGroupNotAllowed)
	require.False(t, consumed)
	key.AssignGroup(&domain.Group{ID: primary.ID})
	require.NoError(t, repo.CreateWithinUserLimit(ctx, key, 10, nil))
	require.NoError(t, key.ExpectGroupVersion(nil))
	key.AssignGroup(&domain.Group{ID: target.ID})
	fields := domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true}
	legacy := *key
	legacy.GroupWriteVersion = ""
	require.ErrorIs(t, repo.Update(ctx, &legacy, fields), domain.ErrGroupNotAllowed)
	require.ErrorIs(t, repo.Update(ctx, key, fields), domain.ErrGroupNotAllowed)
	current, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, primary.ID, *current.GroupID)

	// 管理员同事务授予权限后，新授权必须在改组时可见。回滚后两者都不生效。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, tx)
	require.NoError(t, tx.UserAllowedGroup.Create().SetUserID(owner.ID).SetGroupID(target.ID).Exec(txCtx))
	require.NoError(t, repo.Update(txCtx, key, fields))
	updated, err := repo.GetByID(txCtx, key.ID)
	require.NoError(t, err)
	require.Equal(t, target.ID, *updated.GroupID)
	require.NoError(t, tx.Rollback())
	require.ErrorIs(t, repo.Update(ctx, key, fields), domain.ErrGroupNotAllowed)
}

func TestAPIKeyGroupAdmissionChecksSubscriptionAndMixedBindings(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := t.Context()
	owner := mustCreateAPIKeyRepoUser(t, ctx, client, "subscriber@example.test")
	group, err := client.Group.Create().SetName("sub").SetSubscriptionType(domain.SubscriptionTypeSubscription).Save(ctx)
	require.NoError(t, err)
	key := &domain.APIKey{UserID: owner.ID, Name: "key", Key: "sk-sub-group", Status: domain.StatusActive}
	key.AssignGroup(&domain.Group{ID: group.ID})
	sub, err := client.UserSubscription.Create().SetUserID(owner.ID).SetGroupID(group.ID).
		SetStatus(domain.SubscriptionStatusActive).SetStartsAt(time.Now().Add(-time.Hour)).
		SetExpiresAt(time.Now().Add(-time.Minute)).Save(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, repo.CreateWithinUserLimit(ctx, key, 0, nil), domain.ErrGroupNotAllowed)
	require.NoError(t, sub.Update().SetExpiresAt(time.Now().Add(time.Hour)).Exec(ctx))
	require.NoError(t, repo.CreateWithinUserLimit(ctx, key, 0, nil))
	other, err := client.Group.Create().SetName("standard").Save(ctx)
	require.NoError(t, err)
	require.NoError(t, key.ExpectGroupVersion(nil))
	key.GroupBindings = append(key.GroupBindings, domain.APIKeyRuntimeGroupBinding{
		APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: other.ID},
	})
	require.ErrorIs(t, repo.Update(ctx, key, domain.APIKeyUpdateFields{GroupBindings: true}), domain.ErrAPIKeyGroupBindingsInvalid)
}

func TestClearAPIKeyGroupBindingsSQLitePreservesCandidateOrder(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := t.Context()
	owner := mustCreateAPIKeyRepoUser(t, ctx, client, "clear-order@example.test")
	first, err := client.Group.Create().SetName("first").Save(ctx)
	require.NoError(t, err)
	middle, err := client.Group.Create().SetName("middle").Save(ctx)
	require.NoError(t, err)
	last, err := client.Group.Create().SetName("last").Save(ctx)
	require.NoError(t, err)

	key := &domain.APIKey{UserID: owner.ID, Name: "ordered", Key: "sk-clear-order", Status: domain.StatusActive}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: first.ID}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: middle.ID}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: last.ID}},
	})
	require.NoError(t, repo.CreateWithinUserLimit(ctx, key, 0, nil))

	affected, err := repo.ClearGroupIDByGroupID(ctx, middle.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, affected)
	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{first.ID, last.ID}, bindingIDs(got.GroupBindings))
	require.Equal(t, first.ID, *got.GroupID)
}
