package authguard

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func testSIWCSession(t *testing.T) SIWCSession {
	t.Helper()
	redirect := "http://127.0.0.1:1455/auth/callback"
	query := url.Values{
		"client_id":             {"dynamic_agent_client"},
		"agent_name_hint":       {"Sub2API"},
		"ext_agent_host_id":     {"urn:uuid:423e4567-e89b-42d3-a456-426614174000"},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"resource":              {SIWCResource},
		"scope":                 {"openid profile email offline_access resource.invoke " + SIWCRequiredScope},
		"state":                 {"state-token-123456"},
		"nonce":                 {"nonce-token-123456"},
		"code_challenge":        {"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmno0123456789_-"[:43]},
		"code_challenge_method": {"S256"},
	}
	return SIWCSession{
		SessionID:        "session-1",
		AuthorizationURL: SIWCAuthorizationURL + "?" + query.Encode(),
		RedirectURI:      redirect,
	}
}

func TestValidateSIWCSessionAcceptsBoundOpenAITransaction(t *testing.T) {
	session := testSIWCSession(t)
	require.NoError(t, ValidateSIWCSession(&session))
	require.NoError(t, ValidateSIWCCallback(&session, session.RedirectURI+"?code=one&state=state-token-123456&client_id=oaiapp_issued"))
}

func TestValidateSIWCSessionRejectsUntrustedURLsAndMissingBindings(t *testing.T) {
	base := testSIWCSession(t)
	tests := []struct {
		name   string
		mutate func(*SIWCSession)
	}{
		{"missing session", func(s *SIWCSession) { s.SessionID = "" }},
		{"evil origin", func(s *SIWCSession) {
			s.AuthorizationURL = "https://evil.example/api/accounts/authorize?" + mustQuery(s)
		}},
		{"evil path", func(s *SIWCSession) { s.AuthorizationURL = "https://auth.openai.com/other?" + mustQuery(s) }},
		{"missing resource", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "resource", nil) }},
		{"missing SIWC scope", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "scope", []string{"openid profile"}) }},
		{"missing state", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "state", nil) }},
		{"missing nonce", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "nonce", nil) }},
		{"wrong PKCE method", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "code_challenge_method", []string{"plain"}) }},
		{"duplicate state", func(s *SIWCSession) { s.AuthorizationURL = replaceQuery(s, "state", []string{"one", "two"}) }},
		{"localhost redirect", func(s *SIWCSession) {
			s.RedirectURI = "http://localhost:1455/auth/callback"
			s.AuthorizationURL = replaceQuery(s, "redirect_uri", []string{s.RedirectURI})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := base
			test.mutate(&session)
			require.Error(t, ValidateSIWCSession(&session))
		})
	}
}

func TestValidateSIWCSessionAcceptsOfficialHostIDForms(t *testing.T) {
	for _, hostID := range []string{
		"urn:uuid:423e4567-e89b-42d3-a456-426614174000",
		"urn:ietf:params:oauth:jwk-thumbprint:sha-256:abc_DEF-123",
		"did:key:z6MkwQpYwJ4n3V8x9rT7uS5mN2cL4dF8gH1jK6pQ",
	} {
		session := testSIWCSession(t)
		session.AuthorizationURL = replaceQuery(&session, "ext_agent_host_id", []string{hostID})
		require.NoError(t, ValidateSIWCSession(&session), hostID)
	}
}

func TestValidateSIWCSessionRejectsUnsupportedHostIDAndRedirectShapes(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*SIWCSession)
	}{
		{"other did method", func(s *SIWCSession) {
			s.AuthorizationURL = replaceQuery(s, "ext_agent_host_id", []string{"did:web:example.com"})
		}},
		{"uuid noncanonical", func(s *SIWCSession) {
			s.AuthorizationURL = replaceQuery(s, "ext_agent_host_id", []string{"urn:uuid:not-a-uuid"})
		}},
		{"redirect path", func(s *SIWCSession) {
			s.RedirectURI = "http://127.0.0.1:1455/other"
			s.AuthorizationURL = replaceQuery(s, "redirect_uri", []string{s.RedirectURI})
		}},
		{"redirect query", func(s *SIWCSession) {
			s.RedirectURI = "http://127.0.0.1:1455/auth/callback?x=1"
			s.AuthorizationURL = replaceQuery(s, "redirect_uri", []string{s.RedirectURI})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := testSIWCSession(t)
			test.mutate(&session)
			require.Error(t, ValidateSIWCSession(&session))
		})
	}
}

