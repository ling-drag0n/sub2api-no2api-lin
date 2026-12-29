//go:build unit

package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"

	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

// userRepoStubForGroupUpdate implements UserRepository for AdminUpdateAPIKeyGroupID tests.
type userRepoStubForGroupUpdate struct {
	addGroupErr    error
	addGroupCalled bool
	addedUserID    int64
	addedGroupID   int64
	user           *domain.User
	insertGrant    bool
}

func (s *userRepoStubForGroupUpdate) AddGroupToAllowedGroups(ctx context.Context, userID int64, groupID int64) error {
	s.addGroupCalled = true
	s.addedUserID = userID
	s.addedGroupID = groupID
	if s.insertGrant {
		return dbent.TxFromContext(ctx).UserAllowedGroup.Create().SetUserID(userID).SetGroupID(groupID).Exec(ctx)
	}
	return s.addGroupErr
}

func (s *userRepoStubForGroupUpdate) Create(context.Context, *domain.User) error { panic("unexpected") }

func (s *userRepoStubForGroupUpdate) CreateWithEmailAliasGuard(context.Context, *domain.User) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) GetByID(_ context.Context, id int64) (*domain.User, error) {
	if s.user != nil {
		return s.user, nil
	}
	return &domain.User{ID: id}, nil
}

func (s *userRepoStubForGroupUpdate) GetByEmail(context.Context, string) (*domain.User, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) GetFirstAdmin(context.Context) (*domain.User, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) Update(context.Context, *domain.User, domain.UserUpdateFields) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) Delete(context.Context, int64) error { panic("unexpected") }

func (s *userRepoStubForGroupUpdate) GetUserAvatar(context.Context, int64) (*domain.UserAvatar, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) UpsertUserAvatar(context.Context, int64, domain.UpsertUserAvatarInput) (*domain.UserAvatar, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) DeleteUserAvatar(context.Context, int64) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) List(context.Context, pagination.PaginationParams) ([]domain.User, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) ListWithFilters(context.Context, pagination.PaginationParams, domain.UserListFilters) ([]domain.User, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) UpdateBalance(context.Context, int64, float64) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) DeductBalance(context.Context, int64, float64) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) AdjustBalance(ctx context.Context, id int64, delta float64) (domain.BalanceChange, error) {
	panic("unexpected AdjustBalance call")
}

func (s *userRepoStubForGroupUpdate) SetBalance(ctx context.Context, id int64, value float64) (domain.BalanceChange, error) {
	panic("unexpected SetBalance call")
}

func (s *userRepoStubForGroupUpdate) UpdateConcurrency(context.Context, int64, int) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) BatchSetConcurrency(context.Context, []int64, int) (int, error) {
	return 0, nil
}

func (s *userRepoStubForGroupUpdate) BatchAddConcurrency(context.Context, []int64, int) (int, error) {
	return 0, nil
}

func (s *userRepoStubForGroupUpdate) BatchUpdateLimits(context.Context, []int64, *int, *int, *domain.RequestSchedulingTier) (int, error) {
	return 0, nil
}

func (s *userRepoStubForGroupUpdate) ExistsByEmail(context.Context, string) (bool, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) ExistsByEmailAlias(context.Context, string) (bool, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) RemoveGroupFromAllowedGroups(context.Context, int64) (int64, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) UpdateTotpSecret(context.Context, int64, *string) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) EnableTotp(context.Context, int64) error { panic("unexpected") }

func (s *userRepoStubForGroupUpdate) DisableTotp(context.Context, int64) error { panic("unexpected") }

func (s *userRepoStubForGroupUpdate) GetByIDIncludeDeleted(ctx context.Context, id int64) (*domain.User, error) {
	panic("unexpected GetByIDIncludeDeleted call")
}

func (s *userRepoStubForGroupUpdate) ListUserAuthIdentities(context.Context, int64) ([]domain.UserAuthIdentityRecord, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) UnbindUserAuthProvider(context.Context, int64, string) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) GetLatestUsedAtByUserIDs(context.Context, []int64) (map[int64]*time.Time, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) GetLatestUsedAtByUserID(context.Context, int64) (*time.Time, error) {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) UpdateUserLastActiveAt(context.Context, int64, time.Time) error {
	panic("unexpected")
}

