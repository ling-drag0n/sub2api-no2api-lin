package openai

import (
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	tokenrefresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/google/wire"
)

// ProvideOpenAIOAuthService creates OpenAIOAuthService with shared flow state and privacy support.
func ProvideOpenAIOAuthService(
	proxyRepo ports.ProxyRepository,
	oauthClient ports.OpenAIOAuthClient,
	privacyClientFactory gatewayprotocol.PrivacyClientFactory,
	sessionStore *openai.SessionStore,
	cfg *config.Config,
	accounts ports.AccountRepository,
	secrets ports.SecretEncryptor,
	tokenCache ports.GeminiTokenCache,
	settings ports.SettingRepository,
	hostIdentity ports.SIWCHostIdentity,
) (*OpenAIOAuthService, error) {
	registration, err := NewSIWCRegistrationRuntime(settings, secrets, hostIdentity)
	if err != nil {
		return nil, err
	}
	sessionStore.SetPayloadCipher(secrets)
	svc := &OpenAIOAuthService{
		sessionStore:         sessionStore,
		proxyRepo:            proxyRepo,
		oauthClient:          oauthClient,
		cfg:                  cfg,
		siwcIdentityVerifier: openai.NewSIWCIdentityVerifier(),
		siwcRegistration:     registration,
	}
	svc.SetSIWCRefreshStorage(accounts, secrets, tokenCache)
	svc.SetPrivacyClientFactory(privacyClientFactory)
	return svc, nil
}

// ProvideOpenAITokenProvider creates OpenAITokenProvider with OAuthRefreshAPI injection
func ProvideOpenAITokenProvider(
	accountRepo ports.AccountRepository,
	tokenCache ports.GeminiTokenCache,
	openaiOAuthService *OpenAIOAuthService,
	refreshAPI OpenAIRefreshCoordinator,
) *OpenAITokenProvider {
	p := NewOpenAITokenProvider(accountRepo, tokenCache, openaiOAuthService)
	executor := NewOpenAITokenRefresher(openaiOAuthService, accountRepo)
	p.SetRefreshAPI(refreshAPI, executor)
	p.SetRefreshPolicy(tokenrefresh.OpenAIProviderRefreshPolicy())
	return p
}

var ProviderSet = wire.NewSet(ProvideOpenAIOAuthService, ProvideOpenAITokenProvider)
