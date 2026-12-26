package main

import (
	"errors"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/tokenrefresh"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

func provideAuthorizationGuard(
	store authguard.Store, authorizer authguard.Authorizer,
	accounts *appadmin.AuthorizationGuardAccounts, secrets ports.SecretEncryptor, cfg *config.Config,
) *authguard.Service {
	return authguard.NewService(store, authorizer, accounts, secrets, cfg != nil && cfg.Totp.EncryptionKeyConfigured)
}

func provideAuthorizationGuardDuplicateWriter(accounts ports.AccountRepository) (ports.AccountDuplicateRepository, error) {
	writer, ok := accounts.(ports.AccountDuplicateRepository)
	if !ok {
		return nil, errors.New("authorization guard requires account duplicate repository")
	}
	return writer, nil
}

// The hook is installed only after the ordinary graph exists. Adding the guard
// to token/quota/gateway constructors would create a dependency cycle.
type authorizationGuardRuntime struct{ service *authguard.Service }

func provideAuthorizationGuardRuntime(
	guard *authguard.Service,
	rateLimit *scheduler.RateLimitService,
	refresh *tokenrefresh.TokenRefreshService,
	token *openaiupstream.OpenAITokenProvider,
	quota *openaiupstream.OpenAIQuotaService,
	cfg *config.Config,
) *authorizationGuardRuntime {
	guard.SetSIWCSessionOwner(token)
	rateLimit.SetOpenAIAuthorizationFailureSink(guard)
	refresh.SetOpenAIAuthorizationFailureSink(guard)
	token.SetOpenAIAuthorizationFailureSink(guard)
	quota.SetOpenAIAuthorizationFailureSink(guard)
	guard.Start(cfg == nil || cfg.Deployment.WorkerEnabledResolved())
	return &authorizationGuardRuntime{service: guard}
}

func (r *authorizationGuardRuntime) Stop() {
	if r != nil && r.service != nil {
		r.service.Stop()
	}
}