func (s *userRepoStubForGroupUpdate) RemoveGroupFromUserAllowedGroups(context.Context, int64, int64) error {
	panic("unexpected")
}

// apiKeyRepoStubForGroupUpdate implements APIKeyRepository for AdminUpdateAPIKeyGroupID tests.
type apiKeyRepoStubForGroupUpdate struct {
	key       *domain.APIKey
	getErr    error
	updateErr error
	fields    domain.APIKeyUpdateFields
	updated   *domain.APIKey // captures what was passed to Update
}

func (s *apiKeyRepoStubForGroupUpdate) GetByID(_ context.Context, _ int64) (*domain.APIKey, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	clone := *s.key
	return &clone, nil
}

func (s *apiKeyRepoStubForGroupUpdate) Update(_ context.Context, key *domain.APIKey, fields domain.APIKeyUpdateFields) error {
	s.fields = fields
	if s.updateErr != nil {
		return s.updateErr
	}
	clone := *key
	s.updated = &clone
	return nil
}

// Unused methods – panic on unexpected call.
func (s *apiKeyRepoStubForGroupUpdate) Create(context.Context, *domain.APIKey) error {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) GetKeyAndOwnerID(context.Context, int64) (string, int64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) GetByKey(context.Context, string) (*domain.APIKey, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) GetByKeyForAuth(context.Context, string) (*domain.APIKey, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) Delete(context.Context, int64) error { panic("unexpected") }

