package crssync

import (
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

func ProvideCRSSyncService(
	accountRepo ports.AccountRepository,
	proxyRepo ports.ProxyRepository,
	oauthService CRSClaudeOAuth,
	openaiOAuthService CRSOpenAIOAuth,
	geminiOAuthService CRSGeminiOAuth,
	cfg *config.Config,
	settingService CRSProxySettings,
	qualityQueue appaccounts.QualityProbeQueue,
	quotaRefreshScheduler openaiupstream.QuotaRefreshScheduler,
) *CRSSyncService {
	svc := NewCRSSyncService(accountRepo, proxyRepo, oauthService, openaiOAuthService, geminiOAuthService, cfg)
	svc.SetSettingService(settingService)
	svc.qualityQueue = qualityQueue
	svc.quotaRefreshScheduler = quotaRefreshScheduler
	return svc
}
