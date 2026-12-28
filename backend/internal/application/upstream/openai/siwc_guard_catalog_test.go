package openai

import (
	"context"
	"net/http"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	tokenrefresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func TestSIWCGuardProbeCatalogClassification(t *testing.T) {
	for _, tt := range []struct {
		name, body, reason string
		status             int
	}{
		{"public list", `{"object":"list","data":[{"id":"gpt-5.4","object":"model"}]}`, "no_issue", 200},
		{"compatible catalog", `{"models":[{"slug":"account-model"}]}`, "no_issue", 200},
		{"no content", " ", "verification_unavailable", 204},
		{"partial", `{"data":[{"id":"fixture"}]}`, "verification_unavailable", 206},
		{"html", "<html>private_value</html>", "verification_unavailable", 200},
		{"truncated", `{"data":[{"id":"fixture"}]`, "verification_unavailable", 200},
		{"unrelated", `{"ok":true}`, "verification_unavailable", 200},
		{"error", `{"error":{"message":"private_value"},"data":[{"id":"fixture"}]}`, "verification_unavailable", 200},
		{"empty", `{"object":"list","data":[]}`, "verification_unavailable", 200},
		{"invalid id", `{"data":[{"id":" "}]}`, "verification_unavailable", 200},
		{"unauthorized", `{"error":{"code":"invalid_token"}}`, "authentication_failed", 401},
		{"account disabled", `{"error":{"code":"account_disabled"}}`, "account_disabled", 403},
		{"permission", `{"error":{"code":"subscription_sharing_user_not_eligible"}}`, "additional_verification", 403},
		{"throttled", `{}`, "verification_unavailable", 429},
		{"upstream failure", `{}`, "verification_unavailable", 502},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := &domain.Account{ID: 82, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: map[string]any{
					"auth_mode": domain.OpenAIAuthModeSIWC, "access_token": "fixture-access",
					"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				}}
			capture := &quotaAccountTransportCapture{responseCode: tt.status, responseBody: tt.body}
			service := NewOpenAIQuotaService(nil, nil, nil, nil)
			service.tokenProvider = NewOpenAITokenProvider(nil, nil, nil)
			service.SetHTTPUpstream(capture, nil)
			_, reason, err := service.InspectGuardAuthorization(context.Background(), account)
			require.Equal(t, tt.reason, reason)
			if tt.reason == "verification_unavailable" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "private_value")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, http.MethodGet, capture.request.Method)
			require.Equal(t, "/v1/models", capture.request.URL.Path)
		})
	}
}

func TestSIWCGuardExpiredTokenRequiresDurableRejection(t *testing.T) {
	identity := siwcfixture.New(t)
	for _, tt := range []struct {
		name, code, state, reason string
		status                    int
	}{
		{"invalid grant", "invalid_grant", "terminal", "refresh_failed", 400},
		{"revoked", "token_revoked", "terminal", "token_revoked", 401},
		{"permission", "access_denied", "terminal", "additional_verification", 403},
		{"configuration", "invalid_client", "terminal", "client_mismatch", 400},
		{"quota", "insufficient_quota", "terminal", "verification_unavailable", 403},
		{"throttle with conflicting code", "invalid_grant", "intent", "verification_unavailable", 429},
		{"outage with conflicting code", "token_revoked", "intent", "verification_unavailable", 503},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := newDurableSIWCAccount(identity)
			account.Credentials["expires_at"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			repo := newSIWCJournalRepo(account)
			rejected := gatewayprotocol.OpenAIAuthenticatedError(502, "OPENAI_SIWC_TOKEN_FAILED", "SIWC refresh",
				tt.status, nil, []byte(`{"error":{"code":"`+tt.code+`"}}`))
			client := &blockingSIWCRefreshClient{refreshErr: rejected}
			svc := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)
			provider := NewOpenAITokenProvider(repo, nil, svc)
			provider.SetRefreshAPI(tokenrefresh.NewOAuthRefreshAPI(repo, nil), NewOpenAITokenRefresher(svc, repo))
			capture := &quotaAccountTransportCapture{}
			quota := NewOpenAIQuotaService(repo, nil, provider, nil)
			quota.SetHTTPUpstream(capture, nil)
			for range 2 {
				observed, reason, err := quota.InspectGuardAuthorization(context.Background(), account)
				require.Equal(t, tt.reason, reason)
				if reason != "verification_unavailable" {
					require.NoError(t, err)
					require.Equal(t, repo.snapshot().Credentials, observed.Credentials)
				} else {
					require.Error(t, err)
				}
				journal, err := readSIWCRefreshJournal(repo.snapshot())
				require.NoError(t, err)
				require.NotNil(t, journal)
				require.Equal(t, tt.state, journal.State)
				require.Equal(t, 1, client.callCount())
				require.Nil(t, capture.request)
				require.NotContains(t, account.Credentials, siwcRefreshJournalKey)
			}
		})
	}
}

func TestSIWCGuardRevocationReturnsActualBearerOwner(t *testing.T) {
	original := newDurableSIWCAccount(siwcfixture.New(t))
	current := cloneSIWCJournalAccount(original)
	current.Credentials["access_token"] = "rotated-access"
	current.Credentials["refresh_token"] = "rotated-refresh"
	repo := newSIWCJournalRepo(current)
	cache := &stubQuotaTokenCache{tokens: map[string]string{domain.OpenAITokenCacheKey(original): "rotated-access"}}
	service := NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, cache, nil), nil)
	capture := &quotaAccountTransportCapture{responseCode: 401, responseBody: `{"error":{"code":"token_revoked"}}`}
	service.SetHTTPUpstream(capture, nil)

	observed, reason, err := service.InspectGuardAuthorization(context.Background(), original)
	require.NoError(t, err)
	require.Equal(t, "token_revoked", reason)
	require.Equal(t, "Bearer rotated-access", capture.request.Header.Get("Authorization"))
	require.Equal(t, current.Credentials, observed.Credentials)
	require.Equal(t, "old-access-token", original.GetOpenAIAccessToken())
}

func TestSIWCGuardRejectionMustMatchInspectedGrant(t *testing.T) {
	account := newDurableSIWCAccount(siwcfixture.New(t))
	for _, key := range []string{"siwc_subject", "client_id", "siwc_host_id", "refresh_token", "fingerprint", "receipt", "error_code"} {
		t.Run(key, func(t *testing.T) {
			current := cloneSIWCJournalAccount(account)
			journal := map[string]any{
				"state": "terminal", "operation_id": "fixture-op",
				"fingerprint": siwcGrantFingerprint(current), "error_code": "invalid_grant",
			}
			switch key {
			case "fingerprint", "receipt", "error_code":
				journal[key] = "other"
			default:
				current.Credentials[key] = "other"
				journal["fingerprint"] = siwcGrantFingerprint(current)
			}
			current.Credentials[siwcRefreshJournalKey] = journal
			service := NewOpenAIQuotaService(newSIWCJournalRepo(current), nil, nil, nil)
			rejected, reason := service.rejectedSIWCGrant(context.Background(), account)
			require.Nil(t, rejected)
			require.Empty(t, reason)
		})
	}
}
