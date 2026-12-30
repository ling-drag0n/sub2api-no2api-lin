package accounts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const testSIWCSharingLimitEvent = `{"type":"error","error":{"type":"invalid_request_error","code":"subscription_sharing_usage_limit_exceeded","message":"Please try again later."}}`

type accountTestSIWCPauseRepo struct {
	ports.AccountRepository
	paused []int64
}

func (r *accountTestSIWCPauseRepo) PauseSIWCUsageLimit(_ context.Context, account *domain.Account) error {
	r.paused = append(r.paused, account.ID)
	return nil
}

func testAccountTestSIWCAccount() *domain.Account {
	return &domain.Account{
		ID: 746, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
		Status:      domain.StatusActive, Schedulable: true,
	}
}

func TestAccountTestSIWCProbeLimit(t *testing.T) {
	repo := &accountTestSIWCPauseRepo{}
	service := &AccountTestService{accountRepo: repo}
	account := testAccountTestSIWCAccount()

	require.Equal(t, siwcUsageLimitProbeError, service.checkSIWCProbeLimit(t.Context(), account, []byte(testSIWCSharingLimitEvent)))
	require.Equal(t, []int64{746}, repo.paused)

	account.Schedulable = false
	require.Equal(t, siwcUsageLimitProbeError+" (pause not applied)", service.checkSIWCProbeLimit(t.Context(), account, []byte(testSIWCSharingLimitEvent)))
	account.Extra = map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountPauseSourceSIWCUsageLimit}
	require.Equal(t, siwcUsageLimitProbeError, service.checkSIWCProbeLimit(t.Context(), account, []byte(testSIWCSharingLimitEvent)))
	require.Empty(t, service.checkSIWCProbeLimit(t.Context(), account, []byte(`{"error":{"message":"subscription_sharing_usage_limit_exceeded"}}`)))
	require.Empty(t, service.checkSIWCProbeLimit(t.Context(), &domain.Account{
		ID: 747, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "oauth"},
		Status:      domain.StatusActive, Schedulable: true,
	}, []byte(testSIWCSharingLimitEvent)))
	require.Equal(t, []int64{746}, repo.paused)
}

func TestAccountTestProcessOpenAIStreamPausesSIWCBeforeGenericProbeHandling(t *testing.T) {
	repo := &accountTestSIWCPauseRepo{}
	service := &AccountTestService{accountRepo: repo}
	account := testAccountTestSIWCAccount()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/test", strings.NewReader(""))
	body := strings.NewReader("data: " + testSIWCSharingLimitEvent + "\n\n")

	err := service.processOpenAIStreamForAccount(c, body, account)

	require.EqualError(t, err, siwcUsageLimitProbeError)
	require.Equal(t, []int64{746}, repo.paused)
	require.Contains(t, recorder.Body.String(), `"type":"error"`)
}
