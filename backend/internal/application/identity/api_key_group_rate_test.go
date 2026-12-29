//go:build unit

package identity

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type apiKeyGroupRateGroupRepo struct {
	ports.GroupRepository
	groups []domain.Group
}

func (r apiKeyGroupRateGroupRepo) ListActive(context.Context) ([]domain.Group, error) {
	return r.groups, nil
}

type apiKeyGroupRateRepo struct {
	ports.UserGroupRateRepository
	rates map[int64]float64
}

func (r apiKeyGroupRateRepo) GetByUserID(context.Context, int64) (map[int64]float64, error) {
	return r.rates, nil
}

func TestGetAuthenticatedAPIKeyGroupsSeparatesConfiguredOrderFromSelectedFallback(t *testing.T) {
	groups := []domain.Group{
		*testutil.ActiveRoutingGroup(1),
		*testutil.ActiveRoutingGroup(2),
		*testutil.ActiveRoutingGroup(3),
	}
	user := &domain.User{ID: 42}
	service := &APIKeyService{
		userRepo:          bindingMutationUserRepo{user: user},
		groupRepo:         apiKeyGroupRateGroupRepo{groups: groups},
		userSubRepo:       plazaVisibilitySubRepo{},
		userGroupRateRepo: apiKeyGroupRateRepo{rates: map[int64]float64{2: 1.25}},
	}
	ceiling := 0.5
	key := testutil.RoutingAPIKey(&groups[0], &groups[1], &ceiling)
	key.ID, key.UserID = 9, user.ID
	ctx := domain.WithAPIKeyGroupRouting(context.Background(), key)
	require.Equal(t, groups[1].ID, *key.GroupID)

	got, err := service.GetAuthenticatedAPIKeyGroups(ctx, key)
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.False(t, got[0].Bound)
	require.Equal(t, 1, got[0].BindingOrder)
	require.True(t, got[1].Bound)
	require.Equal(t, 2, got[1].BindingOrder)
	require.False(t, got[2].Bound)
	body, err := json.Marshal(got[2])
	require.NoError(t, err)
	require.NotContains(t, string(body), "binding_order")
	require.Equal(t, 1.25, got[1].RateMultiplier)
}

func TestGetAuthenticatedAPIKeyGroupsFallsBackToLegacyGroupID(t *testing.T) {
	group := testutil.ActiveRoutingGroup(7)
	service := &APIKeyService{
		userRepo:    bindingMutationUserRepo{user: &domain.User{ID: 42}},
		groupRepo:   apiKeyGroupRateGroupRepo{groups: []domain.Group{*group}},
		userSubRepo: plazaVisibilitySubRepo{},
	}
	key := &domain.APIKey{ID: 9, UserID: 42, GroupID: &group.ID}

	got, err := service.GetAuthenticatedAPIKeyGroups(context.Background(), key)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.True(t, got[0].Bound)
	require.Equal(t, 1, got[0].BindingOrder)
}

func TestGetAuthenticatedAPIKeyGroupsKeepsAvailableGroupFilter(t *testing.T) {
	groups := []domain.Group{*testutil.ActiveRoutingGroup(1), *testutil.ActiveRoutingGroup(2)}
	user := &domain.User{ID: 42, RestrictPublicGroups: true, AllowedGroups: []int64{2}}
	service := &APIKeyService{
		userRepo:    bindingMutationUserRepo{user: user},
		groupRepo:   apiKeyGroupRateGroupRepo{groups: groups},
		userSubRepo: plazaVisibilitySubRepo{},
	}
	key := testutil.RoutingAPIKey(&groups[0], &groups[1], nil)
	key.ID, key.UserID = 9, user.ID
	key.User = user
	ctx := domain.WithAPIKeyGroupRouting(context.Background(), key)

	got, err := service.GetAuthenticatedAPIKeyGroups(ctx, key)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, int64(2), got[0].GroupID)
	require.True(t, got[0].Bound)
	require.Equal(t, 2, got[0].BindingOrder)
}
