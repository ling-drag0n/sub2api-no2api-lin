package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	gatewaycore "github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ctxkey"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGeminiImageGateChecksEachGroupsOwnMapping(t *testing.T) {
	a := &domain.Group{ID: 1, Status: domain.StatusActive, Platform: domain.PlatformGemini, Hydrated: true}
	b := &domain.Group{ID: 2, Status: domain.StatusActive, Platform: domain.PlatformGemini, Hydrated: true}
	key := &domain.APIKey{}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: a.ID}, Group: a},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: b.ID}, Group: b},
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini", nil).
		WithContext(domain.WithAPIKeyGroupRouting(t.Context(), key))
	h := &GatewayHandler{gatewayService: &gatewaycore.GatewayService{}}
	mapping := appbilling.ChannelMappingResult{Mapped: true, MappedModel: "gemini-3-pro-image"}
	require.False(t, h.geminiImageGenerationRejected(c, key, nil, "gemini-3.7-flash", &mapping, ""))
	require.Same(t, b, key.Group)
	require.Equal(t, "gemini-3.7-flash", mapping.MappedModel)
	require.False(t, mapping.Mapped)
	require.Same(t, b, c.Request.Context().Value(ctxkey.Group))
}

func TestGeminiDeferredGroupRPMUsesSelectedBinding(t *testing.T) {
	counter := &testutil.UserRPMCacheStub{UserGroupCounts: []int{1}, UserCounts: []int{1}}
	svc := appbilling.NewBillingCacheService(nil, nil, nil, nil, counter, nil, &config.Config{}, nil)
	t.Cleanup(svc.Stop)

	primary := &domain.Group{ID: 11, Status: domain.StatusActive, Platform: domain.PlatformGemini, Hydrated: true, RPMLimit: 100}
	selected := &domain.Group{ID: 12, Status: domain.StatusActive, Platform: domain.PlatformGemini, Hydrated: true, RPMLimit: 100}
	key := &domain.APIKey{UserID: 7, User: &domain.User{ID: 7, RPMLimit: 10}}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: primary.ID}, Group: primary},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: selected.ID}, Group: selected},
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini", nil).
		WithContext(domain.WithAPIKeyGroupRouting(t.Context(), key))

	billingCtx := withDeferredGroupRPM(c, key)
	require.NoError(t, svc.CheckRPM(billingCtx, key.User, key.Group))
	require.Zero(t, counter.UserGroupCalls, "initial Gemini admission must not charge the first candidate group")

	domain.MarkAPIKeyGroupRoutingSelected(billingCtx, selected.ID)
	selectedCtx := domain.WithSelectedAPIKeyGroup(billingCtx, key.GroupID)
	c.Request = c.Request.WithContext(selectedCtx)
	require.Same(t, selected, selectedCtx.Value(ctxkey.Group))
	require.NoError(t, checkSelectedGroupRPM(selectedCtx, svc, key))
	require.NoError(t, checkSelectedGroupRPM(selectedCtx, svc, key), "same selected group is idempotent")
	require.EqualValues(t, 1, counter.UserGroupCalls)
	require.EqualValues(t, 1, counter.UserCalls)
}
