package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// probeAuthorization checks one registered account through its business route.
// It never selects an account or changes stored tokens, quota state, error
// state, reset credits, or scheduling.
func (s *OpenAIQuotaService) probeAuthorization(ctx context.Context, account *domain.Account) (string, error) {
	if s == nil || account == nil || !account.IsOpenAIOAuth() || account.IsShadow() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAIPersonalAccessToken() || account.IsOpenAISIWC() {
		return "unsupported_account", errors.New("unsupported authorization candidate")
	}
	if err := ValidateOpenAIOAuthRequestPrincipal(account, account.GetOpenAIAccessToken()); err != nil {
		return "identity_mismatch", errors.New("authorization candidate identity mismatch")
	}
	token := strings.TrimSpace(account.GetOpenAIAccessToken())
	workspace := strings.TrimSpace(account.GetCredential("chatgpt_account_id"))
	if token == "" || workspace == "" {
		return "candidate_rejected", errors.New("incomplete authorization candidate")
	}
	headers := map[string]string{
		"Authorization": "Bearer " + token, "ChatGPT-Account-Id": workspace, "Accept": "application/json",
	}
	status, _, body, err := s.doCodexQuotaHTTP(ctx, account, http.MethodGet, chatGPTUsageURL, headers, nil)
	if err != nil {
		return "verification_unavailable", errors.New("authorization probe transport unavailable")
	}
	switch {
	case gatewayprotocol.IsOpenAIWorkspaceDeactivatedError(status, body):
		return "workspace_deactivated", nil
	case status == http.StatusUnauthorized:
		return "authentication_failed", nil
	case status == http.StatusForbidden:
		code := gatewayprotocol.ExtractUpstreamErrorCode(body)
		if code == "account_deactivated" || code == "account_disabled" {
			return "account_disabled", nil
		}
		return "additional_verification", nil
	case status != http.StatusOK:
		return "verification_unavailable", fmt.Errorf("authorization probe unavailable")
	}
	var response map[string]json.RawMessage
	if json.Unmarshal(body, &response) != nil || response == nil {
		return "verification_unavailable", errors.New("invalid authorization probe response")
	}
	if _, hasPlan := response["plan_type"]; !hasPlan {
		if _, hasLimit := response["rate_limit"]; !hasLimit {
			return "verification_unavailable", errors.New("incomplete authorization probe response")
		}
	}
	return "no_issue", nil
}

// InspectGuardAuthorization preserves the normal refresh path. Only a live
// authentication rejection whose refresh also fails permanently is evidence for
// external reauthorization; network/429/provider errors never become login jobs.
func (s *OpenAIQuotaService) InspectGuardAuthorization(ctx context.Context, account *domain.Account) (*domain.Account, string, error) {
	reason, err := s.probeAuthorization(ctx, account)
	if err != nil || reason != "authentication_failed" || account.GetOpenAIRefreshToken() == "" {
		return account, reason, err
	}
	if s.tokenProvider == nil {
		return account, "verification_unavailable", errors.New("token refresher unavailable")
	}
	// RefreshAfterUnauthorized updates the account object it receives with the
	// refreshed credentials. Inspection must not mutate the caller's observed
	// snapshot: the persisted account reread below is the only authoritative
	// result used for classification and failure handoff.
	refreshAccount := domain.SnapshotOAuthRefreshAccount(account)
	if err := s.tokenProvider.RefreshAfterUnauthorized(ctx, refreshAccount); err != nil {
		if gatewayprotocol.IsPermanentOAuthRefreshError(err) {
			return account, "refresh_failed", nil
		}
		return account, "verification_unavailable", errors.New("token refresh not completed")
	}
	refreshed, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil {
		return account, "verification_unavailable", errors.New("refreshed account unavailable")
	}
	reason, err = s.probeAuthorization(ctx, refreshed)
	return refreshed, reason, err
}