func (s *apiKeyRepoStubForGroupUpdate) DeleteWithAudit(context.Context, int64) error {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ListByUserID(context.Context, int64, pagination.PaginationParams, domain.APIKeyListFilters) ([]domain.APIKey, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) VerifyOwnership(context.Context, int64, []int64) ([]int64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) CountByUserID(context.Context, int64) (int64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ExistsByKey(context.Context, string) (bool, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ListByGroupID(context.Context, int64, pagination.PaginationParams) ([]domain.APIKey, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) SearchAPIKeys(context.Context, int64, string, int) ([]domain.APIKey, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ClearGroupIDByGroupID(context.Context, int64) (int64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) CountByGroupID(context.Context, int64) (int64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ListKeysByUserID(context.Context, int64) ([]string, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ListKeysByGroupID(context.Context, int64) ([]string, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) IncrementQuotaUsed(context.Context, int64, float64) (float64, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) UpdateLastUsed(context.Context, int64, time.Time) error {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) IncrementRateLimitUsage(context.Context, int64, float64) error {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) ResetRateLimitWindows(context.Context, int64) error {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) GetRateLimitData(context.Context, int64) (*domain.APIKeyRateLimitData, error) {
	panic("unexpected")
}

func (s *apiKeyRepoStubForGroupUpdate) UpdateGroupIDByUserAndGroup(context.Context, int64, int64, int64) (int64, error) {
	panic("unexpected")
}

// groupRepoStubForGroupUpdate implements GroupRepository for AdminUpdateAPIKeyGroupID tests.
type groupRepoStubForGroupUpdate struct {
	group          *domain.Group
	byID           map[int64]*domain.Group
	getErr         error
	lastGetByIDArg int64
}

func (s *groupRepoStubForGroupUpdate) GetByID(_ context.Context, id int64) (*domain.Group, error) {
	s.lastGetByIDArg = id
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.byID != nil {
		return s.byID[id], nil
	}
	clone := *s.group
	return &clone, nil
}

// Unused methods – panic on unexpected call.
func (s *groupRepoStubForGroupUpdate) Create(context.Context, *domain.Group) error {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) GetByIDLite(context.Context, int64) (*domain.Group, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) Update(context.Context, *domain.Group) error {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) Delete(context.Context, int64) error { panic("unexpected") }

func (s *groupRepoStubForGroupUpdate) DeleteCascade(context.Context, int64) ([]int64, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) List(context.Context, pagination.PaginationParams) ([]domain.Group, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) ListWithFilters(context.Context, pagination.PaginationParams, string, string, string, *bool) ([]domain.Group, *pagination.PaginationResult, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) ListActive(context.Context) ([]domain.Group, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) ListActiveByPlatform(context.Context, string) ([]domain.Group, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) ExistsByName(context.Context, string) (bool, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) GetAccountCount(context.Context, int64) (int64, int64, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) DeleteAccountGroupsByGroupID(context.Context, int64) (int64, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) GetAccountIDsByGroupIDs(context.Context, []int64) ([]int64, error) {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) BindAccountsToGroup(context.Context, int64, []int64) error {
	panic("unexpected")
}

func (s *groupRepoStubForGroupUpdate) UpdateSortOrders(context.Context, []domain.GroupSortOrderUpdate) error {
	panic("unexpected")
}

type userSubRepoStubForGroupUpdate struct {
	testutil.UserSubRepoNoop
	getActiveSub  *domain.UserSubscription
	getActiveErr  error
	called        bool
	calledUserID  int64
	calledGroupID int64
}

func (s *userSubRepoStubForGroupUpdate) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*domain.UserSubscription, error) {
	s.called = true
	s.calledUserID = userID
	s.calledGroupID = groupID
	if s.getActiveErr != nil {
		return nil, s.getActiveErr
	}
	if s.getActiveSub == nil {
		return nil, domain.ErrSubscriptionNotFound
	}
	clone := *s.getActiveSub
	return &clone, nil
}

func TestAdminService_AdminUpdateAPIKeyGroupID_KeyNotFound(t *testing.T) {
	repo := &apiKeyRepoStubForGroupUpdate{getErr: domain.ErrAPIKeyNotFound}
	svc := &adminServiceImpl{apiKeyRepo: repo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 999, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(1)})
	require.ErrorIs(t, err, domain.ErrAPIKeyNotFound)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_NilGroupID_NoOp(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: testutil.Int64Ptr(5)}
	repo := &apiKeyRepoStubForGroupUpdate{key: existing}
	svc := &adminServiceImpl{apiKeyRepo: repo}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: nil})
	require.NoError(t, err)
	require.Equal(t, int64(1), got.APIKey.ID)
	// Update should NOT have been called (updated stays nil)
	require.Nil(t, repo.updated)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_Unbind(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: testutil.Int64Ptr(5), Group: &domain.Group{ID: 5, Name: "Old"}}
	repo := &apiKeyRepoStubForGroupUpdate{key: existing}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: repo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(0)})
	require.NoError(t, err)
	require.Nil(t, got.APIKey.GroupID, "group_id should be nil after unbind")
	require.Nil(t, got.APIKey.Group, "group object should be nil after unbind")
	require.NotNil(t, repo.updated, "Update should have been called")
	require.Nil(t, repo.updated.GroupID)
	require.Equal(t, []string{"sk-test"}, cache.Keys, "cache should be invalidated")
}

func TestAdminService_AdminUpdateAPIKeyGroupID_BindActiveGroup(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Pro", Status: domain.StatusActive}}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	require.Equal(t, int64(10), *got.APIKey.GroupID)
	require.Equal(t, int64(10), *apiKeyRepo.updated.GroupID)
	require.Equal(t, []string{"sk-test"}, cache.Keys)
	// M3: verify correct group ID was passed to repo
	require.Equal(t, int64(10), groupRepo.lastGetByIDArg)
	// C1 fix: verify Group object is populated
	require.NotNil(t, got.APIKey.Group)
	require.Equal(t, "Pro", got.APIKey.Group.Name)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_SameGroup_Idempotent(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: testutil.Int64Ptr(10), Group: &domain.Group{ID: 10, Name: "Pro"}}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Pro", Status: domain.StatusActive}}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	require.Equal(t, int64(10), *got.APIKey.GroupID)
	// Update is still called (current impl doesn't short-circuit on same group)
	require.NotNil(t, apiKeyRepo.updated)
	require.Equal(t, []string{"sk-test"}, cache.Keys)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_GroupNotFound(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test"}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{getErr: domain.ErrGroupNotFound}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(99)})
	require.ErrorIs(t, err, domain.ErrGroupNotFound)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_GroupNotActive(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test"}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 5, Status: domain.StatusDisabled}}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(5)})
	require.Error(t, err)
	require.Equal(t, "GROUP_NOT_ACTIVE", infraerrors.Reason(err))
}

func TestAdminService_AdminUpdateAPIKeyGroupID_UpdateFails(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: testutil.Int64Ptr(3)}
	repo := &apiKeyRepoStubForGroupUpdate{key: existing, updateErr: errors.New("db write error")}
	svc := &adminServiceImpl{apiKeyRepo: repo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(0)})
	require.Error(t, err)
	require.Contains(t, err.Error(), "update api key")
}

