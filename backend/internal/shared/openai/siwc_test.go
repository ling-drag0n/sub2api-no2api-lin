package openai

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSIWCGrantValidation(t *testing.T) {
	valid := TokenResponse{AccessToken: "at", RefreshToken: "rt", IDToken: "id", ExpiresIn: 3600, Scope: SIWCScope}
	require.NoError(t, ValidateSIWCTokenResponse(&valid, true))
	require.Error(t, ValidateSIWCTokenResponse(nil, true))
	missingID := valid
	missingID.IDToken = ""
	require.Error(t, ValidateSIWCTokenResponse(&missingID, true))
	require.NoError(t, ValidateSIWCTokenResponse(&missingID, false))
	missingScope := valid
	missingScope.Scope = "openid " + SIWCDirectTokenScope + ".invalid"
	require.Error(t, ValidateSIWCTokenResponse(&missingScope, true))
	emptyScope := valid
	emptyScope.Scope = ""
	require.NoError(t, ValidateSIWCTokenResponseWithPriorScope(&emptyScope, false, SIWCScope))
	require.Error(t, ValidateSIWCTokenResponseWithPriorScope(&emptyScope, false, "openid profile"))
	require.NoError(t, ValidateSIWCRefreshTokenResponse(&emptyScope, false))
	explicitInvalidRefreshScope := valid
	explicitInvalidRefreshScope.Scope = "openid profile"
	require.Error(t, ValidateSIWCRefreshTokenResponse(&explicitInvalidRefreshScope, false))
}

func TestSIWCRefreshGrantAllowsOmittedScopeOnlyWithPreviousGrant(t *testing.T) {
	valid := TokenResponse{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 3600}
	require.NoError(t, ValidateSIWCRefreshTokenResponseWithPriorScope(&valid, SIWCScope))
	require.Error(t, ValidateSIWCRefreshTokenResponseWithPriorScope(&valid, "openid profile email"))
	valid.Scope = "openid profile email"
	require.Error(t, ValidateSIWCRefreshTokenResponseWithPriorScope(&valid, SIWCScope))
}

func TestSIWCAudienceSupportsArrayAndString(t *testing.T) {
	for _, audience := range []string{`"oaiapp_issued"`, `["oaiapp_issued"]`} {
		var claims IDTokenClaims
		err := json.Unmarshal([]byte(`{"aud":`+audience+`,"nonce":"nonce","email":"user@example.com"}`), &claims)
		require.NoError(t, err)
		require.Equal(t, []string{"oaiapp_issued"}, claims.Aud)
		require.Equal(t, "nonce", claims.Nonce)
		require.Equal(t, "user@example.com", claims.Email)
	}
}

func TestSIWCRedirectURIIsStrictLoopback(t *testing.T) {
	for _, value := range []string{SIWCRedirectURI, "http://127.0.0.1:49152/auth/callback"} {
		require.NoError(t, ValidateSIWCRedirectURI(value))
	}
	for _, value := range []string{
		"", "https://127.0.0.1:1455/auth/callback", "http://localhost:1455/auth/callback",
		"http://127.0.0.1/auth/callback", "http://127.0.0.1:0/auth/callback",
		"http://127.0.0.1:65536/auth/callback", "http://127.0.0.1:01455/auth/callback",
		"http://user@127.0.0.1:1455/auth/callback", "http://127.0.0.1:1455/other",
		SIWCRedirectURI + "?", SIWCRedirectURI + "?state=injected", SIWCRedirectURI + "#fragment",
		"http://127.0.0.1:1455/auth/%63allback", "http://127.0.0.1:1455/auth/callback/",
		"https://example.invalid/auth/callback",
	} {
		t.Run(value, func(t *testing.T) { require.Error(t, ValidateSIWCRedirectURI(value)) })
	}
}
