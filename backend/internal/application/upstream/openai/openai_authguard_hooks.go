package openai

import (
	"context"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

func (s *OpenAIQuotaService) SetOpenAIAuthorizationFailureSink(sink ports.OpenAIAuthorizationFailureSink) {
	if s != nil {
		s.authFailureMu.Lock()
		s.authFailureSink = sink
		s.authFailureMu.Unlock()
	}
}

func (s *OpenAIQuotaService) handoffOpenAIAuthorizationFailure(
	ctx context.Context,
	account *domain.Account,
	reason string,
) (bool, error) {
	if s == nil || account == nil || !account.IsOpenAIOAuth() ||
		account.IsCredentialShadow() || account.IsOpenAIPersonalAccessToken() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAISIWC() {
		return false, nil
	}
	s.authFailureMu.RLock()
	sink := s.authFailureSink
	s.authFailureMu.RUnlock()
	if sink == nil {
		return false, nil
	}
	return sink.HandleAuthorizationFailure(ctx, account, reason)
}

func (p *OpenAITokenProvider) SetOpenAIAuthorizationFailureSink(sink ports.OpenAIAuthorizationFailureSink) {
	if p != nil {
		p.authFailureMu.Lock()
		p.authFailureSink = sink
		p.authFailureMu.Unlock()
	}
}

func (p *OpenAITokenProvider) handoffOpenAIAuthorizationFailure(
	ctx context.Context,
	account *domain.Account,
	reason string,
) (bool, error) {
	if p == nil || account == nil || !account.IsOpenAIOAuth() ||
		account.IsCredentialShadow() || account.IsOpenAIPersonalAccessToken() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAISIWC() {
		return false, nil
	}
	p.authFailureMu.RLock()
	sink := p.authFailureSink
	p.authFailureMu.RUnlock()
	if sink == nil {
		return false, nil
	}
	return sink.HandleAuthorizationFailure(ctx, account, reason)
}