func TestAdminService_AdminUpdateAPIKeyGroupID_NegativeGroupID(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test"}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(-5)})
	require.Error(t, err)
	require.Equal(t, "INVALID_GROUP_ID", infraerrors.Reason(err))
}

func TestAdminService_AdminUpdateAPIKeyGroupID_PointerIsolation(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Pro", Status: domain.StatusActive}}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, authCacheInvalidator: cache}

	inputGID := int64(10)
	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: &inputGID})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	// Mutating the input pointer must NOT affect the stored value
	inputGID = 999
	require.Equal(t, int64(10), *got.APIKey.GroupID)
	require.Equal(t, int64(10), *apiKeyRepo.updated.GroupID)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_NilCacheInvalidator(t *testing.T) {
	existing := &domain.APIKey{ID: 1, Key: "sk-test"}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 7, Status: domain.StatusActive}}
	// authCacheInvalidator is nil – should not panic
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(7)})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	require.Equal(t, int64(7), *got.APIKey.GroupID)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_ExclusiveGroup_AddsAllowedGroup(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Exclusive", Status: domain.StatusActive, IsExclusive: true, SubscriptionType: domain.SubscriptionTypeStandard}}
	userRepo := &userRepoStubForGroupUpdate{}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{entClient: newAdminServiceAuthIdentityBindingTestClient(t), apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	require.Equal(t, int64(10), *got.APIKey.GroupID)
	// 验证 AddGroupToAllowedGroups 被调用，且参数正确
	require.True(t, userRepo.addGroupCalled)
	require.Equal(t, int64(42), userRepo.addedUserID)
	require.Equal(t, int64(10), userRepo.addedGroupID)
	// 验证 result 标记了自动授权
	require.True(t, got.AutoGrantedGroupAccess)
	require.NotNil(t, got.GrantedGroupID)
	require.Equal(t, int64(10), *got.GrantedGroupID)
	require.Equal(t, "Exclusive", got.GrantedGroupName)
	require.Equal(t, []int64{42}, cache.UserIDs)
	require.Equal(t, domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true}, apiKeyRepo.fields)
	require.Equal(t, []int64{10}, testutil.BindingGroupIDs(got.APIKey.GroupBindings))
}

