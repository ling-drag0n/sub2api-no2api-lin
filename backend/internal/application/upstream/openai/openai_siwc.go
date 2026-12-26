package openai

import (
	"context"
	"crypto/subtle"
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
	if input == nil || session == nil || session.State == "" || len(input.Code) > 32*1024 {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "invalid SIWC authorization session or callback")
	}
	if err := openai.ValidateSIWCRedirectURI(session.RedirectURI); err != nil {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "invalid SIWC session redirect_uri")
	}
	code, state, clientID := strings.TrimSpace(input.Code), strings.TrimSpace(input.State), strings.TrimSpace(input.ClientID)
	denied := false
	if input.RedirectURI != "" && input.RedirectURI != session.RedirectURI {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC redirect_uri does not match the authorization session")
	}
	if strings.Contains(code, "://") {
		callback, err := url.Parse(code)
		expected, expectedErr := url.Parse(session.RedirectURI)
		if err != nil || expectedErr != nil || callback.User != nil || callback.Fragment != "" || callback.Opaque != "" || callback.RawPath != "" ||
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
		callbackError := strings.TrimSpace(values.Get("error"))
		_, errorPresent := values["error"]
		if errorPresent && callbackError == "" {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC callback error is empty")
		}
		denied = callbackError == "access_denied"
		if callbackError != "" && !denied {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_ERROR", "SIWC authorization returned an error")
		}
		callbackState, callbackClientID := strings.TrimSpace(values.Get("state")), strings.TrimSpace(values.Get("client_id"))
		if (state != "" && state != callbackState) || (clientID != "" && callbackClientID != "" && clientID != callbackClientID) {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC callback fields disagree")
		}
		code, state = strings.TrimSpace(values.Get("code")), callbackState
		if callbackClientID != "" {
			clientID = callbackClientID
		}
	}
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(session.State)) != 1 {
		return "", "", infraerrors.BadRequest("OPENAI_OAUTH_INVALID_STATE", "invalid oauth state")
	}
	if denied {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_ACCESS_DENIED", "SIWC authorization was not completed")
	}
	if code == "" {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CODE_REQUIRED", "SIWC authorization code is required")
	}
	// Returning callbacks may omit client_id; only the server-owned registration
	// supplies that fallback. A callback must never replace the selected client.
	if session.ClientID != "" && session.ClientID != openai.SIWCDynamicClientID {
		if clientID != "" && clientID != session.ClientID {
			return "", "", infraerrors.BadRequest("OPENAI_SIWC_CLIENT_MISMATCH", "SIWC client does not match the authorization session")
		}
		clientID = session.ClientID
	}
	if !openai.IsSIWCIssuedClientID(clientID) {
		return "", "", infraerrors.BadRequest("OPENAI_SIWC_CLIENT_ID_REQUIRED", "paste the complete SIWC callback URL including client_id")
	}
	return code, clientID, nil
}

func (s *OpenAIOAuthService) exchangeSIWCCode(ctx context.Context, input *OpenAIExchangeCodeInput, session *openai.OAuthSession) (*domain.OpenAITokenInfo, error) {
	code, clientID, err := ParseSIWCCallback(input, session)
	if err != nil {
		return nil, err
	}
	if session.Nonce == "" || session.CodeVerifier == "" {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_SESSION_INVALID", "SIWC authorization session is incomplete")
	}
	if s.siwcIdentityVerifier == nil {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_IDENTITY_UNAVAILABLE", "SIWC identity verification is unavailable")
	}
	client, ok := s.oauthClient.(ports.OpenAISIWCOAuthClient)
	if !ok {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_UNAVAILABLE", "SIWC OAuth is unavailable")
	}
	proxyURL := session.ProxyURL
	if input.ProxyID != nil {
		if s.proxyRepo == nil {
			return nil, infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC proxy does not match the authorization session")
		}
		proxy, err := s.proxyRepo.GetByID(ctx, *input.ProxyID)
		if err != nil {
			return nil, infraerrors.BadRequest("OPENAI_OAUTH_PROXY_NOT_FOUND", "proxy not found")
		}
		if proxy == nil || proxy.URL() != session.ProxyURL {
			return nil, infraerrors.BadRequest("OPENAI_SIWC_CALLBACK_INVALID", "SIWC proxy does not match the authorization session")
		}
	}
	// Preserve the issued registration before consuming the one-shot code. A
	// failed exchange can then start a fresh PKCE transaction with this client.
	if s.siwcRegistration != nil {
		var accountID *int64
		if session.AccountID > 0 {
			id := session.AccountID
			accountID = &id
		}
		if _, err := s.siwcRegistration.SaveIssued(ctx, session.RegistrationID, session.HostID, clientID, accountID, session.ExpectedSubject); err != nil {
			return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_REGISTRATION_UNAVAILABLE", "SIWC issued registration could not be saved")
		}
	}
	// Claim before network I/O, not after token validation. Even a timeout may
	// mean the one-time code was consumed upstream, so this session is not replayed.
	consumed, ok, err := s.sessionStore.TakeContext(ctx, input.SessionID)
	if err != nil {
		return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_OAUTH_SESSION_STORE_FAILED", "failed to consume SIWC authorization session")
	}
	if !ok || consumed == nil || *consumed != *session {
		return nil, infraerrors.BadRequest("OPENAI_OAUTH_SESSION_NOT_FOUND", "session not found or expired")
	}
	token, err := client.ExchangeSIWCCode(ctx, code, session.CodeVerifier, session.RedirectURI, proxyURL, clientID)
	if err != nil {
		return nil, err
	}
	if err := openai.ValidateSIWCTokenResponse(token, true); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_GRANT_INVALID", err.Error())
	}
	identity, err := s.siwcIdentityVerifier.Verify(ctx, token.IDToken, clientID, session.Nonce, session.ExpectedSubject)
	if err != nil || identity == nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_IDENTITY_INVALID", "SIWC identity could not be verified; start a fresh authorization")
	}
	info := siwcTokenInfo(token, clientID, session.DeviceID, session.HostID)
	info.Email, info.SIWCSubject = identity.Email, identity.Subject
	info.SIWCRegistrationID = session.RegistrationID
	if session.AccountID > 0 {
		version := session.AccountTokenVersion
		info.ExpectedTokenVersion = &version
	}
	return info, nil
}

