package authguard

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

type accessClaims struct {
	Subject string `json:"sub"`
	Issuer  string `json:"iss"`
	Expiry  int64  `json:"exp"`
	Email   string `json:"email"`
	Profile struct {
		Email string `json:"email"`
	} `json:"https://api.openai.com/profile"`
	Auth struct {
		AccountID string `json:"chatgpt_account_id"`
		UserID    string `json:"chatgpt_user_id"`
		User      string `json:"user_id"`
		Plan      string `json:"chatgpt_plan_type"`
		POID      string `json:"poid"`
	} `json:"https://api.openai.com/auth"`
}

// candidate 按普通 OAuth 导入规则检查可信外部服务返回的凭据及身份。
// 它不验证 JWT 签名，也不以业务出口是否暂时可用作为保存新凭据的条件。
func candidate(login Login, expected *domain.Account, result ExternalResult) (*domain.Account, error) {
	profile, err := ResolveOAuthProfile(login, expected)
	if err != nil {
		return nil, fmt.Errorf("result_invalid")
	}
	if result.OAuthProfile != "" && result.OAuthProfile != profile {
		return nil, fmt.Errorf("profile_mismatch")
	}
	if profile == OAuthProfileSIWC {
		return candidateSIWC(login, expected, result)
	}
	return candidateCodex(login, expected, result)
}

func candidateCodex(login Login, expected *domain.Account, result ExternalResult) (*domain.Account, error) {
	access, ok := result.Credentials["access_token"].(string)
	refresh, refreshOK := result.Credentials["refresh_token"].(string)
	if !ok || !refreshOK || access == "" || refresh == "" || len(access) > 128*1024 || len(refresh) > 32*1024 {
		return nil, fmt.Errorf("result_invalid")
	}
	idToken, idTokenOK := result.Credentials["id_token"].(string)
	idToken = strings.TrimSpace(idToken)
	if !idTokenOK || idToken == "" || len(idToken) > 128*1024 {
		return nil, fmt.Errorf("result_invalid")
	}
	parts := strings.Split(access, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("result_invalid")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("result_invalid")
	}
	var claims accessClaims
	if json.Unmarshal(payload, &claims) != nil || claims.Issuer != "https://auth.openai.com" ||
		claims.Subject == "" || claims.Auth.AccountID == "" {
		return nil, fmt.Errorf("result_invalid")
	}
	if claims.Expiry <= time.Now().Add(30*time.Second).Unix() {
		return nil, fmt.Errorf("result_expired")
	}
	email := claims.Profile.Email
	if email == "" {
		email = claims.Email
	}
	if !strings.EqualFold(strings.TrimSpace(email), login.Email) {
		return nil, fmt.Errorf("identity_mismatch")
	}
	if login.ExpectedWorkspaceID != "" && claims.Auth.AccountID != login.ExpectedWorkspaceID {
		return nil, fmt.Errorf("workspace_mismatch")
	}
	if claims.Auth.UserID == "" {
		claims.Auth.UserID = claims.Auth.User
	}
	if claims.Auth.UserID == "" {
		return nil, fmt.Errorf("result_invalid")
	}
	if expected != nil {
		if old := expected.GetCredential("chatgpt_account_id"); old != "" && old != claims.Auth.AccountID {
			return nil, fmt.Errorf("workspace_mismatch")
		}
		if old := expected.GetCredential("chatgpt_user_id"); old != "" && old != claims.Auth.UserID {
			return nil, fmt.Errorf("identity_mismatch")
		}
		if old := expected.GetCredential("email"); old != "" && !strings.EqualFold(old, login.Email) {
			return nil, fmt.Errorf("identity_mismatch")
		}
	}
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	if expected != nil {
		copy := *expected
		account = &copy
	}
	account.Credentials = maps.Clone(account.Credentials)
	if account.Credentials == nil {
		account.Credentials = make(map[string]any)
	}
	// The remote result is an OAuth result, not an arbitrary account patch.
	credentials := account.Credentials
	credentials["access_token"], credentials["refresh_token"] = access, refresh
	credentials["id_token"] = idToken
	if clientID, ok := result.Credentials["client_id"].(string); ok && len(clientID) <= 1024 && strings.TrimSpace(clientID) != "" {
		credentials["client_id"] = strings.TrimSpace(clientID)
	}
	credentials["token_type"] = "Bearer"
	credentials["expires_at"] = strconv.FormatInt(claims.Expiry, 10)
	credentials["chatgpt_account_id"], credentials["chatgpt_user_id"] = claims.Auth.AccountID, claims.Auth.UserID
	credentials["email"], credentials["plan_type"] = login.Email, claims.Auth.Plan
	if claims.Auth.POID != "" {
		credentials["organization_id"] = claims.Auth.POID
	}
	if _, err := expected.StampOAuthGrant(credentials, time.Now()); err != nil {
		return nil, fmt.Errorf("result_invalid")
	}
	account.Extra = maps.Clone(account.Extra)
	return account, nil
}