func TestAdminService_AdminUpdateAPIKeyGroupID_NonExclusiveGroup_NoAllowedGroupUpdate(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Public", Status: domain.StatusActive, IsExclusive: false, SubscriptionType: domain.SubscriptionTypeStandard}}
	userRepo := &userRepoStubForGroupUpdate{}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.NotNil(t, got.APIKey.GroupID)
	// 非专属分组不触发 AddGroupToAllowedGroups
	require.False(t, userRepo.addGroupCalled)
	require.False(t, got.AutoGrantedGroupAccess)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_RestrictedUserPublicGroupAutoGrants(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Public", Status: domain.StatusActive, SubscriptionType: domain.SubscriptionTypeStandard}}
	userRepo := &userRepoStubForGroupUpdate{user: &domain.User{ID: 42, RestrictPublicGroups: true}}
	svc := &adminServiceImpl{entClient: newAdminServiceAuthIdentityBindingTestClient(t), apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo, authCacheInvalidator: &testutil.AuthCacheInvalidatorStub{}}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.True(t, userRepo.addGroupCalled)
	require.Equal(t, int64(10), userRepo.addedGroupID)
	require.True(t, got.AutoGrantedGroupAccess)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_SubscriptionGroup_Blocked(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Sub", Status: domain.StatusActive, IsExclusive: false, SubscriptionType: domain.SubscriptionTypeSubscription}}
	userRepo := &userRepoStubForGroupUpdate{}
	userSubRepo := &userSubRepoStubForGroupUpdate{getActiveErr: domain.ErrSubscriptionNotFound}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo, userSubRepo: userSubRepo}

	// 无有效订阅时应拒绝绑定
	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.Error(t, err)
	require.Equal(t, "SUBSCRIPTION_REQUIRED", infraerrors.Reason(err))
	require.True(t, userSubRepo.called)
	require.Equal(t, int64(42), userSubRepo.calledUserID)
	require.Equal(t, int64(10), userSubRepo.calledGroupID)
	require.False(t, userRepo.addGroupCalled)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_SubscriptionGroup_RequiresRepo(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Sub", Status: domain.StatusActive, IsExclusive: false, SubscriptionType: domain.SubscriptionTypeSubscription}}
	userRepo := &userRepoStubForGroupUpdate{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo}

	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.Error(t, err)
	require.Equal(t, "SUBSCRIPTION_REPOSITORY_UNAVAILABLE", infraerrors.Reason(err))
	require.False(t, userRepo.addGroupCalled)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_SubscriptionGroup_AllowsActiveSubscription(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Sub", Status: domain.StatusActive, IsExclusive: true, SubscriptionType: domain.SubscriptionTypeSubscription}}
	userRepo := &userRepoStubForGroupUpdate{}
	userSubRepo := &userSubRepoStubForGroupUpdate{
		getActiveSub: &domain.UserSubscription{ID: 99, UserID: 42, GroupID: 10},
	}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo, userSubRepo: userSubRepo}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.NoError(t, err)
	require.True(t, userSubRepo.called)
	require.NotNil(t, got.APIKey.GroupID)
	require.Equal(t, int64(10), *got.APIKey.GroupID)
	require.False(t, userRepo.addGroupCalled)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_ExclusiveGroup_AllowedGroupAddFails_ReturnsError(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: nil}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	groupRepo := &groupRepoStubForGroupUpdate{group: &domain.Group{ID: 10, Name: "Exclusive", Status: domain.StatusActive, IsExclusive: true, SubscriptionType: domain.SubscriptionTypeStandard}}
	userRepo := &userRepoStubForGroupUpdate{addGroupErr: errors.New("db error")}
	svc := &adminServiceImpl{entClient: newAdminServiceAuthIdentityBindingTestClient(t), apiKeyRepo: apiKeyRepo, groupRepo: groupRepo, userRepo: userRepo}

	// 严格模式：AddGroupToAllowedGroups 失败时，整体操作报错
	_, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(10)})
	require.Error(t, err)
	require.Contains(t, err.Error(), "add group to user allowed groups")
	require.True(t, userRepo.addGroupCalled)
	// apiKey 不应被更新
	require.Nil(t, apiKeyRepo.updated)
}

func TestAdminService_AdminUpdateAPIKeyGroupID_Unbind_NoAllowedGroupUpdate(t *testing.T) {
	existing := &domain.APIKey{ID: 1, UserID: 42, Key: "sk-test", GroupID: testutil.Int64Ptr(10), Group: &domain.Group{ID: 10, Name: "Exclusive"}}
	apiKeyRepo := &apiKeyRepoStubForGroupUpdate{key: existing}
	userRepo := &userRepoStubForGroupUpdate{}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: apiKeyRepo, userRepo: userRepo, authCacheInvalidator: cache}

	got, err := svc.AdminUpdateAPIKey(context.Background(), 1, AdminUpdateAPIKeyInput{GroupID: testutil.Int64Ptr(0)})
	require.NoError(t, err)
	require.Nil(t, got.APIKey.GroupID)
	// 解绑时不修改 allowed_groups
	require.False(t, userRepo.addGroupCalled)
	require.False(t, got.AutoGrantedGroupAccess)
}

