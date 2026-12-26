//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestRefreshQuotaSIWCEndToEndPersistsWorkspaceAndSnapshots(t *testing.T) {
	account := &domain.Account{
		ID:       771,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":    domain.OpenAIAuthModeSIWC,
			"access_token": "opaque-siwc-access",
		},
	}
	repo := &handlerSIWCQuotaRepo{account: account}
	tokens := &handlerSIWCQuotaTokenCache{token: "opaque-siwc-access"}
	var seen int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer opaque-siwc-access", r.Header.Get("Authorization"))
		seen++
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			require.Equal(t, "acct-handler-siwc", r.Header.Get("ChatGPT-Account-Id"))
			_, _ = w.Write([]byte(`{"plan_type":"plus","rate_limits_by_limit_id":{"codex":{"limit_id":"codex","primary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":1799990000},"secondary":{"usedPercent":34,"windowDurationMins":10080,"resetsAt":1800990000}}}}`))
		case "/backend-api/accounts/check/v4-2023-04-27":
			_, _ = w.Write([]byte(`{"accounts":{"acct-handler-siwc":{"account":{"account_id":"acct-handler-siwc","plan_type":"plus","is_default":true}}}}`))
		case "/backend-api/wham/rate-limit-reset-credits":
			_, _ = w.Write([]byte(`{"available_count":1,"credits":[{"reset_type":"codex_rate_limits","status":"available","expires_at":"2099-01-01T00:00:00Z"}]}`))
		case "/backend-api/wham/profiles/me":
			_, _ = w.Write([]byte(`{"summary":{"lifetime_tokens":100}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	quota := openaiupstream.NewOpenAIQuotaService(repo, nil,
		openaiupstream.NewOpenAITokenProvider(repo, tokens, nil),
		handlerSIWCQuotaRedirectingFactory(server),
	)
	handler := &OpenAIOAuthHandler{quotaService: quota}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/v1/admin/openai/accounts/:id/quota/refresh", handler.RefreshQuota)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/openai/accounts/771/quota/refresh", nil)
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var envelope struct {
		Data struct {
			RateLimitsByLimitID        map[string]any `json:"rate_limits_by_limit_id"`
			RateLimitResetCredits      map[string]any `json:"rate_limit_reset_credits"`
			CachePersisted             bool           `json:"cache_persisted"`
			RateLimitSnapshotPersisted bool           `json:"rate_limit_snapshot_persisted"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
	require.Contains(t, envelope.Data.RateLimitsByLimitID, "codex")
	require.Equal(t, float64(1), envelope.Data.RateLimitResetCredits["available_count"])
	require.True(t, envelope.Data.CachePersisted)
	require.True(t, envelope.Data.RateLimitSnapshotPersisted)
	require.GreaterOrEqual(t, seen, 3)
	require.Equal(t, "acct-handler-siwc", account.GetChatGPTAccountID())
}

type handlerSIWCQuotaTokenCache struct{ token string }

func (c *handlerSIWCQuotaTokenCache) GetAccessToken(context.Context, string) (string, error) {
	return c.token, nil
}
func (c *handlerSIWCQuotaTokenCache) SetAccessToken(context.Context, string, string, time.Duration) error {
	return nil
}
func (c *handlerSIWCQuotaTokenCache) DeleteAccessToken(context.Context, string) error { return nil }
func (c *handlerSIWCQuotaTokenCache) AcquireRefreshLock(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}
func (c *handlerSIWCQuotaTokenCache) ReleaseRefreshLock(context.Context, string) error { return nil }

type handlerSIWCQuotaRepo struct {
	ports.AccountRepository
	account *domain.Account
	updates map[string]any
}

func (r *handlerSIWCQuotaRepo) GetByID(context.Context, int64) (*domain.Account, error) {
	return r.account, nil
}
func (r *handlerSIWCQuotaRepo) UpdateCredentials(_ context.Context, _ int64, credentials map[string]any) error {
	r.account.Credentials = credentials
	return nil
}
func (r *handlerSIWCQuotaRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	if r.updates == nil {
		r.updates = make(map[string]any)
	}
	for key, value := range updates {
		r.updates[key] = value
	}
	return nil
}
func (r *handlerSIWCQuotaRepo) SaveOpenAIUsageSnapshot(_ context.Context, _ gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	return true, r.UpdateExtra(context.Background(), r.account.ID, updates)
}

func handlerSIWCQuotaRedirectingFactory(server *httptest.Server) gatewayprotocol.PrivacyClientFactory {
	target, _ := url.Parse(server.URL)
	return func(context.Context, string) (*req.Client, error) {
		return req.C().WrapRoundTripFunc(func(next req.RoundTripper) req.RoundTripFunc {
			return func(r *req.Request) (*req.Response, error) {
				r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
				return next.RoundTrip(r)
			}
		}), nil
	}
}
