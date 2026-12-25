//go:build unit

package crssync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type crsProxyIntentAccountRepo struct {
	*crsLongContextAccountRepo
	liveProxyID     *int64
	genericUpdates  int
	explicitUpdates []domain.AccountBillingSettingsUpdate
}

func (r *crsProxyIntentAccountRepo) GetByCRSAccountID(_ context.Context, crsID string) (*domain.Account, error) {
	stored := r.accounts[crsID]
	if stored == nil {
		return nil, nil
	}

	// 返回均分前读到的旧对象；随后模拟均分事务已将数据库改到 P2。
	stale := *stored
	oldProxyID := int64(11)
	stale.ProxyID = &oldProxyID
	live := stale
	live.ProxyID = cloneCRSProxyID(r.liveProxyID)
	r.accounts[crsID] = &live
	return &stale, nil
}

func (r *crsProxyIntentAccountRepo) Update(_ context.Context, account *domain.Account) error {
	r.genericUpdates++
	crsID, _ := account.Extra["crs_account_id"].(string)
	r.accounts[crsID] = account
	return nil
}

func (r *crsProxyIntentAccountRepo) UpdateWithAccountBillingSettings(
	_ context.Context,
	account *domain.Account,
	settings domain.AccountBillingSettingsUpdate,
) error {
	r.explicitUpdates = append(r.explicitUpdates, settings)
	crsID, _ := account.Extra["crs_account_id"].(string)
	saved := *account
	if settings.ProxyID == nil {
		// nil 的语义是保留锁定行中的 P2，而不是写回 stale.ProxyID=P1。
		saved.ProxyID = cloneCRSProxyID(r.liveProxyID)
	} else if *settings.ProxyID == 0 {
		saved.ProxyID = nil
	} else {
		saved.ProxyID = cloneCRSProxyID(settings.ProxyID)
	}
	r.accounts[crsID] = &saved
	return nil
}

func cloneCRSProxyID(id *int64) *int64 {
	if id == nil {
		return nil
	}
	value := *id
	return &value
}

func runCRSAccountSync(t *testing.T, repo ports.AccountRepository, collection string, credentials map[string]any, queue appaccounts.QualityProbeQueue) *SyncFromCRSResult {
	t.Helper()
	account := map[string]any{
		"kind":        "fixture",
		"id":          "crs-proxy-intent",
		"name":        "CRS proxy intent",
		"isActive":    true,
		"schedulable": true,
		"credentials": credentials,
	}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/web/auth/login" {
			_, _ = response.Write([]byte(`{"success":true,"token":"admin-token"}`))
			return
		}
		assert.Equal(t, "/admin/sync/export-accounts", request.URL.Path)
		assert.NoError(t, json.NewEncoder(response).Encode(map[string]any{
			"success": true,
			"data":    map[string]any{collection: []any{account}},
		}))
	}))
	t.Cleanup(server.Close)

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	service := ProvideCRSSyncService(repo, nil, nil, nil, nil, cfg, nil, queue, nil)
	result, err := service.SyncFromCRS(context.Background(), SyncFromCRSInput{
		BaseURL:  server.URL,
		Username: "admin",
		Password: "password",
		// 未选同步代理：proxyID 必须以 nil 传入更新意图。
		SyncProxies: false,
	})
	require.NoError(t, err)
	return result
}

func TestCRSSyncPreservesConcurrentProxyAcrossAllUpdateBranches(t *testing.T) {
	tests := []struct {
		name        string
		collection  string
		platform    string
		accountType string
		credentials map[string]any
	}{
		{name: "claude oauth", collection: "claudeAccounts", platform: domain.PlatformAnthropic, accountType: domain.AccountTypeOAuth, credentials: map[string]any{"access_token": "claude-token"}},
		{name: "claude api key", collection: "claudeConsoleAccounts", platform: domain.PlatformAnthropic, accountType: domain.AccountTypeAPIKey, credentials: map[string]any{"api_key": "sk-claude"}},
		{name: "openai oauth", collection: "openaiOAuthAccounts", platform: domain.PlatformOpenAI, accountType: domain.AccountTypeOAuth, credentials: map[string]any{"access_token": "openai-token"}},
		{name: "openai api key", collection: "openaiResponsesAccounts", platform: domain.PlatformOpenAI, accountType: domain.AccountTypeAPIKey, credentials: map[string]any{"api_key": "sk-openai"}},
		{name: "gemini oauth", collection: "geminiOAuthAccounts", platform: domain.PlatformGemini, accountType: domain.AccountTypeOAuth, credentials: map[string]any{"refresh_token": "gemini-refresh"}},
		{name: "gemini api key", collection: "geminiApiKeyAccounts", platform: domain.PlatformGemini, accountType: domain.AccountTypeAPIKey, credentials: map[string]any{"api_key": "gemini-key"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldProxyID, liveProxyID := int64(11), int64(22)
			existing := &domain.Account{
				ID:          41,
				Platform:    tt.platform,
				Type:        tt.accountType,
				ProxyID:     &oldProxyID,
				Credentials: map[string]any{"existing": "credential"},
				Extra:       map[string]any{"crs_account_id": "crs-proxy-intent"},
			}
			repo := &crsProxyIntentAccountRepo{
				crsLongContextAccountRepo: newCRSLongContextAccountRepo(existing),
				liveProxyID:               &liveProxyID,
			}

			result := runCRSAccountSync(t, repo, tt.collection, tt.credentials, nil)

			require.Len(t, result.Items, 1)
			require.Equal(t, "updated", result.Items[0].Action)
			require.Zero(t, repo.genericUpdates, "CRS must not use stale whole-entity Update")
			require.Len(t, repo.explicitUpdates, 1)
			require.Nil(t, repo.explicitUpdates[0].ProxyID, "omitted CRS proxy must pass nil intent")
			require.NotNil(t, repo.accounts["crs-proxy-intent"].ProxyID)
			require.Equal(t, liveProxyID, *repo.accounts["crs-proxy-intent"].ProxyID)
		})
	}
}
