package gateway

import (
	"context"
	"errors"
	"testing"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ctxkey"
	"github.com/stretchr/testify/require"
)

func newOrderedImageRoutingContext(t *testing.T) (context.Context, *domain.APIKey, *domain.Group, *domain.Group) {
	t.Helper()
	groupA := &domain.Group{ID: 101, Platform: domain.PlatformOpenAI, Status: domain.StatusActive, Hydrated: true}
	groupB := &domain.Group{ID: 202, Platform: domain.PlatformOpenAI, Status: domain.StatusActive, Hydrated: true}
	primaryID := groupA.ID
	key := &domain.APIKey{
		ID:      1,
		UserID:  7,
		User:    &domain.User{ID: 7},
		GroupID: &primaryID,
		Group:   groupA,
		GroupBindings: []domain.APIKeyRuntimeGroupBinding{
			{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: groupA.ID}, Group: groupA},
			{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: groupB.ID}, Group: groupB},
		},
	}
	return domain.WithAPIKeyGroupRouting(t.Context(), key), key, groupA, groupB
}

func TestSelectOpenAIAccountByGroupUsesOrderedGroupContextAndCommitsOnlySuccess(t *testing.T) {
	ctx, key, groupA, groupB := newOrderedImageRoutingContext(t)
	var attempted []int64
	var capabilities []domain.OpenAIImagesCapability

	selection, _, err := SelectOpenAIAccountByGroup(ctx, key.GroupID,
		func(attempt context.Context, groupID *int64, group *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
			require.NotNil(t, groupID)
			require.NotNil(t, group)
			attempted = append(attempted, *groupID)
			attemptGroup, ok := attempt.Value(ctxkey.Group).(*domain.Group)
			require.True(t, ok, "callback must receive the candidate group context")
			require.Equal(t, group.ID, attemptGroup.ID)
			if group.ID == groupA.ID {
				capabilities = append(capabilities, domain.OpenAIImagesCapabilityNative)
				return nil, domain.OpenAIAccountScheduleDecision{}, domain.ErrNoAvailableAccounts
			}
			capabilities = append(capabilities, domain.OpenAIImagesCapabilityBasic)
			return &appscheduler.AccountSelectionResult{Account: &domain.Account{ID: 9002}}, domain.OpenAIAccountScheduleDecision{}, nil
		})

	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(9002), selection.Account.ID)
	require.Equal(t, []int64{groupA.ID, groupB.ID}, attempted)
	require.Equal(t, []domain.OpenAIImagesCapability{domain.OpenAIImagesCapabilityNative, domain.OpenAIImagesCapabilityBasic}, capabilities)
	require.Equal(t, groupB.ID, *key.GroupID, "only the successful candidate may update the request-local key")
	require.Same(t, groupB, key.Group)
}

func TestSelectOpenAIAccountByGroupStopsOnNonCapacityError(t *testing.T) {
	ctx, key, groupA, groupB := newOrderedImageRoutingContext(t)
	fatal := errors.New("upstream policy failure")
	var attempted []int64

	selection, _, err := SelectOpenAIAccountByGroup(ctx, key.GroupID,
		func(_ context.Context, groupID *int64, _ *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
			attempted = append(attempted, *groupID)
			return nil, domain.OpenAIAccountScheduleDecision{}, fatal
		})

	require.ErrorIs(t, err, fatal)
	require.Nil(t, selection)
	require.Equal(t, []int64{groupA.ID}, attempted)
	require.Equal(t, groupA.ID, *key.GroupID)
	require.Same(t, groupA, key.Group)
	_ = groupB
}

func TestSelectOpenAIAccountByGroupRetriesFromSelectedGroup(t *testing.T) {
	ctx, key, groupA, groupB := newOrderedImageRoutingContext(t)
	firstAttempts := make([]int64, 0, 2)
	_, _, err := SelectOpenAIAccountByGroup(ctx, key.GroupID,
		func(_ context.Context, groupID *int64, group *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
			firstAttempts = append(firstAttempts, *groupID)
			if group.ID == groupA.ID {
				return nil, domain.OpenAIAccountScheduleDecision{}, domain.ErrNoAvailableAccounts
			}
			return &appscheduler.AccountSelectionResult{Account: &domain.Account{ID: 9010}}, domain.OpenAIAccountScheduleDecision{}, nil
		})
	require.NoError(t, err)
	require.Equal(t, []int64{groupA.ID, groupB.ID}, firstAttempts)
	require.Equal(t, groupB.ID, *key.GroupID)
	candidates, routed := domain.ApiKeyGroupRoutingCandidates(ctx, key.GroupID)
	require.True(t, routed)
	require.Len(t, candidates, 1)
	require.Equal(t, groupB.ID, candidates[0].GroupID)

	secondAttempts := make([]int64, 0, 1)
	_, _, err = SelectOpenAIAccountByGroup(ctx, key.GroupID,
		func(_ context.Context, groupID *int64, _ *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
			secondAttempts = append(secondAttempts, *groupID)
			return &appscheduler.AccountSelectionResult{Account: &domain.Account{ID: 9011}}, domain.OpenAIAccountScheduleDecision{}, nil
		})
	require.NoError(t, err)
	require.Equal(t, []int64{groupB.ID}, secondAttempts, "a later retry must continue after the selected group")
}
