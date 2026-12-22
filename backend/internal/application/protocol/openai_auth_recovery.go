package protocol

import (
	"net/http"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/upstreamerror"
	"github.com/tidwall/gjson"
)

// IsOpenAITokenRevoked 只认明确的永久撤销，不把普通 401 当作授权失效。
func IsOpenAITokenRevoked(body []byte) bool {
	switch ExtractUpstreamErrorCode(body) {
	case "token_revoked", "token_invalidated":
		return true
	case "":
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(upstreamerror.InternalExtractUpstreamErrorMessage(body))), "encountered invalidated oauth token")
	default:
		return false
	}
}

func IsOpenAIWorkspaceDeactivatedError(statusCode int, responseBody []byte) bool {
	return statusCode == http.StatusPaymentRequired &&
		ExtractUpstreamErrorCode(responseBody) == "deactivated_workspace"
}

// A workspace network policy can reject a valid bearer with HTTP 401.
// Match only the structured fields used by the desktop client. In particular,
// an error message mentioning an IP must not change the credential policy.
func IsOpenAIWorkspaceIPDenied(account *domain.Account, status int, body []byte) bool {
	return status == http.StatusUnauthorized && IsOpenAIOAuthAccount(account) &&
		!account.IsOpenAIAgentIdentity() && IsOpenAIWorkspaceIPResponse(status, body)
}

// IsOpenAIWorkspaceIPResponse is also used during authorization, before an
// account has been created.
func IsOpenAIWorkspaceIPResponse(status int, body []byte) bool {
	if status != http.StatusUnauthorized || !gjson.ValidBytes(body) {
		return false
	}
	detail := gjson.GetBytes(body, "error")
	if detail.Get("type").String() == "ip_not_authorized" {
		return true
	}
	switch detail.Get("code").String() {
	case "ip_not_authorized", "validate_whitelist_failed", "workspace_ip_not_authorized":
		return true
	}
	return false
}
