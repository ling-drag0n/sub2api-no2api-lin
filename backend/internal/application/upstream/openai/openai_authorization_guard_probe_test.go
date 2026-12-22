package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardProbeReadOnlyClassification(t *testing.T) {
	for _, test := range []struct {
		name, body, reason string
		code               int
		wantError          bool
	}{
		{"valid", `{"plan_type":"plus","rate_limit":{}}`, "no_issue", 200, false},
		{"valid limit", `{"rate_limit":{}}`, "no_issue", 200, false},
		{"authentication", `{"error":{"code":"token_invalidated"}}`, "authentication_failed", 401, false},
		{"disabled", `{"error":{"code":"account_deactivated"}}`, "account_disabled", 403, false},
		{"challenge", `{"error":{"code":"verification_required"}}`, "additional_verification", 403, false},
		{"rate limit", `{}`, "verification_unavailable", 429, true},
		{"outage", `{}`, "verification_unavailable", 503, true},
		{"html", `<html>fixture</html>`, "verification_unavailable", 200, true},
		{"null", `null`, "verification_unavailable", 200, true},
		{"unrelated json", `{"ok":true}`, "verification_unavailable", 200, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			account := &domain.Account{
				ID: 71, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusError, Schedulable: false,
				Credentials: map[string]any{"access_token": "fixture-token", "refresh_token": "fixture-refresh", "chatgpt_account_id": "workspace"},
				Extra:       map[string]any{"custom": "preserved"},
			}
			before, err := json.Marshal(account)
			require.NoError(t, err)
			capture := &quotaAccountTransportCapture{responseCode: test.code, responseBody: test.body}
			service := NewOpenAIQuotaService(nil, nil, nil, nil)
			service.SetHTTPUpstream(capture, nil)
			reason, err := service.probeAuthorization(context.Background(), account)
			require.Equal(t, test.reason, reason)
			require.Equal(t, test.wantError, err != nil)
			require.Equal(t, http.MethodGet, capture.request.Method)
			require.Equal(t, chatGPTUsageURL, capture.request.URL.String())
			require.Equal(t, "Bearer fixture-token", capture.request.Header.Get("Authorization"))
			require.Equal(t, "workspace", capture.request.Header.Get("ChatGPT-Account-Id"))
			require.Empty(t, capture.request.Header.Get("Cookie"))
			require.Empty(t, capture.requestBody)
			after, err := json.Marshal(account)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after))
		})
	}
}

func TestAuthorizationGuardProbeRejectsUnsupportedWithoutNetwork(t *testing.T) {
	for _, account := range []*domain.Account{
		nil,
		{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey},
		{Platform: domain.PlatformGemini, Type: domain.AccountTypeOAuth},
	} {
		service := NewOpenAIQuotaService(nil, nil, nil, nil)
		reason, err := service.probeAuthorization(context.Background(), account)
		require.Error(t, err)
		require.Equal(t, "unsupported_account", reason)
	}
}

func TestAuthorizationGuardProbeRequiresBusinessTransport(t *testing.T) {
	service := NewOpenAIQuotaService(nil, nil, nil, nil)
	reason, err := service.probeAuthorization(context.Background(), &domain.Account{
		Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture", "chatgpt_account_id": "workspace"},
	})
	require.Error(t, err)
	require.Equal(t, "verification_unavailable", reason)
}

type authorizationGuardAccountRepository struct {
	ports.AccountRepository
	account *domain.Account
}

func (r *authorizationGuardAccountRepository) GetByID(context.Context, int64) (*domain.Account, error) {
	return domain.SnapshotOAuthRefreshAccount(r.account), nil
}

type authorizationGuardRefreshCoordinator struct {
	repo *authorizationGuardAccountRepository
}

func (c *authorizationGuardRefreshCoordinator) RefreshIfNeeded(
	context.Context,
	*domain.Account,
	ports.OAuthRefreshExecutor,
	time.Duration,
) (*domain.OAuthRefreshResult, error) {
	return nil, errors.New("not used")
}

func (c *authorizationGuardRefreshCoordinator) RefreshNow(
	ctx context.Context,
	account *domain.Account,
	executor ports.OAuthRefreshExecutor,
) (*domain.OAuthRefreshResult, error) {
	credentials, err := executor.Refresh(ctx, account)
	if err != nil {
		return nil, err
	}
	refreshed := domain.SnapshotOAuthRefreshAccount(account)
	refreshed.Credentials = credentials
	c.repo.account = refreshed
	return &domain.OAuthRefreshResult{
		Refreshed:      true,
		NewCredentials: credentials,
		Account:        refreshed,
	}, nil
}

type authorizationGuardRefreshExecutor struct {
	err error
}

func (authorizationGuardRefreshExecutor) CanRefresh(*domain.Account) bool { return true }

func (authorizationGuardRefreshExecutor) NeedsRefresh(*domain.Account, time.Duration) bool {
	return true
}

func (e authorizationGuardRefreshExecutor) Refresh(context.Context, *domain.Account) (map[string]any, error) {
	if e.err != nil {
		return nil, e.err
	}
	return map[string]any{
		"access_token":       "new-access",
		"refresh_token":      "new-refresh",
		"chatgpt_account_id": "workspace",
	}, nil
}

func (authorizationGuardRefreshExecutor) CacheKey(account *domain.Account) string {
	return domain.OpenAITokenCacheKey(account)
}

