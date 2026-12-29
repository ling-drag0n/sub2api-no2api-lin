package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGroupRoutingChecksCurrentGroupContract(t *testing.T) {
	primary := &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive}
	secondary := &Group{ID: 2, Platform: PlatformOpenAI, Status: StatusActive}
	key := &APIKey{User: &User{ID: 7}}
	key.SetGroupBindings([]APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: 1}, Group: primary},
		{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: 2}, Group: secondary},
	})
	require.Len(t, EligibleAPIKeyGroupBindings(key), 2)
	secondary.SubscriptionType = SubscriptionTypeSubscription
	require.Len(t, EligibleAPIKeyGroupBindings(key), 1)
	secondary.SubscriptionType = SubscriptionTypeStandard
	secondary.Platform = PlatformAnthropic
	require.Len(t, EligibleAPIKeyGroupBindings(key), 1)
	secondary.Platform = PlatformOpenAI
	primary.SubscriptionType = SubscriptionTypeSubscription
	ctx := WithAPIKeyGroupRouting(t.Context(), key)
	require.Equal(t, secondary.ID, *key.GroupID)
	candidates, routed := ApiKeyGroupRoutingCandidates(ctx, key.GroupID)
	require.True(t, routed)
	require.Len(t, candidates, 1)
	MarkAPIKeyGroupRoutingSelected(ctx, primary.ID)
	require.Same(t, secondary, key.Group)
	key.SetGroupBindings(key.GroupBindings[:1])
	require.Len(t, EligibleAPIKeyGroupBindings(key), 1, "单独绑定的订阅组由订阅中间件验证")
}
