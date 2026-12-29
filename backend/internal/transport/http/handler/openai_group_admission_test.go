package handler

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	gatewaycore "github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ctxkey"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	middleware "github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestSelectedGroupRPMReleasesSlotAndStopsRetry(t *testing.T) {
	counter := &testutil.UserRPMCacheStub{UserGroupCounts: []int{2}, UserCounts: []int{1}}
	svc := appbilling.NewBillingCacheService(nil, nil, nil, nil, counter, nil, &config.Config{}, nil)
	t.Cleanup(svc.Stop)
	handler := &OpenAIGatewayHandler{gatewayService: &gatewaycore.OpenAIGatewayService{}, billingCacheService: svc}
	a := &domain.Group{ID: 1, Status: domain.StatusActive, Platform: domain.PlatformOpenAI, Hydrated: true, RPMLimit: 100}
	b := &domain.Group{ID: 2, Status: domain.StatusActive, Platform: domain.PlatformOpenAI, Hydrated: true, RPMLimit: 1}
	key := &domain.APIKey{UserID: 7, User: &domain.User{ID: 7, RPMLimit: 2}}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: a.ID}, Group: a},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: b.ID}, Group: b},
	})
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(domain.WithAPIKeyGroupRouting(t.Context(), key))
	c.Set(string(middleware.ContextKeyAPIKey), key)
	ctx := withDeferredGroupRPM(c, key)
	require.NoError(t, svc.CheckRPM(ctx, key.User, key.Group))
	require.Zero(t, counter.UserGroupCalls)
	domain.MarkAPIKeyGroupRoutingSelected(ctx, b.ID)
	var releases atomic.Int64
	streamStarted := false
	release, result := handler.acquireResponsesAccountSlot(c, key.GroupID, "",
		profitControlAcquiredSelection(3, 1, &releases), false, &streamStarted, zap.NewNop())
	require.Nil(t, release)
	require.Equal(t, accountSlotAcquireFailed, result)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.NotEmpty(t, recorder.Header().Get("Retry-After"))
	require.EqualValues(t, 1, releases.Load())
	require.Same(t, b, c.Request.Context().Value(ctxkey.Group))
	require.ErrorIs(t, checkSelectedGroupRPM(ctx, svc, key), appbilling.ErrGroupRPMExceeded)
	require.EqualValues(t, 1, counter.UserGroupCalls)
	require.EqualValues(t, 1, counter.UserCalls)
}
