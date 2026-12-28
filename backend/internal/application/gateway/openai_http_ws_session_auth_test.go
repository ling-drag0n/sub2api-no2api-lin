package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type httpWSSessionAuthProvider struct {
	GatewayOpenAITokenProvider
	token        string
	refreshToken string
	lookupCalls  int
	refreshCalls int
}

func (p *httpWSSessionAuthProvider) GetAccessToken(context.Context, *domain.Account) (string, error) {
	p.lookupCalls++
	return p.token, nil
}

func (p *httpWSSessionAuthProvider) RefreshAfterUnauthorized(context.Context, *domain.Account) error {
	p.refreshCalls++
	p.token = p.refreshToken
	return nil
}

func httpWSSessionAuthAccount() *domain.Account {
	return &domain.Account{
		ID:       901,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":  "old-token",
			"refresh_token": "refresh-token",
		},
	}
}

func TestReadOpenAIHTTPWSSessionRotatedTokenUsesPersistentAccountFirst(t *testing.T) {
	account := httpWSSessionAuthAccount()
	persisted := *account
	persisted.Credentials = map[string]any{
		"access_token":  "persisted-rotated-token",
		"refresh_token": "refresh-token",
	}
	provider := &httpWSSessionAuthProvider{token: "provider-token"}
	svc := &OpenAIGatewayService{
		accountRepo:         stubOpenAIAccountRepo{accounts: []domain.Account{persisted}},
		openAITokenProvider: provider,
	}

	token, err := svc.readOpenAIHTTPWSSessionRotatedToken(context.Background(), account, "old-token")

	require.NoError(t, err)
	require.Equal(t, "persisted-rotated-token", token)
	require.Zero(t, provider.lookupCalls, "持久化轮换可用时不应再读 provider")
}

func TestReadOpenAIHTTPWSSessionRotatedTokenFallsBackToProvider(t *testing.T) {
	provider := &httpWSSessionAuthProvider{token: "provider-rotated-token"}
	svc := &OpenAIGatewayService{openAITokenProvider: provider}

	token, err := svc.readOpenAIHTTPWSSessionRotatedToken(context.Background(), httpWSSessionAuthAccount(), "old-token")

	require.NoError(t, err)
	require.Equal(t, "provider-rotated-token", token)
	require.Equal(t, 1, provider.lookupCalls)
}

func TestReadOpenAIHTTPWSSessionRotatedTokenRejectsPrincipalChange(t *testing.T) {
	account := httpWSSessionAuthAccount()
	account.Credentials["chatgpt_account_id"] = "workspace-a"
	persisted := *account
	persisted.Credentials = map[string]any{
		"access_token":       "persisted-rotated-token",
		"refresh_token":      "refresh-token",
		"chatgpt_account_id": "workspace-b",
	}
	provider := &httpWSSessionAuthProvider{token: "provider-token"}
	svc := &OpenAIGatewayService{
		accountRepo:         stubOpenAIAccountRepo{accounts: []domain.Account{persisted}},
		openAITokenProvider: provider,
	}

	token, err := svc.readOpenAIHTTPWSSessionRotatedToken(context.Background(), account, "old-token")

	require.Error(t, err)
	require.Empty(t, token)
	require.Zero(t, provider.lookupCalls, "principal 不一致时不能退回 provider")
}

func TestReadOpenAIHTTPWSSessionRotatedTokenReturnsEmptyForUnchangedToken(t *testing.T) {
	provider := &httpWSSessionAuthProvider{token: "old-token"}
	svc := &OpenAIGatewayService{openAITokenProvider: provider}

	token, err := svc.readOpenAIHTTPWSSessionRotatedToken(context.Background(), httpWSSessionAuthAccount(), "old-token")

	require.NoError(t, err)
	require.Empty(t, token)
}

func TestNewOpenAIWSDialUsageLimitFailoverPersistsStructuredUsageLimit(t *testing.T) {
	resetAt := time.Now().Add(90 * time.Minute).Unix()
	body := []byte(fmt.Sprintf(`{"error":{"code":"rate_limit_exceeded","type":"usage_limit_reached","resets_at":%d}}`, resetAt))
	account := &domain.Account{
		ID:          902,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Status:      domain.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{"api_key": "fixture-key"},
	}
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []domain.Account{*account}}}
	svc := &OpenAIGatewayService{
		accountRepo: repo,
		rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](
			appscheduler.NewRateLimitService(repo, nil, nil, nil, nil),
		),
	}
	wsErr := &openaiws.OpenAIWSDialError{
		StatusCode:      http.StatusTooManyRequests,
		ResponseHeaders: http.Header{"Retry-After": []string{"7"}},
		ResponseBody:    body,
	}

	failover := svc.newOpenAIWSDialUsageLimitFailover(context.Background(), account, "", wsErr)

	require.NotNil(t, failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Equal(t, domain.GatewayFailureScopeAccount, failover.Scope)
	require.Equal(t, domain.NextAccountRetry, failover.NextAccountAction)
	require.False(t, failover.RetryableOnSameAccount)
	require.True(t, failover.StreamUsageLimitReached)
	require.Equal(t, body, failover.ResponseBody)
	require.Equal(t, "7", failover.ResponseHeaders.Get("Retry-After"))
	require.Equal(t, 7*time.Second, failover.UpstreamRetryAfter)
	require.Len(t, repo.rateLimitCalls, 1)
	require.WithinDuration(t, time.Unix(resetAt, 0), repo.rateLimitCalls[0], 2*time.Second)
}

