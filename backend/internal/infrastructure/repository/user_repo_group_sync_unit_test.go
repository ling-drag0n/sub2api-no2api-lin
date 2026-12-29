package repository

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/ent/userallowedgroup"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestSyncUserAllowedGroupsValidatesAddsBeforeRemovingExistingRows(t *testing.T) {
	_, client := newAPIKeyRepoSQLite(t)
	ctx := t.Context()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "group-sync@example.test")
	keep, err := client.Group.Create().SetName("keep").Save(ctx)
	require.NoError(t, err)
	require.NoError(t, client.UserAllowedGroup.Create().SetUserID(user.ID).SetGroupID(keep.ID).Exec(ctx))

	repo := newUserRepositoryWithSQL(client, nil)
	err = repo.syncUserAllowedGroupsWithClient(ctx, client, user.ID, []int64{999999})
	require.ErrorIs(t, err, domain.ErrGroupNotFound)
	disabled, err := client.Group.Create().SetName("disabled").SetStatus(domain.StatusDisabled).Save(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, repo.syncUserAllowedGroupsWithClient(ctx, client, user.ID, []int64{disabled.ID}), domain.ErrGroupNotAllowed)

	rows, err := client.UserAllowedGroup.Query().Where(userallowedgroup.UserIDEQ(user.ID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, keep.ID, rows[0].GroupID)
}
