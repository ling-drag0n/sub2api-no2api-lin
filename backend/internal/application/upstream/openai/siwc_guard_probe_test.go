package openai

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/stretchr/testify/require"
)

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
	reason, err := service.probeAuthorization(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "no_issue", reason)
	require.Equal(t, http.MethodGet, capture.request.Method, "authorization inspection must not generate paid inference")
	require.Equal(t, sharedopenai.SIWCResource+"/models", capture.request.URL.String())
	require.Empty(t, capture.requestBody)
	require.Equal(t, "Bearer fixture-access", capture.request.Header.Get("Authorization"))
	require.Empty(t, capture.request.Header.Get("ChatGPT-Account-Id"))
}
