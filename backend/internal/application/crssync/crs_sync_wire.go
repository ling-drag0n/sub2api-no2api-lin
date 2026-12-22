package crssync

import (
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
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
) *CRSSyncService {
	svc := NewCRSSyncService(accountRepo, proxyRepo, oauthService, openaiOAuthService, geminiOAuthService, cfg)
	svc.SetSettingService(settingService)
	svc.qualityQueue = qualityQueue
	return svc
}
