package scheduler

import (
	"context"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *RateLimitService) handoffOpenAIAuthorizationFailure(
	ctx context.Context,
	account *domain.Account,
	reason string,
) (bool, error) {
	if s == nil || s.authFailureSink == nil || !openAIAuthorizationGuardOwner(account) {
		return false, nil
	}
	return s.authFailureSink.HandleAuthorizationFailure(ctx, account, reason)
}

func openAIAuthorizationGuardOwner(account *domain.Account) bool {
	return account != nil &&
		account.Platform == domain.PlatformOpenAI &&
		account.Type == domain.AccountTypeOAuth &&
		!account.IsCredentialShadow() &&
		!account.IsOpenAIPersonalAccessToken() &&
		!account.IsOpenAIAgentIdentity() &&
		!account.IsOpenAISIWC()
}
