package authguard

import (
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

var totpSecretPattern = regexp.MustCompile(`^[A-Z2-7]{8,512}$`)

func DefaultSettings() StoredSettings {
	return StoredSettings{TrustVersion: 1, Settings: Settings{
		Version: 1, AutoRecover: true, IntervalMinutes: 30, Concurrency: 2, MaxAttempts: 3,
	}}
}

// NormalizeEndpointURL validates the full POST URL; the client adds no paths.
func NormalizeEndpointURL(raw string, allowPrivate bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("invalid_authorizer_url")
	}
	if u.Scheme != "https" && (!allowPrivate || u.Scheme != "http") {
		return "", fmt.Errorf("authorizer_https_required")
	}
	if strings.ContainsAny(u.Host, "\\\r\n\t ") || strings.Contains(u.Path, "\\") || u.RawPath != "" {
		return "", fmt.Errorf("invalid_authorizer_url")
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimRight(u.Path, "/") {
		return "", fmt.Errorf("invalid_authorizer_url")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func NormalizeLogin(input Login) (Login, error) {
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	email, err := mail.ParseAddress(input.Email)
	if err != nil || email.Address != input.Email || email.Name != "" || len(input.Email) > 320 {
		return Login{}, fmt.Errorf("invalid_email")
	}
	// Password whitespace is meaningful. Never TrimSpace or log this field.
	if len(input.Password) > 1024 || strings.ContainsRune(input.Password, '\x00') {
		return Login{}, fmt.Errorf("invalid_password")
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(input.TOTPSecret)), "otpauth://") {
		uri, err := url.Parse(strings.TrimSpace(input.TOTPSecret))
		if err != nil || !strings.EqualFold(uri.Hostname(), "totp") || uri.Query().Get("secret") == "" {
			return Login{}, fmt.Errorf("invalid_totp_secret")
		}
		input.TOTPSecret = uri.Query().Get("secret")
	}
	input.TOTPSecret = strings.ToUpper(strings.Join(strings.Fields(input.TOTPSecret), ""))
	input.TOTPSecret = strings.ReplaceAll(input.TOTPSecret, "-", "")
	input.TOTPSecret = strings.TrimRight(input.TOTPSecret, "=")
	if input.TOTPSecret != "" && !totpSecretPattern.MatchString(input.TOTPSecret) {
		return Login{}, fmt.Errorf("invalid_totp_secret")
	}
	input.InboxURL = strings.TrimSpace(input.InboxURL)
	if input.InboxURL != "" {
		inbox, err := url.Parse(input.InboxURL)
		if err != nil || (inbox.Scheme != "http" && inbox.Scheme != "https") || inbox.Hostname() == "" || inbox.User != nil ||
			inbox.Fragment != "" || len(input.InboxURL) > 8192 || strings.ContainsRune(input.InboxURL, '\\') ||
			strings.ContainsFunc(input.InboxURL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return Login{}, fmt.Errorf("invalid_inbox_url")
		}
	}
	input.AuthMode = strings.ToLower(strings.TrimSpace(input.AuthMode))
	switch input.AuthMode {
	case "password2fa", "password+2fa":
		input.AuthMode = "password_2fa"
	case "emailotp", "email_code", "email":
		input.AuthMode = "email_otp"
	}
	switch input.LoginMode() {
	case "password", "password_2fa":
		if input.Password == "" {
			return Login{}, fmt.Errorf("invalid_password")
		}
		if input.LoginMode() == "password_2fa" && input.TOTPSecret == "" {
			return Login{}, fmt.Errorf("invalid_totp_secret")
		}
	case "email_otp":
		if input.InboxURL == "" {
			return Login{}, fmt.Errorf("invalid_inbox_url")
		}
	default:
		return Login{}, fmt.Errorf("invalid_auth_mode")
	}
	input.ExpectedWorkspaceID = strings.TrimSpace(input.ExpectedWorkspaceID)
	if len(input.ExpectedWorkspaceID) > 200 || strings.ContainsAny(input.ExpectedWorkspaceID, "\x00\r\n") {
		return Login{}, fmt.Errorf("invalid_workspace")
	}
	return input, nil
}

func ValidateDraft(input AccountDraft) error {
	if len(strings.TrimSpace(input.Name)) > 100 || input.Notes != nil && len(*input.Notes) > 5000 ||
		input.Concurrency < 0 || input.Concurrency > 1000 || input.Priority < -100000 || input.Priority > 100000 {
		return fmt.Errorf("invalid_account_options")
	}
	if len(input.GroupIDs) > 100 || input.ProxyID != nil && *input.ProxyID <= 0 {
		return fmt.Errorf("invalid_account_options")
	}
	seen := make(map[int64]bool)
	for _, id := range input.GroupIDs {
		if id <= 0 || seen[id] {
			return fmt.Errorf("invalid_account_groups")
		}
		seen[id] = true
	}
	if input.RateMultiplier != nil && (*input.RateMultiplier < 0 || math.IsNaN(*input.RateMultiplier) || math.IsInf(*input.RateMultiplier, 0)) {
		return fmt.Errorf("invalid_account_options")
	}
	if input.ExpiresAt != nil && *input.ExpiresAt > 0 && *input.ExpiresAt <= time.Now().Unix() {
		return fmt.Errorf("account_expired")
	}
	return nil
}

func SupportedAccount(account *domain.Account) bool {
	return account != nil && account.ID > 0 &&
		account.IsOpenAIOAuth() && !account.IsCredentialShadow() &&
		!account.IsOpenAIPersonalAccessToken() && !account.IsOpenAIAgentIdentity()
}

func encodeJSON(value any) string {
	b, _ := json.Marshal(value)
	return string(b)
}

// Reason is a closed vocabulary. Remote prose and unexpected strings never
// enter the database, API, audit log or browser as an authorization outcome.
func Reason(reason string) string {
	switch reason {
	case "", "queued", "running", "completed", "cancelled", "superseded", "manual_pause_preserved",
		"authentication_failed", "token_revoked", "refresh_failed", "workspace_deactivated", "account_disabled",
		"invalid_credentials", "additional_verification", "workspace_selection_required", "workspace_mismatch",
		"email_otp_required", "phone_number_required", "phone_otp_required", "mfa_otp_required", "external_cancel_pending",
		"identity_mismatch", "unsupported_account", "authorization_failed", "upstream_unavailable",
		"external_busy", "service_not_ready", "service_unavailable", "service_key_invalid",
		"protocol_mismatch", "result_expired", "result_invalid", "candidate_rejected",
		"profile_mismatch", "client_mismatch", "host_mismatch",
		"verification_unavailable", "deadline_exceeded", "settings_changed",
		"credentials_changed", "actor_permission_changed", "encryption_unavailable", "storage_unavailable",
		"cache_sync_pending", "account_expired", "inspection_failed", "no_issue", domain.AccountPauseSourceSIWCUsageLimit:
		return reason
	default:
		return "authorization_failed"
	}
}
