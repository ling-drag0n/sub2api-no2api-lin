package openai

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/stretchr/testify/require"
)

type siwcGuardPauseRepo struct {
	ports.AccountRepository
	paused []int64
	err    error
}

func (r *siwcGuardPauseRepo) PauseSIWCUsageLimit(_ context.Context, account *domain.Account) error {
	r.paused = append(r.paused, account.ID)
	return r.err
}

func TestSIWCGuardOnlyPausesOnExplicitSharingLimit(t *testing.T) {
	account := &domain.Account{ID: 81, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"auth_mode": domain.OpenAIAuthModeSIWC, "access_token": "fixture-access",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}}
	repo := &siwcGuardPauseRepo{}
	service := NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(nil, nil, nil), nil)
	capture := &quotaAccountTransportCapture{responseCode: 429, responseBody: `{"error":{"code":"rate_limit_exceeded"}}`}
	service.SetHTTPUpstream(capture, nil)
	ctx := context.Background()
	_, reason, err := service.InspectGuardAuthorization(ctx, account)
	require.Error(t, err)
	require.Equal(t, "verification_unavailable", reason)
	require.Empty(t, repo.paused)

	capture.responseBody = `{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}`
	_, reason, err = service.InspectGuardAuthorization(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "siwc_usage_limit", reason)
	require.Equal(t, []int64{81}, repo.paused)
	require.Equal(t, sharedopenai.SIWCResource+"/models", capture.request.URL.String())

	account.Schedulable = false
	capture.responseCode, capture.responseBody = 200, `{"data":[{"id":"fixture"}]}`
	_, reason, err = service.InspectGuardAuthorization(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "no_issue", reason)
	require.False(t, account.Schedulable)
	require.Len(t, repo.paused, 1)

	account.Schedulable = true
	repo.err = domain.ErrAccountPauseSuperseded
	capture.responseCode, capture.responseBody = 429, `{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}`
	_, _, err = service.InspectGuardAuthorization(ctx, account)
	require.ErrorIs(t, err, domain.ErrAccountPauseSuperseded)
}

func TestSIWCGuardProbeUsesReadOnlyModelCatalog(t *testing.T) {
	account := &domain.Account{ID: 81, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode": domain.OpenAIAuthModeSIWC, "access_token": "fixture-access",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}}
	capture := &quotaAccountTransportCapture{responseCode: http.StatusOK, responseBody: `{"models":[{"slug":"account-model","visibility":"list"}]}`}
	service := NewOpenAIQuotaService(nil, nil, nil, nil)
	service.tokenProvider = NewOpenAITokenProvider(nil, nil, nil)
	service.SetHTTPUpstream(capture, nil)
	_, reason, err := service.probeAuthorization(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "no_issue", reason)
	require.Equal(t, http.MethodGet, capture.request.Method, "authorization inspection must not generate paid inference")
	require.Equal(t, sharedopenai.SIWCResource+"/models", capture.request.URL.String())
	require.Empty(t, capture.requestBody)
	require.Equal(t, "Bearer fixture-access", capture.request.Header.Get("Authorization"))
	require.Empty(t, capture.request.Header.Get("ChatGPT-Account-Id"))
}