func (s *OpenAIOAuthService) refreshSIWCAccountToken(ctx context.Context, account *domain.Account, proxyURL string) (*domain.OpenAITokenInfo, error) {
	if account == nil {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_INVALID_ACCOUNT", "SIWC account is required")
	}
	return s.siwcRefreshWithJournal(ctx, account, proxyURL)
}

// validateSIWCRefreshResponse normalizes a successful rotating grant into the
// domain token shape. It is deliberately separate from the POST so callers can
// record the one-shot refresh intent/receipt before persistence. A missing
// id_token is not an identity failure: the previously verified token and
// subject remain part of the returned credential set.
func (s *OpenAIOAuthService) validateSIWCRefreshResponse(ctx context.Context, account *domain.Account, token *openai.TokenResponse, receivedAt time.Time) (*domain.OpenAITokenInfo, error) {
	if account == nil {
		return nil, infraerrors.BadRequest("OPENAI_SIWC_INVALID_ACCOUNT", "SIWC account is required")
	}
	previousScope := strings.TrimSpace(account.GetCredential("scope"))
	if err := openai.ValidateSIWCRefreshTokenResponseWithPriorScope(token, previousScope); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_GRANT_INVALID", err.Error())
	}
	clientID := strings.TrimSpace(account.GetCredential("client_id"))
	scope := strings.TrimSpace(token.Scope)
	if scope == "" {
		scope = previousScope
	}

	// A refreshed ID token is optional. When present it is authoritative and
	// must still be signed by OpenAI and bound to the original SIWC subject.
	subject := strings.TrimSpace(account.GetCredential("siwc_subject"))
	if subject == "" {
		// The subject is the stable identity binding established during the
		// authorization-code exchange. Without it a newly returned ID token
		// could silently replace the account's principal.
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_IDENTITY_INVALID", "SIWC subject is missing from the stored grant")
	}
	email := strings.TrimSpace(account.GetCredential("email"))
	returnedIDToken := strings.TrimSpace(token.IDToken)
	idToken := returnedIDToken
	if returnedIDToken != "" {
		if s.siwcIdentityVerifier == nil {
			return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_IDENTITY_UNAVAILABLE", "SIWC identity verification is unavailable")
		}
		var identity *openai.SIWCVerifiedIdentity
		var verifyErr error
		if verifier, ok := s.siwcIdentityVerifier.(openai.SIWCIdentityVerifierAt); ok {
			identity, verifyErr = verifier.VerifyAt(ctx, returnedIDToken, clientID, "", subject, receivedAt)
		} else {
			return nil, infraerrors.New(http.StatusServiceUnavailable, "OPENAI_SIWC_IDENTITY_UNAVAILABLE", "SIWC receipt identity verifier does not support historical verification")
		}
		if verifyErr != nil || identity == nil {
			return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_SIWC_IDENTITY_INVALID", "SIWC refreshed identity could not be verified")
		}
		subject, email = identity.Subject, identity.Email
	} else {
		// Refresh responses may omit id_token. Keep the last ID token in the
		// returned token info so every persistence path retains the already
		// verified identity document instead of interpreting omission as loss.
		idToken = strings.TrimSpace(account.GetCredential("id_token"))
	}
	earliestRefreshAt := strings.TrimSpace(token.EarliestRefreshAt)
	if earliestRefreshAt == "" {
		// Provider omission means "retain the current schedule". Do not
		// erase an opaque schedule value that cannot be parsed locally.
		earliestRefreshAt = strings.TrimSpace(account.GetCredential("earliest_refresh_at"))
	}

	return &domain.OpenAITokenInfo{
		AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, IDToken: idToken,
		ExpiresIn: token.ExpiresIn, ExpiresAt: receivedAt.Unix() + token.ExpiresIn,
		ClientID: clientID, AuthMode: domain.OpenAIAuthModeSIWC, Scope: scope,
		DeviceID: account.GetCredential("device_id"), HostID: account.GetCredential("siwc_host_id"),
		EarliestRefreshAt: earliestRefreshAt, SIWCSubject: subject, Email: email,
	}, nil
}

func siwcTokenInfo(token *openai.TokenResponse, clientID, deviceID, hostID string) *domain.OpenAITokenInfo {
	if strings.TrimSpace(hostID) == "" {
		hostID = deviceID
	}
	info := &domain.OpenAITokenInfo{
		AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, IDToken: token.IDToken,
		ExpiresIn: token.ExpiresIn, ExpiresAt: time.Now().Unix() + token.ExpiresIn,
		ClientID: clientID, AuthMode: domain.OpenAIAuthModeSIWC, Scope: token.Scope, DeviceID: deviceID,
		HostID: hostID, EarliestRefreshAt: token.EarliestRefreshAt,
	}
	// SIWC access tokens are opaque here. Codex-specific claims are neither a
	// source of identity nor proof of the registered workspace.
	return info
}
