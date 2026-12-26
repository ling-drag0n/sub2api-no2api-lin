package authguard

import (
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// candidateSIWC validates the already exchanged SIWC grant. SIWC access tokens
// are opaque at this layer; identity is bound by the verified ID token and the
// persisted siwc_subject/client_id/host-id tuple.
func candidateSIWC(login Login, expected *domain.Account, result ExternalResult) (*domain.Account, error) {
	if result.OAuthProfile != "" && result.OAuthProfile != OAuthProfileSIWC {
		return nil, fmt.Errorf("profile_mismatch")
	}
	credentials := result.Credentials
	if credentials == nil {
		return nil, fmt.Errorf("result_invalid")
	}
	access, accessOK := credentialString(credentials, "access_token")
	refresh, refreshOK := credentialString(credentials, "refresh_token")
	idToken, idTokenOK := credentialString(credentials, "id_token")
	clientID, clientIDOK := credentialString(credentials, "client_id")
	subject, subjectOK := credentialString(credentials, "siwc_subject")
	hostID, hostOK := credentialString(credentials, "siwc_host_id")
	mode, modeOK := credentialString(credentials, domain.OpenAIAuthModeCredentialKey)
	scope, scopeOK := credentialString(credentials, "scope")
	email, emailOK := credentialString(credentials, "email")
	if !accessOK || !refreshOK || !idTokenOK || !clientIDOK || !subjectOK || !hostOK || !modeOK || !scopeOK || !emailOK ||
		access == "" || refresh == "" || idToken == "" || subject == "" || hostID == "" || email == "" ||
		mode != domain.OpenAIAuthModeSIWC || !sharedopenai.IsSIWCIssuedClientID(clientID) || !hasRequiredSIWCScopes(scope) {
		return nil, fmt.Errorf("result_invalid")
	}
	if !strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(login.Email)) {
		return nil, fmt.Errorf("identity_mismatch")
	}
	if expires := (&domain.Account{Credentials: credentials}).GetCredentialAsTime("expires_at"); expires == nil || !expires.After(time.Now().Add(30*time.Second)) {
		return nil, fmt.Errorf("result_expired")
	}
	if expected != nil {
		if !expected.IsOpenAISIWC() {
			return nil, fmt.Errorf("profile_mismatch")
		}
		if old := strings.TrimSpace(expected.GetCredential("siwc_subject")); old == "" || old != subject {
			return nil, fmt.Errorf("identity_mismatch")
		}
		if old := strings.TrimSpace(expected.GetCredential("client_id")); old == "" || old != clientID {
			return nil, fmt.Errorf("client_mismatch")
		}
		if old := strings.TrimSpace(expected.GetCredential("siwc_host_id")); old == "" || old != hostID {
			return nil, fmt.Errorf("host_mismatch")
		}
		if old := strings.TrimSpace(expected.GetCredential("email")); old != "" && !strings.EqualFold(old, email) {
			return nil, fmt.Errorf("identity_mismatch")
		}
	}

	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	if expected != nil {
		copy := *expected
		account = &copy
	}
	account.Credentials = domain.MergeSIWCGrantCredentials(account.Credentials, credentials)
	if _, err := expected.StampOAuthGrant(account.Credentials, time.Now()); err != nil {
		return nil, fmt.Errorf("result_invalid")
	}
	account.Extra = maps.Clone(account.Extra)
	return account, nil
}

func credentialString(credentials map[string]any, key string) (string, bool) {
	value, ok := credentials[key].(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(value), true
}
