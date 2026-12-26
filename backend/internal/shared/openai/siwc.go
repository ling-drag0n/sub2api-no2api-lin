package openai

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ValidateSIWCTokenResponse rejects partial grants that cannot make direct
// model requests or refresh later. SIWC refresh rotates both tokens.
func ValidateSIWCTokenResponse(token *TokenResponse, requireIDToken bool) error {
	return validateSIWCTokenResponse(token, requireIDToken, "", false)
}

// ValidateSIWCTokenResponseWithPriorScope validates a token response while
// preserving the previously granted scope used by refresh responses that omit
// unchanged scope values. An empty prior scope does not weaken validation.
func ValidateSIWCTokenResponseWithPriorScope(token *TokenResponse, requireIDToken bool, priorScope string) error {
	return validateSIWCTokenResponse(token, requireIDToken, priorScope, false)
}

// ValidateSIWCRefreshTokenResponse validates a refresh response at the HTTP
// boundary. Providers may omit scope when the granted scope is unchanged, so
// the caller must apply the account's prior scope after this transport check.
// An explicitly returned scope is still required to contain the direct scope.
func ValidateSIWCRefreshTokenResponse(token *TokenResponse, requireIDToken bool) error {
	return validateSIWCTokenResponse(token, requireIDToken, "", true)
}

func validateSIWCTokenResponse(token *TokenResponse, requireIDToken bool, priorScope string, allowEmptyScope bool) error {
	if token == nil || strings.TrimSpace(token.AccessToken) == "" || strings.TrimSpace(token.RefreshToken) == "" {
		return fmt.Errorf("SIWC response requires access_token and refresh_token")
	}
	if token.ExpiresIn <= 0 {
		return fmt.Errorf("SIWC response requires a positive expires_in")
	}
	if requireIDToken && strings.TrimSpace(token.IDToken) == "" {
		return fmt.Errorf("SIWC response requires an id_token")
	}
	scope := strings.TrimSpace(token.Scope)
	if scope == "" {
		scope = strings.TrimSpace(priorScope)
	}
	if scope == "" && allowEmptyScope {
		return nil
	}
	if !slices.Contains(strings.Fields(scope), SIWCDirectTokenScope) {
		return fmt.Errorf("SIWC grant is missing %s", SIWCDirectTokenScope)
	}
	return nil
}

// UnmarshalJSON accepts either OIDC audience representation. Legacy Codex
// returns an array; dynamically registered clients may receive a string.
func (c *IDTokenClaims) UnmarshalJSON(data []byte) error {
	type claims IDTokenClaims
	var decoded struct {
		*claims
		Audience json.RawMessage `json:"aud"`
	}
	decoded.claims = (*claims)(c)
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if len(decoded.Audience) == 0 || string(decoded.Audience) == "null" {
		return nil
	}
	var audience string
	if json.Unmarshal(decoded.Audience, &audience) == nil {
		c.Aud = []string{audience}
		return nil
	}
	return json.Unmarshal(decoded.Audience, &c.Aud)
}
