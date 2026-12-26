package openai

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// parseSIWCCallback accepts a full loopback callback or explicit code/state/
// client_id API fields. The callback may provide only grant values; redirect,
// device identity, PKCE, flow and token endpoint stay owned by the session.
func ParseSIWCCallback(input *OpenAIExchangeCodeInput, session *openai.OAuthSession) (string, string, error) {
	code, state, clientID := strings.TrimSpace(input.Code), strings.TrimSpace(input.State), strings.TrimSpace(input.ClientID)
	if input.RedirectURI != "" && input.RedirectURI != session.RedirectURI {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC redirect_uri does not match the authorization session")
	}
	if strings.Contains(code, "://") {
		callback, err := url.Parse(code)
		expected, expectedErr := url.Parse(session.RedirectURI)
		if err != nil || expectedErr != nil || callback.User != nil || callback.Fragment != "" || callback.Opaque != "" ||
			callback.Scheme != expected.Scheme || !strings.EqualFold(callback.Host, expected.Host) || callback.Path != expected.Path {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC callback URL does not match the authorization session")
		}
		values, err := url.ParseQuery(callback.RawQuery)
		if err != nil {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "invalid SIWC callback query")
		}
		for _, key := range []string{"code", "state", "client_id", "error"} {
			if len(values[key]) > 1 {
				return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "duplicate SIWC callback parameter")
			}
		}
		if values.Get("error") != "" {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_ACCESS_DENIED", "SIWC authorization was not completed")
		}
		callbackState, callbackClientID := strings.TrimSpace(values.Get("state")), strings.TrimSpace(values.Get("client_id"))
		if (state != "" && state != callbackState) || (clientID != "" && clientID != callbackClientID) {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC callback fields disagree")
		}
		code, state, clientID = strings.TrimSpace(values.Get("code")), callbackState, callbackClientID
	}
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(session.State)) != 1 {
		return "", "", infraerrors.BadRequest("OPENAI_OAUTH_INVALID_STATE", "invalid oauth state")
	}
	if code == "" {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CODE_REQUIRED", "SIWC authorization code is required")
	}
	if clientID == "" || clientID == openai.SIWCDynamicClientID {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CLIENT_ID_REQUIRED", "paste the complete SIWC callback URL including client_id")
	}
	return code, clientID, nil
}

func (s *OpenAIOAuthService) exchangeSIWCCode(ctx context.Context, input *OpenAIExchangeCodeInput, session *openai.OAuthSession) (*domain.OpenAITokenInfo, error) {
	code, clientID, err := ParseSIWCCallback(input, session)
	if err != nil {
		return nil, err
	}
	client, ok := s.oauthClient.(ports.OpenAISIWCOAuthClient)
	if !ok {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_UNAVAILABLE", "SIWC OAuth is unavailable")
	}
	proxyURL := session.ProxyURL
	if input.ProxyID != nil {
		proxy, err := s.proxyRepo.GetByID(ctx, *input.ProxyID)
		if err != nil {
			return nil, infraerrors.BadRequest("OPENAI_OAUTH_PROXY_NOT_FOUND", "proxy not found")
		}
		if proxy != nil {
			proxyURL = proxy.URL()
		}
	}
	token, err := client.ExchangeSIWCCode(ctx, code, session.CodeVerifier, session.RedirectURI, proxyURL, clientID)
	if err != nil {
		return nil, err
	}
	if err := openai.ValidateSIWCTokenResponse(token, true); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_GRANT_INVALID", err.Error())
	}
	claims, err := openai.ParseIDToken(token.IDToken)
	if err != nil || session.Nonce == "" || subtle.ConstantTimeCompare([]byte(claimsNonce(claims)), []byte(session.Nonce)) != 1 {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_NONCE_INVALID", "SIWC ID token does not match the authorization nonce")
	}
	// The code exchange has already succeeded and the grant is validated. Do
	// not turn a cleanup outage into a failed authorization: consume the
	// short-lived session independently and keep the successful grant.
	s.consumeSIWCSession(input.SessionID)
	tokenInfo := siwcTokenInfo(token, clientID, session.DeviceID)
	s.enrichTokenInfo(ctx, tokenInfo, proxyURL)
	return tokenInfo, nil
}

