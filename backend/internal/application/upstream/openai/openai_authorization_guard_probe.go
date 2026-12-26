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
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// probeAuthorization checks one registered account through its business route.
// It never selects an account or changes stored tokens, quota state, error
// state, reset credits, or scheduling.
func (s *OpenAIQuotaService) probeAuthorization(ctx context.Context, account *domain.Account) (string, error) {
	if s == nil || account == nil || !account.IsOpenAIOAuth() || account.IsShadow() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAIPersonalAccessToken() {
		return "unsupported_account", errors.New("unsupported authorization candidate")
	}
	if account.IsOpenAISIWC() {
		return s.probeSIWCAuthorization(ctx, account)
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

var errSIWCProbeTokenUnavailable = errors.New("SIWC probe token unavailable")

// probeSIWCAuthorization checks the account's model catalog without generating
// inference or guessing a model available to the user's ChatGPT plan.
func (s *OpenAIQuotaService) probeSIWCAuthorization(ctx context.Context, account *domain.Account) (string, error) {
	if s == nil || s.tokenProvider == nil || s.httpUpstream == nil {
		return "verification_unavailable", errors.New("SIWC probe transport unavailable")
	}
	token, err := s.tokenProvider.GetAccessToken(ctx, account)
	if err != nil || strings.TrimSpace(token) == "" {
		return "verification_unavailable", errSIWCProbeTokenUnavailable
	}
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"User-Agent":    "Sub2API",
	}
	status, _, responseBody, requestErr := s.doCodexQuotaHTTP(ctx, account, http.MethodGet, sharedopenai.SIWCResource+"/models", headers, nil)
	if requestErr != nil {
		return "verification_unavailable", errors.New("SIWC probe transport unavailable")
	}
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_failed", nil
	case status == http.StatusForbidden:
		code := gatewayprotocol.ExtractUpstreamErrorCode(responseBody)
		if code == "account_deactivated" || code == "account_disabled" {
			return "account_disabled", nil
		}
		return "additional_verification", nil
	case status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return "verification_unavailable", errors.New("SIWC probe upstream unavailable")
	case status != http.StatusOK:
		return "verification_unavailable", errors.New("SIWC probe rejected")
	}
	if !validSIWCModelCatalog(responseBody) {
		return "verification_unavailable", errors.New("invalid SIWC model catalog")
	}
	return "no_issue", nil
}

// 兼容公开模型列表与已有的 models/slug 格式。空目录或代理错误页缺乏
// 验证授权的证据，不能据此触发重登或把账号恢复为正常。
func validSIWCModelCatalog(body []byte) bool {
	type entry struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	}
	var catalog struct {
		Object string           `json:"object"`
		Error  *json.RawMessage `json:"error"`
		Data   []entry          `json:"data"`
		Models []entry          `json:"models"`
	}
	if json.Unmarshal(body, &catalog) != nil || catalog.Error != nil || (catalog.Object != "" && catalog.Object != "list") {
		return false
	}
	for _, model := range catalog.Data {
		if modelcatalog.ValidID(model.ID) {
			return true
		}
	}
	for _, model := range catalog.Models {
		if modelcatalog.ValidID(model.Slug) || modelcatalog.ValidID(model.ID) {
			return true
		}
	}
	return false
}

// 预刷新失败时，GetAccessToken 可能只返回旧 access token 已过期。
// 仅凭同一授权已落库的明确失效记录交接，避免误用旧快照或重发刷新请求。
func (s *OpenAIQuotaService) rejectedSIWCGrant(ctx context.Context, account *domain.Account) *domain.Account {
	if s.accountRepo == nil || ctx.Err() != nil || account.GetOpenAIRefreshToken() == "" {
		return nil
	}
	current, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil || ValidateOpenAIOAuthRefreshPrincipal(account, current) != nil ||
		current.GetOpenAIRefreshToken() != account.GetOpenAIRefreshToken() {
		return nil
	}
	journal, err := readSIWCRefreshJournal(current)
	if err != nil || journal == nil || journal.State != "terminal" || journal.Receipt != "" ||
		journal.Fingerprint != siwcGrantFingerprint(current) || !siwcTerminalRefreshCode(journal.ErrorCode) ||
		infraerrors.Reason(siwcPendingRefreshError(journal)) != "OPENAI_SIWC_REAUTH_REQUIRED" {
		return nil
	}
	return current
}

// InspectGuardAuthorization preserves the normal refresh path. SIWC may have
// already persisted a rejected refresh before the catalog request was sent.
func (s *OpenAIQuotaService) InspectGuardAuthorization(ctx context.Context, account *domain.Account) (*domain.Account, string, error) {
	reason, err := s.probeAuthorization(ctx, account)
	if errors.Is(err, errSIWCProbeTokenUnavailable) {
		if rejected := s.rejectedSIWCGrant(ctx, account); rejected != nil {
			return rejected, "refresh_failed", nil
		}
	}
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
			if account.IsOpenAISIWC() {
				return refreshAccount, "refresh_failed", nil
			}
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
