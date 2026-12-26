package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/accounttransport"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	openaiutil "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

const openAIUsageBaseURL = "https://chatgpt.com/backend-api"

type usageExpectedOwnerKey struct{}

func validateUsageOwner(ctx context.Context, current *domain.Account) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	expected, _ := ctx.Value(usageExpectedOwnerKey{}).(*domain.Account)
	if expected == nil {
		return nil
	}
	if ValidateOpenAIOAuthRefreshPrincipal(expected, current) != nil ||
		!strings.EqualFold(gatewayprotocol.OpenAIQuotaWorkspaceID(expected), gatewayprotocol.OpenAIQuotaWorkspaceID(current)) ||
		strings.TrimSpace(expected.GetChatGPTUserID()) != strings.TrimSpace(current.GetChatGPTUserID()) {
		return infraerrors.Conflict("OPENAI_USAGE_ACCOUNT_CHANGED", "OpenAI usage account changed during the query")
	}
	return nil
}

func quotaWorkspaceID(account *domain.Account) string {
	if account == nil {
		return ""
	}
	if id := strings.TrimSpace(account.GetChatGPTAccountID()); id != "" {
		return id
	}
	// Legacy quota-only imports persisted the organization id.
	return strings.TrimSpace(account.GetOpenAIOrganizationID())
}

// quotaWorkspaceIDForToken resolves the principal from the current bearer when
// an older SIWC row has no persisted chatgpt_account_id. The access token is
// already obtained through the shared refresh coordinator, so using its
// OpenAI-auth claim keeps quota requests bound to the rotated credential
// instead of forcing a re-authorization for recoverable legacy rows.
func quotaWorkspaceIDForToken(account *domain.Account, accessToken string) string {
	// SIWC refreshes can rotate the workspace principal while keeping the same
	// account row. The bearer and its refreshed id_token are the current
	// credential authority; prefer them before the persisted legacy value.
	if account != nil && account.IsOpenAISIWC() {
		if id := openAIAuthAccountIDFromToken(accessToken); id != "" {
			return id
		}
		if id := openAIAuthAccountIDFromToken(account.GetCredential("id_token")); id != "" {
			return id
		}
	}
	if account != nil {
		if id := strings.TrimSpace(account.GetChatGPTAccountID()); id != "" {
			return id
		}
	}
	if id := openAIAuthAccountIDFromToken(accessToken); id != "" {
		return id
	}
	if account != nil {
		if id := openAIAuthAccountIDFromToken(account.GetCredential("id_token")); id != "" {
			return id
		}
	}
	return quotaWorkspaceID(account)
}

func openAIAuthAccountIDFromToken(token string) string {
	claims, err := openaiutil.DecodeIDToken(strings.TrimSpace(token))
	if err != nil || claims == nil || claims.OpenAIAuth == nil {
		return ""
	}
	return strings.TrimSpace(claims.OpenAIAuth.ChatGPTAccountID)
}

// These read-only usage resources use the same credentials, proxy, IPv6 route
// and TLS policy as quota queries. Never accept an upstream URL from the UI.
func (s *OpenAIQuotaService) usageHTTP(ctx context.Context, accountID int64, method, path string, query url.Values, body any) (int, http.Header, []byte, error) {
	var route platformegress.Route
	token, principal, proxyURL, fedRAMP, err := s.prepareUpstreamCall(ctx, accountID, &route)
	if err != nil {
		return 0, nil, nil, err
	}
	headers, _, err := s.buildCodexQuotaHeaders(ctx, accountID, token, principal, fedRAMP)
	if err != nil {
		return 0, nil, nil, err
	}
	headers["OAI-App-Brand"] = "codex"
	headers["x-openai-codex-pricing-chooser"] = "1"
	headers["x-openai-codex-usage-categories"] = "1"
	if strings.Contains(path, "monthly-usage") {
		headers["Cache-Control"], headers["Pragma"] = "no-store", "no-cache"
	}
	if path == "/codex/notification/subscriptions" {
		headers["X-OpenAI-Codex-Initial-Snapshot"] = "usage"
	}
	target := openAIUsageBaseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
	}
	if appsettings.CLevelTransportSimulationEnabledForPresence(s.settingsAvailable) && s.httpUpstream != nil {
		account, err := s.quotaCredentialAccount(ctx, accountID)
		if err != nil {
			return 0, nil, nil, err
		}
		return s.doCodexQuotaHTTP(ctx, account, method, target, headers, payload)
	}
	callCtx, cancel := context.WithTimeout(accounttransport.WithEgressRouteContext(ctx, route, s.cfg), openaiQuotaUpstreamTimeout)
	defer cancel()
	client, err := s.privacyClientFactory(callCtx, proxyURL)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("usage transport unavailable")
	}
	request := client.R().SetContext(callCtx).SetHeaders(headers)
	if body != nil {
		request.SetBodyJsonBytes(payload)
	}
	if err := callCtx.Err(); err != nil {
		return 0, nil, nil, err
	}
	resp, err := request.Send(method, target)
	if err != nil {
		// Discovery replies and WS errors can contain signed URLs. Do not expose
		// raw transport errors, upstream response bodies or URLs to the browser.
		return 0, nil, nil, fmt.Errorf("usage request failed")
	}
	if int64(len(resp.Bytes())) > openAICodexAuxiliaryBodyLimit {
		return 0, nil, nil, fmt.Errorf("usage response exceeds the size limit")
	}
	return resp.StatusCode, resp.Header.Clone(), resp.Bytes(), nil
}
