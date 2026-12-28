package openai

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain/adminaccess"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// RefreshUsage is the explicit administrator refresh, with the same usage
// details as the quota card. Background queries and scoped keys stay read-only.
func (s *OpenAIQuotaService) RefreshUsage(ctx context.Context, accountID int64) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	return s.queryUsage(ctx, accountID, true, true, adminaccess.PolicyFromContext(ctx) == nil)
}

func (s *OpenAIQuotaService) quotaQueryError(ctx context.Context, refresh bool, owner *domain.Account, token string, status int, headers http.Header, body []byte) error {
	err := gatewayprotocol.OpenAIAuthenticatedError(gatewayprotocol.MapUpstreamStatus(status), "OPENAI_QUOTA_UPSTREAM_ERROR", "quota query failed", status, headers, body)
	if refresh && status == http.StatusUnauthorized && !owner.IsOpenAIAgentIdentity() && gatewayprotocol.IsOpenAITokenRevoked(body) {
		return s.quotaTokenRevokedError(ctx, owner, token, err)
	}
	return err
}

func (s *OpenAIQuotaService) quotaTokenRevokedError(ctx context.Context, owner *domain.Account, accessToken string, upstreamErr *infraerrors.ApplicationError) error {
	const message = "Token revoked (401): OpenAI OAuth authorization is invalid. Please reauthorize this account."
	upstreamErr.Message = message
	// The token cache may already be stale. Also check the credential snapshot
	// atomically on write, in case the account changed during the network call.
	if owner == nil || !owner.IsOpenAIOAuth() || owner.Status != domain.StatusActive ||
		accessToken == "" || owner.GetOpenAIAccessToken() != accessToken {
		return upstreamErr
	}
	handled, handoffErr := s.handoffOpenAIAuthorizationFailure(ctx, owner, "token_revoked")
	if handoffErr == nil && handled {
		if upstreamErr.Metadata == nil {
			upstreamErr.Metadata = make(map[string]string)
		}
		upstreamErr.Metadata["authorization_guard"] = "action_required"
		return upstreamErr
	} else if handoffErr != nil {
		slog.Error("openai_quota.authorization_guard_handoff_failed",
			"account_id", owner.ID,
			"reason", "token_revoked",
			"error", handoffErr,
		)
	}
	repo, ok := s.accountRepo.(ports.OpenAIOAuthErrorRepository)
	if !ok {
		slog.Warn("openai_quota_conditional_error_update_unavailable", "account_id", owner.ID)
		return upstreamErr
	}
	ctx, cancel := gatewayprotocol.OpenAIAccountStateContext(ctx)
	defer cancel()
	applied, err := repo.SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx, owner.ID, owner.Credentials, owner.ProxyID, message)
	if err != nil {
		slog.Warn("openai_quota_set_error_failed", "account_id", owner.ID, "error", err)
		return upstreamErr
	}
	if !applied {
		return upstreamErr
	}
	s.tokenProvider.blockAccountScheduling(owner, "token_revoked")
	s.tokenProvider.evictAccessToken(ctx, owner)
	upstreamErr.Metadata["account_error_id"] = strconv.FormatInt(owner.ID, 10)
	return upstreamErr
}