type authorizationGuardProbeTransport struct {
	tokens []string
}

func (t *authorizationGuardProbeTransport) DoWithTLS(
	req *http.Request,
	_ string,
	_ int64,
	_ int,
	_ *tlsfingerprint.Profile,
) (*http.Response, error) {
	t.tokens = append(t.tokens, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	return &http.Response{
		StatusCode: http.StatusUnauthorized,
		Status:     http.StatusText(http.StatusUnauthorized),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"token_invalidated"}}`)),
	}, nil
}

func (t *authorizationGuardProbeTransport) Do(
	req *http.Request,
	proxyURL string,
	accountID int64,
	accountConcurrency int,
) (*http.Response, error) {
	return t.DoWithTLS(req, proxyURL, accountID, accountConcurrency, nil)
}

func TestInspectGuardAuthorizationReturnsRefreshedSnapshotAfterRefresh(t *testing.T) {
	original := &domain.Account{
		ID:       72,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "old-access",
			"refresh_token":      "old-refresh",
			"chatgpt_account_id": "workspace",
		},
	}
	repo := &authorizationGuardAccountRepository{account: original}
	provider := NewOpenAITokenProvider(repo, nil, nil)
	provider.SetRefreshAPI(&authorizationGuardRefreshCoordinator{repo: repo}, authorizationGuardRefreshExecutor{})
	transport := &authorizationGuardProbeTransport{}
	service := NewOpenAIQuotaService(repo, nil, provider, nil)
	service.SetHTTPUpstream(transport, nil)

	observed, reason, err := service.InspectGuardAuthorization(context.Background(), original)

	require.NoError(t, err)
	require.Equal(t, "authentication_failed", reason)
	require.NotNil(t, observed)
	require.Equal(t, "new-access", observed.GetOpenAIAccessToken())
	require.Equal(t, []string{"old-access", "new-access"}, transport.tokens)
	require.Equal(t, "old-access", original.GetOpenAIAccessToken())
}

func TestInspectGuardAuthorizationUsesSharedPermanentRefreshClassifier(t *testing.T) {
	for _, test := range []struct {
		name, code, wantReason string
		status                 int
		wantError              bool
	}{
		{name: "refresh token reused", code: "refresh_token_reused", status: http.StatusUnauthorized, wantReason: "refresh_failed"},
		{name: "invalid refresh token", code: "invalid_refresh_token", status: http.StatusBadRequest, wantReason: "refresh_failed"},
		{name: "rate limited", code: "refresh_token_reused", status: http.StatusTooManyRequests, wantReason: "verification_unavailable", wantError: true},
		{name: "upstream unavailable", code: "refresh_token_reused", status: http.StatusServiceUnavailable, wantReason: "verification_unavailable", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := &domain.Account{
				ID:       74,
				Platform: domain.PlatformOpenAI,
				Type:     domain.AccountTypeOAuth,
				Credentials: map[string]any{
					"access_token":       "old-access",
					"refresh_token":      "old-refresh",
					"chatgpt_account_id": "workspace",
				},
			}
			repo := &authorizationGuardAccountRepository{account: original}
			refreshErr := gatewayprotocol.OpenAIAuthenticatedError(
				502, "OPENAI_OAUTH_TOKEN_REFRESH_FAILED", "refresh failed", test.status,
				nil, []byte(`{"error":{"code":"`+test.code+`"}}`),
			)
			provider := NewOpenAITokenProvider(repo, nil, nil)
			provider.SetRefreshAPI(&authorizationGuardRefreshCoordinator{repo: repo}, authorizationGuardRefreshExecutor{err: refreshErr})
			transport := &authorizationGuardProbeTransport{}
			service := NewOpenAIQuotaService(repo, nil, provider, nil)
			service.SetHTTPUpstream(transport, nil)

			observed, reason, err := service.InspectGuardAuthorization(context.Background(), original)

			require.Equal(t, test.wantReason, reason)
			require.Equal(t, test.wantError, err != nil)
			require.Same(t, original, observed)
			require.Equal(t, []string{"old-access"}, transport.tokens)
		})
	}
}

func TestInspectGuardAuthorizationKeepsOriginalSnapshotWithoutRefresh(t *testing.T) {
	original := &domain.Account{
		ID:       73,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "valid-access",
			"refresh_token":      "valid-refresh",
			"chatgpt_account_id": "workspace",
		},
	}
	transport := &authorizationGuardProbeTransportOK{}
	service := NewOpenAIQuotaService(nil, nil, nil, nil)
	service.SetHTTPUpstream(transport, nil)

	observed, reason, err := service.InspectGuardAuthorization(context.Background(), original)

	require.NoError(t, err)
	require.Equal(t, "no_issue", reason)
	require.Same(t, original, observed)
}

type authorizationGuardProbeTransportOK struct{}

func (*authorizationGuardProbeTransportOK) DoWithTLS(
	*http.Request,
	string,
	int64,
	int,
	*tlsfingerprint.Profile,
) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"plan_type":"plus"}`)),
	}, nil
}

func (t *authorizationGuardProbeTransportOK) Do(
	req *http.Request,
	proxyURL string,
	accountID int64,
	accountConcurrency int,
) (*http.Response, error) {
	return t.DoWithTLS(req, proxyURL, accountID, accountConcurrency, nil)
}
