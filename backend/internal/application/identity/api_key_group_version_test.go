package identity

import (
	"context"
	"net/http"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyUpdateStaleGroupVersion(t *testing.T) {
	key := &domain.APIKey{ID: 11, UserID: 3, Name: "before"}
	old := key.GroupVersion()
	key.AssignGroup(&domain.Group{ID: 7})
	repo := &bindingMutationKeyRepo{key: key}
	svc := &APIKeyService{apiKeyRepo: repo}
	clear := []APIKeyGroupBindingInput{}
	name := "renamed"
	for _, owner := range []int64{4, key.UserID} {
		_, err := svc.Update(context.Background(), key.ID, owner, UpdateAPIKeyRequest{
			Name: &name, GroupBindings: &clear, ExpectedGroupVersion: &old,
		})
		if owner != key.UserID {
			require.ErrorIs(t, err, domain.ErrInsufficientPerms)
		} else {
			require.ErrorIs(t, err, domain.ErrAPIKeyGroupConflict)
			require.Equal(t, http.StatusConflict, infraerrors.Code(err))
			require.Equal(t, "API_KEY_GROUP_CONFLICT", infraerrors.Reason(err))
		}
	}
	require.Empty(t, repo.fields)
	updated, err := svc.Update(context.Background(), key.ID, key.UserID, UpdateAPIKeyRequest{
		Name: &name, ExpectedGroupVersion: &old,
	})
	require.NoError(t, err)
	require.Equal(t, key.GroupVersion(), updated.GroupVersion())
	require.Equal(t, []domain.APIKeyUpdateFields{{Name: true}}, repo.fields)
}

func TestAPIKeyUpdateCapturesReadVersionBeforeUnbinding(t *testing.T) {
	key := &domain.APIKey{ID: 11, UserID: 3}
	key.AssignGroup(&domain.Group{ID: 7})
	version := key.GroupVersion()
	for _, expected := range []*string{nil, &version} {
		repo := &bindingMutationKeyRepo{key: key}
		svc := &APIKeyService{apiKeyRepo: repo, userRepo: bindingMutationUserRepo{user: &domain.User{ID: key.UserID}}}
		clear := []APIKeyGroupBindingInput{}
		updated, err := svc.Update(context.Background(), key.ID, key.UserID, UpdateAPIKeyRequest{
			GroupBindings: &clear, ExpectedGroupVersion: expected,
		})
		require.NoError(t, err)
		require.Nil(t, updated.GroupID)
		require.Equal(t, version, updated.GroupWriteVersion)
		require.NotEqual(t, version, updated.GroupVersion())
		require.Equal(t, []domain.APIKeyUpdateFields{{GroupID: true, GroupBindings: true}}, repo.fields)
	}
}

func TestAPIKeyUpdateLegacyGroupIDPreservesBindingsAndCeilings(t *testing.T) {
	primary, fallback := testutil.ActiveRoutingGroup(1), testutil.ActiveRoutingGroup(2)
	key := testutil.RoutingAPIKey(primary, fallback, routingTestFloat64Pointer(1.5))
	key.ID, key.UserID = 11, 3
	key.GroupBindings[1].MaxRateMultiplier = routingTestFloat64Pointer(1.25)
	repo := &bindingMutationKeyRepo{key: key}
	svc := &APIKeyService{
		apiKeyRepo: repo,
		userRepo:   bindingMutationUserRepo{user: &domain.User{ID: key.UserID}},
		groupRepo:  apiKeyGroupRoutingGroupRepo{groups: map[int64]*domain.Group{1: primary, 2: fallback}},
	}
	name := "renamed"
	same, err := svc.Update(context.Background(), key.ID, key.UserID, UpdateAPIKeyRequest{Name: &name, GroupID: &primary.ID})
	require.NoError(t, err)
	require.Equal(t, key.GroupVersion(), same.GroupVersion())
	require.Equal(t, []domain.APIKeyUpdateFields{{Name: true}}, repo.fields)

	moved, err := svc.Update(context.Background(), key.ID, key.UserID, UpdateAPIKeyRequest{GroupID: &fallback.ID})
	require.NoError(t, err)
	require.Len(t, moved.GroupBindings, 1)
	require.Equal(t, fallback.ID, *moved.GroupID)
	require.Equal(t, 1.25, *moved.GroupBindings[0].MaxRateMultiplier)
	require.Equal(t, key.GroupVersion(), moved.GroupWriteVersion)
}
