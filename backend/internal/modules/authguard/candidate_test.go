package authguard

import (
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandidateRejectsIdentityWorkspaceIssuerExpiryAndRefreshFailures(t *testing.T) {
	baseLogin := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	baseResult := func(token string) ExternalResult {
		return ExternalResult{
			Credentials: map[string]any{"access_token": token, "refresh_token": "refresh", "id_token": "id"},
		}
	}
	tests := []struct {
		name   string
		login  Login
		token  string
		result ExternalResult
	}{
		{name: "email mismatch", login: baseLogin, token: makeAccessToken("other@example.com", "workspace-1", "user-1")},
		{name: "workspace mismatch", login: baseLogin, token: makeAccessToken("user@example.com", "workspace-2", "user-1")},
		{name: "issuer mismatch", login: baseLogin, token: makeAccessTokenWithClaims("https://issuer.invalid", "user@example.com", "workspace-1", "user-1", time.Now().Add(time.Hour), "client-1", "org-1")},
		{name: "expired", login: baseLogin, token: makeAccessTokenWithClaims("https://auth.openai.com", "user@example.com", "workspace-1", "user-1", time.Now().Add(-time.Hour), "client-1", "org-1")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := candidate(tc.login, nil, baseResult(tc.token))
			require.Error(t, err)
		})
	}
	missingRefresh := baseResult(makeAccessToken("user@example.com", "workspace-1", "user-1"))
	delete(missingRefresh.Credentials, "refresh_token")
	_, err := candidate(baseLogin, nil, missingRefresh)
	require.Error(t, err)
}

func TestCandidateRequiresIDTokenAndPreservesExistingOnInvalidResult(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	token := makeAccessToken(login.Email, "workspace-1", "user-1")
	expected := oauthAccount(42)
	expected.Credentials["id_token"] = "old-id"

	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "missing", value: nil},
		{name: "empty", value: ""},
		{name: "wrong type", value: 123},
		{name: "too large", value: strings.Repeat("x", 128*1024+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentials := map[string]any{
				"access_token": token, "refresh_token": "refresh",
			}
			if tc.value != nil {
				credentials["id_token"] = tc.value
			}
			_, err := candidate(login, expected, ExternalResult{
				Credentials: credentials,
			})
			require.Error(t, err)
			require.Equal(t, "old-id", expected.GetCredential("id_token"))
		})
	}

	account, err := candidate(login, expected, ExternalResult{
		Credentials: map[string]any{
			"access_token": token, "refresh_token": "refresh", "id_token": " new-id ",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "new-id", account.GetCredential("id_token"))
}

func TestCandidateCopiesClientIDAndPreservesExistingOrganizationWhenClaimMissing(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	token := makeAccessTokenWithClaims("https://auth.openai.com", login.Email, "workspace-1", "user-1", time.Now().Add(time.Hour), "client-1", "")
	expected := oauthAccount(42)
	expected.Credentials["organization_id"] = "legacy-org"
	result := ExternalResult{
		Credentials: map[string]any{
			"access_token": token, "refresh_token": "refresh", "id_token": "id", "client_id": "client-1",
		},
	}
	account, err := candidate(login, expected, result)
	require.NoError(t, err)
	require.Equal(t, "client-1", account.GetCredential("client_id"))
	require.Positive(t, account.GetCredentialAsInt64("_token_version"))
	require.Equal(t, "legacy-org", account.GetCredential("organization_id"))
}

func TestCandidateRejectsMaxInt64TokenVersionOverflow(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	expected := oauthAccount(42)
	expected.Credentials["_token_version"] = strconv.FormatInt(math.MaxInt64, 10)
	result := ExternalResult{
		Credentials: map[string]any{
			"access_token":  makeAccessToken(login.Email, "workspace-1", "user-1"),
			"refresh_token": "refresh", "id_token": "id",
		},
	}
	_, err := candidate(login, expected, result)
	require.Error(t, err)
}
