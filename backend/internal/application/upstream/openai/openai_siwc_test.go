package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func TestSIWCAuthorizationExchangeAndRefresh(t *testing.T) {
	ctx := context.Background()
	client := &siwcOAuthClientStub{}
	svc := NewOpenAIOAuthService(nil, client)
	identity := siwcfixture.New(t)
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	defer svc.Stop()
	result, err := svc.GenerateAuthURLWithFlow(ctx, nil, "", domain.PlatformOpenAI, OpenAIAuthFlowSIWC)
	require.NoError(t, err)
	authURL, err := url.Parse(result.AuthURL)
	require.NoError(t, err)
	require.Equal(t, openai.SIWCAuthorizeURL, authURL.Scheme+"://"+authURL.Host+authURL.Path)
	query := authURL.Query()
	require.Equal(t, openai.SIWCDynamicClientID, query.Get("client_id"))
	require.Equal(t, openai.SIWCResource, query.Get("resource"))
	require.Equal(t, openai.SIWCScope, query.Get("scope"))
	require.Equal(t, openai.SIWCAgentNameHint, query.Get("agent_name_hint"))
	require.Empty(t, query.Get("codex_cli_simplified_flow"))
	session, ok := svc.sessionStore.Get(result.SessionID)
	require.True(t, ok)
	require.Equal(t, session.Nonce, query.Get("nonce"))
	require.NotEmpty(t, session.Nonce)
	require.Equal(t, session.HostID, query.Get("ext_agent_host_id"))
	require.Equal(t, openai.GenerateCodeChallenge(session.CodeVerifier), query.Get("code_challenge"))
	client.token = &openai.TokenResponse{AccessToken: "siwc-at", RefreshToken: "siwc-rt", IDToken: identity.IDToken(session.Nonce), ExpiresIn: 3600, Scope: openai.SIWCScope}
	callback := openai.SIWCRedirectURI + "?" + url.Values{"code": {"issued-code"}, "state": {session.State}, "client_id": {"oaiapp_issued"}}.Encode()
	info, err := svc.ExchangeCode(ctx, &OpenAIExchangeCodeInput{SessionID: result.SessionID, Code: callback, State: session.State})
	require.NoError(t, err)
	require.Equal(t, "issued-code", client.code)
	require.Equal(t, session.CodeVerifier, client.verifier)
	require.Equal(t, openai.SIWCRedirectURI, client.redirect)
	require.Equal(t, "oaiapp_issued", info.ClientID)
	require.Equal(t, "siwc@example.com", info.Email)
	require.Equal(t, "subject-siwc", info.SIWCSubject)
	require.Empty(t, info.ChatGPTAccountID, "SIWC identity does not depend on Codex workspace claims")
	require.Equal(t, 0, int(client.exchangeCalled), "legacy token endpoint must not be used")
	credentials := svc.BuildAccountCredentials(info)
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: credentials}
	require.True(t, account.IsOpenAISIWC())
	require.Equal(t, session.DeviceID, credentials["device_id"])
	require.Equal(t, "subject-siwc", credentials["siwc_subject"])
	_, err = svc.ExchangeCode(ctx, &OpenAIExchangeCodeInput{SessionID: result.SessionID, Code: callback, State: session.State})
	require.Error(t, err, "completed authorization sessions cannot be replayed")
	account.ID = 901
	repo := newSIWCJournalRepo(account)
	svc.SetSIWCRefreshStorage(repo, &siwcJournalEncryptor{}, nil)
	client.token = &openai.TokenResponse{AccessToken: "rotated-at", RefreshToken: "rotated-rt", ExpiresIn: 3600}
	refreshed, err := svc.RefreshAccountToken(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "rotated-at", refreshed.AccessToken)
	require.Equal(t, "rotated-rt", refreshed.RefreshToken)
	require.Equal(t, info.IDToken, refreshed.IDToken, "omitted refresh id_token retains the verified id_token")
	require.Equal(t, openai.SIWCScope, refreshed.Scope, "omitted refresh scope retains the granted scope")
	require.Equal(t, 1, client.refreshCalls)
	require.Equal(t, "subject-siwc", account.GetCredential("siwc_subject"))
}