func (s *OpenAIOAuthService) consumeSIWCSession(sessionID string) {
	if s == nil || s.sessionStore == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.sessionStore.DeleteContext(cleanupCtx, sessionID); err != nil {
		slog.Warn("failed to consume SIWC authorization session", "error", err)
	}
}

func claimsNonce(claims *openai.IDTokenClaims) string {
	if claims == nil {
		return ""
	}
	return claims.Nonce
}

func (s *OpenAIOAuthService) refreshSIWCAccountToken(ctx context.Context, account *domain.Account, proxyURL string) (*domain.OpenAITokenInfo, error) {
	clientID, refreshToken := strings.TrimSpace(account.GetCredential("client_id")), strings.TrimSpace(account.GetCredential("refresh_token"))
	if clientID == "" || clientID == openai.SIWCDynamicClientID || refreshToken == "" {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_CREDENTIALS_MISSING", "SIWC requires its issued client_id and refresh_token; reconnect ChatGPT")
	}
	client, ok := s.oauthClient.(ports.OpenAISIWCOAuthClient)
	if !ok {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_UNAVAILABLE", "SIWC OAuth is unavailable")
	}
	token, err := client.RefreshSIWCToken(ctx, refreshToken, proxyURL, clientID)
	if err != nil {
		return nil, err
	}
	priorScope := strings.TrimSpace(account.GetCredential("scope"))
	if err := openai.ValidateSIWCTokenResponseWithPriorScope(token, false, priorScope); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_GRANT_INVALID", err.Error())
	}
	if strings.TrimSpace(token.Scope) == "" {
		token.Scope = priorScope
	}
	tokenInfo := siwcTokenInfo(token, clientID, account.GetCredential("device_id"))
	// SIWC refresh responses commonly omit id_token and do not repeat the
	// account principal. Keep the principal bound to the account while rotating
	// access/refresh tokens; a newly returned trusted claim still wins.
	if strings.TrimSpace(tokenInfo.ChatGPTAccountID) == "" {
		tokenInfo.ChatGPTAccountID = strings.TrimSpace(account.GetChatGPTAccountID())
	}
	// Only the legacy rows that lack a persisted principal need the account
	// lookup. Avoid adding a network round-trip to normal SIWC refreshes.
	if strings.TrimSpace(tokenInfo.ChatGPTAccountID) == "" {
		s.enrichTokenInfo(ctx, tokenInfo, proxyURL)
	}
	if strings.TrimSpace(tokenInfo.ChatGPTUserID) == "" {
		tokenInfo.ChatGPTUserID = strings.TrimSpace(account.GetChatGPTUserID())
	}
	if strings.TrimSpace(tokenInfo.OrganizationID) == "" {
		tokenInfo.OrganizationID = strings.TrimSpace(account.GetOpenAIOrganizationID())
	}
	return tokenInfo, nil
}

func siwcTokenInfo(token *openai.TokenResponse, clientID, deviceID string) *domain.OpenAITokenInfo {
	info := &domain.OpenAITokenInfo{
		AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, IDToken: token.IDToken,
		ExpiresIn: token.ExpiresIn, ExpiresAt: time.Now().Unix() + token.ExpiresIn,
		ClientID: clientID, AuthMode: domain.OpenAIAuthModeSIWC, Scope: token.Scope, DeviceID: deviceID,
	}
	if claims, err := openai.ParseIDToken(token.IDToken); err == nil {
		user := claims.GetUserInfo()
		info.Email, info.ChatGPTAccountID, info.ChatGPTUserID = user.Email, user.ChatGPTAccountID, user.ChatGPTUserID
		info.OrganizationID, info.PlanType = user.OrganizationID, user.PlanType
	}
	fillMissingOpenAITokenInfoFromAccessToken(info)
	return info
}