func TestAdminService_AdminUpdateAPIKey_ConflictRollsBackGrantAndReset(t *testing.T) {
	ctx := context.Background()
	client := newAdminServiceAuthIdentityBindingTestClient(t)
	user, err := client.User.Create().SetEmail("group-cas@example.com").SetPasswordHash("fixture").Save(ctx)
	require.NoError(t, err)
	group, err := client.Group.Create().SetName("exclusive").SetIsExclusive(true).Save(ctx)
	require.NoError(t, err)
	key := &domain.APIKey{ID: 11, UserID: user.ID, Usage5h: 7}
	repo := &apiKeyRepoStubForGroupUpdate{key: key, updateErr: domain.ErrAPIKeyGroupConflict}
	grants := &userRepoStubForGroupUpdate{insertGrant: true}
	cache := &testutil.AuthCacheInvalidatorStub{}
	svc := &adminServiceImpl{apiKeyRepo: repo, entClient: client, userRepo: grants, authCacheInvalidator: cache,
		groupRepo: &groupRepoStubForGroupUpdate{group: &domain.Group{ID: group.ID, Status: domain.StatusActive, IsExclusive: true}}}
	version := "stale"
	input := AdminUpdateAPIKeyInput{GroupID: &group.ID, ExpectedGroupVersion: &version, ResetRateLimitUsage: true}
	_, err = svc.AdminUpdateAPIKey(ctx, key.ID, input)
	require.ErrorIs(t, err, domain.ErrAPIKeyGroupConflict)
	require.False(t, grants.addGroupCalled)
	require.True(t, repo.fields.IsEmpty())

	version = key.GroupVersion()
	_, err = svc.AdminUpdateAPIKey(ctx, key.ID, input)
	require.ErrorIs(t, err, domain.ErrAPIKeyGroupConflict)
	require.True(t, grants.addGroupCalled)
	require.Zero(t, client.UserAllowedGroup.Query().CountX(ctx))
	require.Empty(t, cache.UserIDs)
	require.Empty(t, cache.Keys)
	require.Equal(t, 7.0, key.Usage5h)
	repo.updateErr = nil
	result, err := svc.AdminUpdateAPIKey(ctx, key.ID, input)
	require.NoError(t, err)
	require.Equal(t, 1, client.UserAllowedGroup.Query().CountX(ctx))
	require.Equal(t, []int64{user.ID}, cache.UserIDs)
	require.True(t, result.AutoGrantedGroupAccess)
	require.Equal(t, version, repo.updated.GroupWriteVersion)
	require.Zero(t, repo.updated.Usage5h)
	require.Equal(t, domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true, RateLimitUsage: true}, repo.fields)
}

func TestAdminService_UpdateUserGroupAccessStaleEditor(t *testing.T) {
	for _, expected := range []domain.UserGroupAccess{
		{AllowedGroups: []int64{4}},
		{AllowedGroups: []int64{4, 6}, RestrictPublicGroups: true},
	} {
		users := &userRepoStubForGroupUpdate{user: &domain.User{ID: 11, AllowedGroups: []int64{4, 6}}}
		svc := &adminServiceImpl{userRepo: users}
		desired := []int64{6}
		_, err := svc.UpdateUser(t.Context(), 11, &UpdateUserInput{AllowedGroups: &desired, ExpectedGroupAccess: &expected})
		require.ErrorIs(t, err, domain.ErrGroupAccessChanged)
		require.Equal(t, 409, infraerrors.Code(err))
	}
}