func TestSIWCRefreshRejectsIdentityScopeAndRotatingTokenFailures(t *testing.T) {
	identity := siwcfixture.New(t)
	for _, scenario := range []string{"subject mismatch", "scope reduction", "missing rotating refresh token"} {
		t.Run(scenario, func(t *testing.T) {
			client := &siwcOAuthClientStub{}
			account := &domain.Account{
				ID:       902,
				Platform: domain.PlatformOpenAI,
				Type:     domain.AccountTypeOAuth,
				Credentials: map[string]any{
					"auth_mode":     domain.OpenAIAuthModeSIWC,
					"client_id":     "oaiapp_issued",
					"refresh_token": "old-refresh-token",
					"access_token":  "old-access-token",
					"id_token":      identity.IDToken(""),
					"scope":         openai.SIWCScope,
					"siwc_subject":  "subject-siwc",
				},
			}
			if scenario == "subject mismatch" {
				account.Credentials["siwc_subject"] = "another-subject"
				client.token = &openai.TokenResponse{AccessToken: "new-access-token", RefreshToken: "new-refresh-token", IDToken: identity.IDToken(""), ExpiresIn: 3600, Scope: openai.SIWCScope}
			} else if scenario == "scope reduction" {
				client.token = &openai.TokenResponse{AccessToken: "new-access-token", RefreshToken: "new-refresh-token", ExpiresIn: 3600, Scope: "openid profile"}
			} else {
				client.token = &openai.TokenResponse{AccessToken: "new-access-token", ExpiresIn: 3600, Scope: openai.SIWCScope}
			}
			repo := newSIWCJournalRepo(account)
			svc := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)
			_, err := svc.RefreshAccountToken(context.Background(), account)
			if scenario == "subject mismatch" {
				require.ErrorContains(t, err, "identity")
			} else if scenario == "scope reduction" {
				require.ErrorContains(t, err, openai.SIWCDirectTokenScope)
			} else {
				require.ErrorContains(t, err, "refresh_token")
			}
		})
	}
}

func TestSIWCRefreshTimeoutMakesOneUpstreamCall(t *testing.T) {
	identity := siwcfixture.New(t)
	client := &siwcOAuthClientStub{refreshErr: context.DeadlineExceeded}
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	t.Cleanup(svc.Stop)
	account := &domain.Account{
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":     domain.OpenAIAuthModeSIWC,
			"client_id":     "oaiapp_issued",
			"refresh_token": "old-refresh-token",
			"scope":         openai.SIWCScope,
			"siwc_subject":  "subject-siwc",
		},
	}
	account.ID = 903
	repo := newSIWCJournalRepo(account)
	svc.SetSIWCRefreshStorage(repo, &siwcJournalEncryptor{}, nil)

	_, err := svc.RefreshAccountToken(context.Background(), account)
	require.ErrorContains(t, err, "outcome is unknown")
	require.Equal(t, 1, client.refreshCalls, "a timed-out rotating request must not be replayed")
}

func TestSIWCRejectsNonceMismatchAndMissingScope(t *testing.T) {
	for _, scenario := range []string{"nonce", "scope", "refresh_token", "expiry"} {
		t.Run(scenario, func(t *testing.T) {
			client := &siwcOAuthClientStub{}
			svc := NewOpenAIOAuthService(nil, client)
			identity := siwcfixture.New(t)
			svc.SetSIWCIdentityVerifier(identity.Verifier)
			defer svc.Stop()
			result, err := svc.GenerateAuthURLWithFlow(context.Background(), nil, "", domain.PlatformOpenAI, "siwc")
			require.NoError(t, err)
			session, _ := svc.sessionStore.Get(result.SessionID)
			client.token = &openai.TokenResponse{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 3600, Scope: openai.SIWCScope, IDToken: identity.IDToken(session.Nonce)}
			switch scenario {
			case "nonce":
				client.token.IDToken = identity.IDToken("wrong")
			case "scope":
				client.token.Scope = "openid profile"
			case "refresh_token":
				client.token.RefreshToken = ""
			case "expiry":
				client.token.ExpiresIn = 0
			}
			_, err = svc.ExchangeCode(context.Background(), &OpenAIExchangeCodeInput{SessionID: result.SessionID, Code: "code", State: session.State, ClientID: "oaiapp_issued"})
			require.Error(t, err)
		})
	}
}

func siwcTestIDToken(t *testing.T, nonce string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"aud": "oaiapp_issued", "nonce": nonce, "email": "siwc@example.com", "exp": time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-siwc", "chatgpt_user_id": "user-siwc", "chatgpt_plan_type": "plus"},
	})
	require.NoError(t, err)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

type siwcOAuthClientStub struct {
	openaiOAuthClientStateStub
	exchangeCalls, refreshCalls                      int
	code, verifier, redirect, clientID, refreshToken string
	token                                            *openai.TokenResponse
	refreshErr                                       error
}

func (s *siwcOAuthClientStub) RefreshSIWCToken(_ context.Context, refreshToken, _ string, clientID string) (*openai.TokenResponse, error) {
	s.refreshCalls++
	s.refreshToken, s.clientID = refreshToken, clientID
	if s.refreshErr != nil {
		return nil, s.refreshErr
	}
	return s.token, nil
}

func (s *siwcOAuthClientStub) ExchangeSIWCCode(_ context.Context, code, verifier, redirect, _ string, clientID string) (*openai.TokenResponse, error) {
	s.exchangeCalls++
	s.code, s.verifier, s.redirect, s.clientID = code, verifier, redirect, clientID
	return s.token, nil
}