func TestNewOpenAIWSDialUsageLimitFailoverIgnoresMessageOnlySignal(t *testing.T) {
	svc := &OpenAIGatewayService{}
	wsErr := &openaiws.OpenAIWSDialError{
		StatusCode:   http.StatusTooManyRequests,
		ResponseBody: []byte(`{"error":{"message":"usage_limit_reached"}}`),
	}

	require.Nil(t, svc.newOpenAIWSDialUsageLimitFailover(
		context.Background(), httpWSSessionAuthAccount(), "", wsErr,
	))
}

func newHTTPWSSessionAuthSuccessConn() *openAIWSCaptureConn {
	return &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.output_text.delta","response_id":"resp_http_ws_auth","delta":"ok"}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_http_ws_auth","model":"gpt-5.6","usage":{"input_tokens":1,"output_tokens":1}}}`),
	}}
}

func prepareHTTPWSSessionAuthForwardFixture(
	t *testing.T,
	dialer openaiws.OpenAIWSClientDialer,
	provider *httpWSSessionAuthProvider,
) (*OpenAIGatewayService, *domain.Account, *gin.Context, *testutil.HttpUpstreamRecorder) {
	t.Helper()
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeFullSession
	svc.openAITokenProvider = provider
	return svc, account, c, httpUpstream
}

func TestHTTPWSSessionForward401UsesPersistedRotatedTokenWithoutRefresh(t *testing.T) {
	conn := newHTTPWSSessionAuthSuccessConn()
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{
		{status: http.StatusUnauthorized, err: errors.New("expired token")},
		{conn: conn, status: http.StatusSwitchingProtocols},
	}}
	provider := &httpWSSessionAuthProvider{token: "old-token", refreshToken: "refreshed-token"}
	svc, account, c, httpUpstream := prepareHTTPWSSessionAuthForwardFixture(t, dialer, provider)
	account.Credentials["access_token"] = "old-token"
	persisted := *account
	persisted.Credentials = map[string]any{
		"access_token":       "persisted-rotated-token",
		"refresh_token":      "fixture-refresh-token",
		"chatgpt_account_id": "fixture-account",
	}
	svc.accountRepo = stubOpenAIAccountRepo{accounts: []domain.Account{persisted}}

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Zero(t, provider.refreshCalls)
	require.Equal(t, 2, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Equal(t, "response.create", conn.writes[0]["type"])
	require.Empty(t, httpUpstream.Requests)
}

func TestHTTPWSSessionForward401RefreshesOnceWhenTokenDidNotRotate(t *testing.T) {
	conn := newHTTPWSSessionAuthSuccessConn()
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{
		{status: http.StatusUnauthorized, err: errors.New("expired token")},
		{conn: conn, status: http.StatusSwitchingProtocols},
	}}
	provider := &httpWSSessionAuthProvider{token: "old-token", refreshToken: "refreshed-token"}
	svc, account, c, httpUpstream := prepareHTTPWSSessionAuthForwardFixture(t, dialer, provider)
	account.Credentials["access_token"] = "old-token"
	persisted := *account
	persisted.Credentials = map[string]any{
		"access_token":       "old-token",
		"refresh_token":      "fixture-refresh-token",
		"chatgpt_account_id": "fixture-account",
	}
	svc.accountRepo = stubOpenAIAccountRepo{accounts: []domain.Account{persisted}}

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, provider.refreshCalls)
	require.Equal(t, 2, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Equal(t, "response.create", conn.writes[0]["type"])
	require.Empty(t, httpUpstream.Requests)
}

func TestHTTPWSSessionForwardStructuredUsageLimitReturnsAccountFailover(t *testing.T) {
	resetAt := time.Now().Add(90 * time.Minute).Unix()
	body := []byte(fmt.Sprintf(`{"error":{"code":"rate_limit_exceeded","type":"usage_limit_reached","resets_at":%d}}`, resetAt))
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{
		status:  http.StatusTooManyRequests,
		headers: http.Header{"X-Codex-Primary-Used-Percent": {"100"}, "Retry-After": {"120"}},
		body:    body,
		err:     errors.New("usage limit reached"),
	}}}
	provider := &httpWSSessionAuthProvider{token: "fixture-token"}
	svc, account, c, httpUpstream := prepareHTTPWSSessionAuthForwardFixture(t, dialer, provider)

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))

	require.Error(t, err)
	require.Nil(t, result)
	var failover *domain.UpstreamFailoverError
	require.True(t, errors.As(err, &failover))
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Equal(t, "100", failover.ResponseHeaders.Get("X-Codex-Primary-Used-Percent"))
	require.Equal(t, "120", failover.ResponseHeaders.Get("Retry-After"))
	require.Equal(t, domain.GatewayFailureScopeAccount, failover.Scope)
	require.Equal(t, domain.NextAccountRetry, failover.NextAccountAction)
	require.False(t, failover.RetryableOnSameAccount)
	require.True(t, failover.StreamUsageLimitReached)
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
}

func TestHTTPWSSessionForwardOrdinary429DoesNotMarkUsageLimit(t *testing.T) {
	body := []byte(`{"error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"limited"}}`)
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{
		status: http.StatusTooManyRequests,
		body:   body,
		err:    errors.New("ordinary rate limit"),
	}}}
	provider := &httpWSSessionAuthProvider{token: "fixture-token"}
	svc, account, c, httpUpstream := prepareHTTPWSSessionAuthForwardFixture(t, dialer, provider)

	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))

	require.Error(t, err)
	var failover *domain.UpstreamFailoverError
	if errors.As(err, &failover) {
		require.False(t, failover.StreamUsageLimitReached)
	}
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
}