func TestValidateSIWCCallbackRejectsOversizedURL(t *testing.T) {
	session := testSIWCSession(t)
	oversized := session.RedirectURI + "?code=" + strings.Repeat("x", 32*1024)
	require.Error(t, ValidateSIWCCallback(&session, oversized))
}

func TestValidateSIWCCallbackBindsRedirectStateAndOneTimeFields(t *testing.T) {
	session := testSIWCSession(t)
	for _, callback := range []string{
		"http://127.0.0.1:1456/auth/callback?code=one&state=state-token-123456&client_id=oaiapp_issued",
		"http://127.0.0.1:1455/other?code=one&state=state-token-123456&client_id=oaiapp_issued",
		"http://127.0.0.1:1455/auth/callback?code=one&state=wrong-state-123456&client_id=oaiapp_issued",
		"http://127.0.0.1:1455/auth/callback?code=one&code=two&state=state-token-123456&client_id=oaiapp_issued",
		"http://127.0.0.1:1455/auth/callback?code=one&state=state-token-123456&client_id=oaiapp_issued#error",
		"http://127.0.0.1:1455/auth/callback?error=access_denied&state=state-token-123456",
	} {
		require.Error(t, ValidateSIWCCallback(&session, callback), callback)
	}
}

func TestValidateSIWCCallbackRequiresIssuedClientForBootstrapAndBindsReturningClient(t *testing.T) {
	bootstrap := testSIWCSession(t)
	require.Error(t, ValidateSIWCCallback(&bootstrap, bootstrap.RedirectURI+"?code=one&state=state-token-123456"))
	require.Error(t, ValidateSIWCCallback(&bootstrap, bootstrap.RedirectURI+"?code=one&state=state-token-123456&client_id=dynamic_agent_client"))

	returning := bootstrap
	returning.AuthorizationURL = strings.Replace(returning.AuthorizationURL,
		"client_id=dynamic_agent_client", "client_id=oaiapp_existing", 1)
	returning.AuthorizationURL = strings.Replace(returning.AuthorizationURL,
		"agent_name_hint=Sub2API&", "", 1)
	require.NoError(t, ValidateSIWCSession(&returning))
	require.NoError(t, ValidateSIWCCallback(&returning, returning.RedirectURI+"?code=one&state=state-token-123456"))
	require.NoError(t, ValidateSIWCCallback(&returning, returning.RedirectURI+"?code=one&state=state-token-123456&client_id=oaiapp_existing"))
	require.Error(t, ValidateSIWCCallback(&returning, returning.RedirectURI+"?code=one&state=state-token-123456&client_id=oaiapp_other"))
}

func TestLoginDoesNotAcceptSIWCSessionFromJSON(t *testing.T) {
	var login Login
	require.NoError(t, json.Unmarshal([]byte(`{"oauth_profile":"siwc","siwc_session":{"session_id":"forged"}}`), &login))
	require.Equal(t, OAuthProfileSIWC, login.OAuthProfile)
	require.Nil(t, login.SIWCSession)
}

func TestResolveOAuthProfileDerivesExistingSIWCAndRejectsConflict(t *testing.T) {
	account := &domain.Account{ID: 1, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC}}
	profile, err := ResolveOAuthProfile(Login{}, account)
	require.NoError(t, err)
	require.Equal(t, OAuthProfileSIWC, profile)
	_, err = ResolveOAuthProfile(Login{OAuthProfile: OAuthProfileCodex}, account)
	require.Error(t, err)
}

func mustQuery(session *SIWCSession) string {
	parsed, _ := url.Parse(session.AuthorizationURL)
	return parsed.RawQuery
}

func replaceQuery(session *SIWCSession, key string, values []string) string {
	parsed, _ := url.Parse(session.AuthorizationURL)
	query := parsed.Query()
	delete(query, key)
	if values != nil {
		query[key] = values
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}