func TestAdminService_ReplaceUserGroupRejectsInvalidSourceOrTarget(t *testing.T) {
	for _, tc := range []struct {
		reason string
		change func(old, target *domain.Group)
	}{
		{"GROUP_NOT_EXCLUSIVE", func(old, _ *domain.Group) { old.IsExclusive = false }},
		{"GROUP_NOT_EXCLUSIVE", func(_, target *domain.Group) { target.IsExclusive = false }},
		{"GROUP_IS_SUBSCRIPTION", func(old, _ *domain.Group) { old.SubscriptionType = domain.SubscriptionTypeSubscription }},
		{"GROUP_IS_SUBSCRIPTION", func(_, target *domain.Group) { target.SubscriptionType = domain.SubscriptionTypeSubscription }},
		{"GROUP_PLATFORM_MISMATCH", func(old, _ *domain.Group) { old.Platform = domain.PlatformAnthropic }},
		{"GROUP_NOT_ACTIVE", func(_, target *domain.Group) { target.Status = domain.StatusDisabled }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			old := &domain.Group{ID: 4, IsExclusive: true, Status: domain.StatusDisabled, Platform: domain.PlatformOpenAI, SubscriptionType: domain.SubscriptionTypeStandard}
			target := *old
			target.ID, target.Status = 6, domain.StatusActive
			tc.change(old, &target)
			svc := &adminServiceImpl{groupRepo: &groupRepoStubForGroupUpdate{byID: map[int64]*domain.Group{4: old, 6: &target}}}
			_, err := svc.ReplaceUserGroup(context.Background(), 11, 4, 6)
			require.Equal(t, tc.reason, infraerrors.Reason(err))
		})
	}
}

func TestAdminService_AdminUpdateAPIKeyGroupID_RoutingMatchesSavedGroup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current int64
		target  int64
		want    []int64
	}{
		{"switch", 4, 6, []int64{6}},
		{"promote fallback with ceiling", 4, 8, []int64{8}},
		{"repair stale bindings on reselect", 6, 6, []int64{6}},
		{"unbind", 4, 0, nil},
		{"same primary retains fallbacks and ceiling", 4, 4, []int64{4, 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ceiling := 1.5
			key := testutil.RoutingAPIKey(testutil.ActiveRoutingGroup(4), testutil.ActiveRoutingGroup(8), &ceiling)
			key.GroupBindings[1].MaxRateMultiplier = &ceiling
			key.GroupID = &tc.current
			key.ID, key.UserID, key.Key = 6, 42, "test-key"
			repo := &apiKeyRepoStubForGroupUpdate{key: key}
			groups := &groupRepoStubForGroupUpdate{group: testutil.ActiveRoutingGroup(tc.target)}
			cache := &testutil.AuthCacheInvalidatorStub{}
			svc := &adminServiceImpl{apiKeyRepo: repo, groupRepo: groups, authCacheInvalidator: cache}
			got, err := svc.AdminUpdateAPIKey(context.Background(), key.ID, AdminUpdateAPIKeyInput{GroupID: &tc.target})
			require.NoError(t, err)
			require.Equal(t, domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true}, repo.fields)
			require.Equal(t, []string{key.Key}, cache.Keys)
			require.Equal(t, repo.updated.GroupBindings, got.APIKey.GroupBindings)
			if tc.target == 0 {
				require.Empty(t, repo.updated.GroupBindings)
				require.Nil(t, got.APIKey.Group)
				require.Nil(t, got.APIKey.GroupID)
				return
			}
			require.Equal(t, tc.want, testutil.BindingGroupIDs(repo.updated.GroupBindings))
			if tc.target == 4 || tc.target == 8 {
				require.Equal(t, ceiling, *repo.updated.GroupBindings[0].MaxRateMultiplier)
			}
			routed := got.APIKey.CloneForRequest()
			ctx := domain.WithAPIKeyGroupRouting(context.Background(), routed)
			require.Equal(t, tc.target, *routed.GroupID)
			require.Equal(t, tc.target, routed.Group.ID)
			candidates, ok := domain.ApiKeyGroupRoutingCandidates(ctx, routed.GroupID)
			require.True(t, ok)
			require.Equal(t, tc.want, testutil.BindingGroupIDs(candidates))
		})
	}
}
