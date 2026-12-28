package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

// probeAuthorization 只返回实际探测的凭据快照和结论，不写入账号状态。
func (s *OpenAIQuotaService) probeAuthorization(ctx context.Context, account *domain.Account) (*domain.Account, string, error) {
	if s == nil || account == nil || !account.IsOpenAIOAuth() || account.IsShadow() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAIPersonalAccessToken() {
		return account, "unsupported_account", errors.New("unsupported authorization candidate")
	}
	url := chatGPTUsageURL
	headers := map[string]string{"Accept": "application/json"}
	siwc := account.IsOpenAISIWC()
	if siwc {
		if s.tokenProvider == nil || s.httpUpstream == nil {
			return account, "verification_unavailable", errors.New("SIWC probe transport unavailable")
		}
		token, err := s.tokenProvider.GetAccessToken(ctx, account)
		if err != nil || strings.TrimSpace(token) == "" {
			return s.guardRefreshFailure(ctx, account, err)
		}
		// 预刷新或缓存可能返回新令牌。只对发出请求的那一版凭据交接失败。
		if token != account.GetOpenAIAccessToken() {
			owner, err := s.tokenProvider.cachedTokenOwner(ctx, account, token)
			if err != nil {
				return account, "verification_unavailable", errors.New("SIWC probe credentials changed")
			}
			account = owner
		}
		url = sharedopenai.SIWCResource + "/models"
		headers["User-Agent"] = "Sub2API"
		headers["Authorization"] = "Bearer " + token
	} else {
		token := strings.TrimSpace(account.GetOpenAIAccessToken())
		if err := ValidateOpenAIOAuthRequestPrincipal(account, token); err != nil {
			return account, "identity_mismatch", nil
		}
		workspace := strings.TrimSpace(account.GetCredential("chatgpt_account_id"))
		if token == "" || workspace == "" {
			return account, "candidate_rejected", nil
		}
		headers["Authorization"] = "Bearer " + token
		headers["ChatGPT-Account-Id"] = workspace
	}

	status, replyHeaders, body, err := s.doCodexQuotaHTTP(ctx, account, http.MethodGet, url, headers, nil)
	switch {
	case err != nil:
		return account, "verification_unavailable", errors.New("authorization probe transport unavailable")
	case siwc && gatewayprotocol.IsSIWCUsageLimitError(body):
		return account, domain.AccountPauseSourceSIWCUsageLimit, nil
	case gatewayprotocol.IsOpenAIWorkspaceDeactivatedError(status, body):
		return account, "workspace_deactivated", nil
	case gatewayprotocol.IsOpenAIWorkspaceIPResponse(status, body):
		return account, "additional_verification", nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		if reason := gatewayprotocol.OpenAIGuardRejectionReason(gatewayprotocol.ExtractUpstreamErrorCode(body)); reason != "" {
			return account, reason, nil
		}
		if status == http.StatusUnauthorized {
			return account, "authentication_failed", nil
		}
		return account, "additional_verification", nil
	case status != http.StatusOK:
		return account, "verification_unavailable", gatewayprotocol.OpenAIAuthenticatedError(
			http.StatusBadGateway, "OPENAI_AUTH_PROBE_FAILED", "authorization probe unavailable", status, replyHeaders, body)
	}

	if siwc {
		if !validSIWCModelCatalog(body) {
			return account, "verification_unavailable", errors.New("invalid SIWC model catalog")
		}
	} else {
		var response map[string]json.RawMessage
		if json.Unmarshal(body, &response) != nil || response == nil {
			return account, "verification_unavailable", errors.New("invalid authorization probe response")
		}
		if _, hasPlan := response["plan_type"]; !hasPlan {
			if _, hasLimit := response["rate_limit"]; !hasLimit {
				return account, "verification_unavailable", errors.New("incomplete authorization probe response")
			}
		}
	}
	return account, "no_issue", nil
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

// SIWC 的预刷新可能只返回旧令牌过期。仅依据同一授权已落库的拒绝结果交接。
func (s *OpenAIQuotaService) rejectedSIWCGrant(ctx context.Context, account *domain.Account) (*domain.Account, string) {
	if s.accountRepo == nil || ctx.Err() != nil || account.GetOpenAIRefreshToken() == "" {
		return nil, ""
	}
	current, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil || ValidateOpenAIOAuthRefreshPrincipal(account, current) != nil ||
		current.GetOpenAIRefreshToken() != account.GetOpenAIRefreshToken() {
		return nil, ""
	}
	journal, err := readSIWCRefreshJournal(current)
	if err != nil || journal == nil || journal.State != "terminal" || journal.Receipt != "" ||
		journal.Fingerprint != siwcGrantFingerprint(current) || !siwcTerminalRefreshCode(journal.ErrorCode) {
		return nil, ""
	}
	if reason := gatewayprotocol.OpenAIGuardRejectionReason(journal.ErrorCode); reason != "" {
		return current, reason
	}
	if infraerrors.Reason(siwcPendingRefreshError(journal)) == "OPENAI_SIWC_REAUTH_REQUIRED" {
		return current, "refresh_failed"
	}
	return nil, ""
}

func (s *OpenAIQuotaService) guardRefreshFailure(ctx context.Context, account *domain.Account, err error) (*domain.Account, string, error) {
	if gatewayprotocol.IsOpenAIRefreshTemporary(err) {
		return account, "verification_unavailable", err
	}
	if account.IsOpenAISIWC() {
		if current, reason := s.rejectedSIWCGrant(ctx, account); current != nil {
			return current, reason, nil
		}
	} else {
		status, code := gatewayprotocol.OpenAIRefreshRejection(err)
		if reason := gatewayprotocol.OpenAIGuardRejectionReason(code); status >= 400 && status < 500 && reason != "" {
			return account, reason, nil
		}
		if gatewayprotocol.IsPermanentOAuthRefreshError(err) {
			return account, "refresh_failed", nil
		}
	}
	return account, "verification_unavailable", errors.New("token refresh not completed")
}

// InspectGuardAuthorization 仅对普通 401 刷新一次，重新读取落库后的凭据再验证。
func (s *OpenAIQuotaService) InspectGuardAuthorization(ctx context.Context, account *domain.Account) (*domain.Account, string, error) {
	observed, reason, err := s.probeAuthorization(ctx, account)
	if reason == "authentication_failed" && observed.GetOpenAIRefreshToken() != "" {
		if s.tokenProvider == nil {
			return observed, "verification_unavailable", errors.New("token refresher unavailable")
		}
		if err := s.tokenProvider.RefreshAfterUnauthorized(ctx, domain.SnapshotOAuthRefreshAccount(observed)); err != nil {
			return s.guardRefreshFailure(ctx, observed, err)
		}
		refreshed, readErr := s.accountRepo.GetByID(ctx, observed.ID)
		if readErr != nil || ValidateOpenAIOAuthRefreshPrincipal(observed, refreshed) != nil {
			return observed, "verification_unavailable", errors.New("refreshed account unavailable")
		}
		observed, reason, err = s.probeAuthorization(ctx, refreshed)
	}
	if reason == domain.AccountPauseSourceSIWCUsageLimit {
		err = gatewayprotocol.PauseSIWCUsageLimit(ctx, s.accountRepo, observed)
	}
	return observed, reason, err
}
