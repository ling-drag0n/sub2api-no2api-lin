package openai

import (
	"context"
	"errors"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// StartSIWC creates the OAuth transaction in no2api's session store. The
// external login service receives only this bounded URL and session handle.
func (p *OpenAITokenProvider) StartSIWC(ctx context.Context, proxyID *int64, account *domain.Account, registrationID string) (*authguard.SIWCSession, error) {
	if p == nil || p.openAIOAuthService == nil {
		return nil, authguard.ErrSIWCSessionRequired
	}
	result, err := p.openAIOAuthService.GenerateSIWCAuthURLWithRegistration(ctx, proxyID, "", account, registrationID)
	if err != nil {
		return nil, err
	}
	if result == nil || strings.TrimSpace(result.SessionID) == "" || strings.TrimSpace(result.AuthURL) == "" {
		return nil, errors.New("SIWC authorization session was not created")
	}
	session := &authguard.SIWCSession{
		SessionID:        result.SessionID,
		AuthorizationURL: result.AuthURL,
		RedirectURI:      sharedopenai.SIWCRedirectURI,
	}
	if err := authguard.ValidateSIWCSession(session); err != nil {
		return nil, err
	}
	return session, nil
}

// ExchangeSIWC consumes the no2api-owned OAuth session exactly once and
// returns the verified credential document to authguard. The callback is the
// only value accepted from the external login service.
func (p *OpenAITokenProvider) ExchangeSIWC(ctx context.Context, sessionID, callbackURL string, proxyID *int64) (map[string]any, error) {
	if p == nil || p.openAIOAuthService == nil {
		return nil, authguard.ErrSIWCSessionRequired
	}
	info, err := p.openAIOAuthService.ExchangeCode(ctx, &OpenAIExchangeCodeInput{
		SessionID: sessionID,
		Code:      callbackURL,
		ProxyID:   proxyID,
	})
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, errors.New("SIWC token exchange returned no credentials")
	}
	if info.AuthMode != domain.OpenAIAuthModeSIWC {
		return nil, authguard.ErrInvalidSIWCSession
	}
	return p.openAIOAuthService.BuildAccountCredentials(info), nil
}

var _ authguard.SIWCSessionOwner = (*OpenAITokenProvider)(nil)
