package openai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/accounttransport"
	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/maputil"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/tlsfingerprint"
	req "github.com/imroc/req/v3"
	"golang.org/x/sync/singleflight"
)

// ErrSparkShadowResetNotSupported is returned when ResetCredit is called on a
// spark shadow account. Shadow accounts do not hold credentials of their own;
// the caller must reset the parent account directly. It is a structured
// infraerrors value so the handler maps it to 409 Conflict (not a bare 500);
// errors.Is still matches it by identity since ResetCredit returns this var.
var ErrSparkShadowResetNotSupported = infraerrors.New(http.StatusConflict, "SPARK_SHADOW_RESET_NOT_SUPPORTED", "spark shadow account does not support credit reset; reset the parent account")

// Endpoints used by the OpenAI/ChatGPT/Codex quota query and reset feature.
const (
	chatGPTUsageURL = "https://chatgpt.com/backend-api/wham/usage"
	// Codex App Server's account/usage/read is backed by this WHAM profile
	// resource for ChatGPT auth; it returns the same summary/daily buckets.
	chatGPTTokenUsageProfileURL = "https://chatgpt.com/backend-api/wham/profiles/me"
	chatGPTRateLimitCreditsURL  = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"
	chatGPTRateLimitResetURL    = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume"
	openaiQuotaUpstreamTimeout  = 20 * time.Second
	openaiQuotaCodexBeta        = "codex-1"
	openaiQuotaCodexOriginator  = "Codex Desktop"
	openaiQuotaCodexLanguageTag = "zh-CN"
	openaiQuotaSecFetchSite     = "none"
	openaiQuotaSecFetchMode     = "no-cors"
	openaiQuotaSecFetchDest     = "empty"
)

// OpenAIQuotaService queries and consumes ChatGPT/Codex rate-limit reset credits
// for OpenAI OAuth accounts. It reuses the privacy client factory so all calls
// flow through the impersonated HTTP client (Cloudflare-friendly TLS fingerprint).
type OpenAIQuotaService struct {
	accountRepo          ports.AccountRepository
	proxyRepo            ports.ProxyRepository
	tokenProvider        *OpenAITokenProvider
	authFailureMu        sync.RWMutex
	authFailureSink      ports.OpenAIAuthorizationFailureSink
	privacyClientFactory gatewayprotocol.PrivacyClientFactory
	httpUpstream         ports.HTTPUpstream
	tlsFPProfileService  OpenAIQuotaTLSProfileResolver
	settingsAvailable    bool
	agentIdentityTaskMu  sync.Mutex
	agentIdentityWS      ports.AgentIdentityWSConnectionInvalidator
	cfg                  *config.Config
	usagePushMu          sync.Mutex
	usagePushStreams     map[int64]*openAIUsagePushStream
	usageDetailsMu       sync.Mutex
	usageDetailsCache    map[string]openAIUsageDetailsCacheEntry
	usageDetailsFlight   singleflight.Group
	usagePushDialer      openaiws.OpenAIWSClientDialer
	usageSyncManaged     atomic.Bool
}

// SetHTTPUpstream attaches the account-scoped Codex transport used by the C
// level. The legacy constructor remains compatible with focused tests.
func (s *OpenAIQuotaService) SetHTTPUpstream(upstream ports.HTTPUpstream, tlsProfileService OpenAIQuotaTLSProfileResolver) {
	if s != nil {
		s.httpUpstream = upstream
		s.tlsFPProfileService = nilcontract.Normalize(tlsProfileService)
	}
}

func (s *OpenAIQuotaService) SetCodexSimulationSettingService(settingService *appsettings.SettingService) {
	if s != nil {
		s.settingsAvailable = settingService != nil
	}
}

// NewOpenAIQuotaService constructs a quota service. token provider is required —
// it ensures we always invoke upstream with a valid (refreshed-if-needed)
// access_token, sharing the same refresh/locking machinery used by the gateway.
func NewOpenAIQuotaService(
	accountRepo ports.AccountRepository,
	proxyRepo ports.ProxyRepository,
	tokenProvider *OpenAITokenProvider,
	privacyClientFactory gatewayprotocol.PrivacyClientFactory,
	configs ...*config.Config,
) *OpenAIQuotaService {
	service := &OpenAIQuotaService{
		accountRepo:          accountRepo,
		proxyRepo:            proxyRepo,
		tokenProvider:        tokenProvider,
		privacyClientFactory: privacyClientFactory,
	}
	if len(configs) > 0 {
		service.cfg = configs[0]
	}
	return service
}

// QueryUsage fetches the latest rate-limit/usage snapshot for the given OpenAI
// OAuth account. Returns infraerrors so the handler layer can map them to
// stable error codes / HTTP statuses.
func (s *OpenAIQuotaService) QueryUsage(ctx context.Context, accountID int64) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	if s != nil && appsettings.CLevelTransportSimulationEnabledForPresence(s.settingsAvailable) && s.httpUpstream != nil {
		return s.queryUsageWithAccountTransport(ctx, accountID, true)
	}
	return s.queryUsage(ctx, accountID, false, true, false)
}

// IsQuotaLimitReached performs the narrow live check used before an optional
// failure-circuit shutdown. It skips reset-credit and token-activity requests
// because neither is needed to decide whether the main Codex limit was reached.
func (s *OpenAIQuotaService) IsQuotaLimitReached(ctx context.Context, accountID int64) (bool, error) {
	limited, _, err := s.QueryQuotaStatus(ctx, accountID)
	return limited, err
}

// QueryQuotaStatus returns the main Codex limit decision and its latest active
// reset boundary from one narrow upstream request.
func (s *OpenAIQuotaService) QueryQuotaStatus(ctx context.Context, accountID int64) (bool, *time.Time, error) {
	if s == nil {
		return false, nil, fmt.Errorf("openai quota service is unavailable")
	}
	usage, err := s.queryQuotaWindows(ctx, accountID)
	if err != nil {
		return false, nil, err
	}
	return gatewayprotocol.IsOpenAIQuotaUsageLimitReached(usage), openAIQuotaUsageMainResetAt(usage, time.Now()), nil
}

func (s *OpenAIQuotaService) queryQuotaWindows(ctx context.Context, accountID int64) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	if appsettings.CLevelTransportSimulationEnabledForPresence(s.settingsAvailable) && s.httpUpstream != nil {
		return s.queryUsageWithAccountTransport(ctx, accountID, false)
	}
	return s.queryUsage(ctx, accountID, false, false, false)
}

// QueryUsageWithServerUsage performs the same quota query and additionally
// reads the server-side ChatGPT token activity summary. It is kept separate
// from QueryUsage so background Spark/shadow refreshes do not incur an extra
// profile request unless an administrator explicitly queries the quota card.
func (s *OpenAIQuotaService) QueryUsageWithServerUsage(ctx context.Context, accountID int64) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	return s.queryUsage(ctx, accountID, true, true, false)
}

func (s *OpenAIQuotaService) queryUsage(ctx context.Context, accountID int64, includeServerUsage, includeResetCredits, refresh bool) (*gatewayprotocol.OpenAIQuotaUsage, error) {
	var route platformegress.Route
	accessToken, chatGPTAccountID, proxyURL, fedRAMP, err := s.prepareUpstreamCall(ctx, accountID, &route)
	if err != nil {
		return nil, err
	}

	ctx = accounttransport.WithEgressRouteContext(ctx, route, s.cfg)
	client, err := s.privacyClientFactory(ctx, proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_CLIENT_ERROR", "failed to build upstream client: %v", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, openaiQuotaUpstreamTimeout)
	defer cancel()
	owner, err := s.quotaCredentialAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	agentIdentity := owner.IsOpenAIAgentIdentity()

	var payload gatewayprotocol.OpenAIQuotaUsage
	for recovered := false; ; {
		quotaHeaders, expectedTaskID, headerErr := s.buildCodexQuotaHeaders(callCtx, accountID, accessToken, chatGPTAccountID, fedRAMP)
		if headerErr != nil {
			return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_AUTH_FAILED", "failed to build upstream authentication: %v", headerErr)
		}
		started := time.Now().UTC()
		resp, err := client.R().
			SetContext(callCtx).
			SetHeaders(quotaHeaders).
			SetSuccessResult(&payload).
			Get(chatGPTUsageURL)
		if err != nil {
			return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_REQUEST_FAILED", "upstream request failed: %v", err)
		}
		if !resp.IsSuccessState() {
			if agentIdentity && !recovered && IsAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, []byte(resp.String())) {
				recovered = true
				if err := s.recoverAgentIdentityTask(ctx, accountID, expectedTaskID); err != nil {
					return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_AUTH_FAILED", "agent identity task recovery failed: %v", err)
				}
				continue
			}
			status := resp.StatusCode
			return nil, s.quotaQueryError(ctx, refresh, owner, accessToken, status, resp.Header, resp.Bytes())
		}
		payload.ObservedAt = started
		break
	}

	payload.FetchedAt = payload.ObservedAt.Unix()
	payload.SnapshotTarget = gatewayprotocol.NewOpenAIUsageSnapshotTarget(accountID, owner)
	if includeResetCredits {
		details := s.queryResetCreditDetails(callCtx, client, accessToken, chatGPTAccountID, fedRAMP, accountID)
		if details != nil {
			hasDetailCount := details.AvailableCount != nil
			if payload.RateLimitResetCredits == nil {
				payload.RateLimitResetCredits = &gatewayprotocol.OpenAIRateLimitResetCredits{}
			}
			if details.CreditListPresent {
				payload.RateLimitResetCredits.Credits = details.Credits
			}
			switch {
			case hasDetailCount:
				payload.RateLimitResetCredits.AvailableCount = *details.AvailableCount
			case details.CreditListPresent:
				payload.RateLimitResetCredits.AvailableCount = details.AvailableCreditCount
			}
		}
	}
	if includeServerUsage {
		serverUsage, usageErr := s.queryServerTokenUsage(
			callCtx, client, accessToken, chatGPTAccountID, fedRAMP, accountID,
		)
		if usageErr != nil {
			// Server token activity is an additive display surface. A temporary
			// profile failure must not hide otherwise valid rate-limit buckets.
			slog.Warn("openai_server_token_usage_query_failed", "account_id", accountID, "error", usageErr)
		} else if hasOpenAIServerTokenUsage(serverUsage) {
			enrichServerTokenUsageResetCycle(serverUsage, &payload, time.Now().UTC())
			payload.ServerTokenUsage = serverUsage
		}
	}
	return &payload, nil
}

func hasOpenAIServerTokenUsage(usage *gatewayprotocol.OpenAIServerTokenUsage) bool {
	if usage == nil {
		return false
	}
	summary := usage.Summary
	return summary.LifetimeTokens != nil ||
		summary.PeakDailyTokens != nil ||
		summary.LongestRunningTurnSeconds != nil ||
		summary.CurrentStreakDays != nil ||
		summary.LongestStreakDays != nil ||
		len(usage.DailyUsageBuckets) > 0
}

func (s *OpenAIQuotaService) queryServerTokenUsage(
	ctx context.Context,
	client *req.Client,
	accessToken, chatGPTAccountID string,
	fedRAMP bool,
	accountID int64,
) (*gatewayprotocol.OpenAIServerTokenUsage, error) {
	if client == nil {
		return nil, fmt.Errorf("upstream client is unavailable")
	}
	agentIdentity := s.isAgentIdentityAccount(ctx, accountID)
	var payload gatewayprotocol.OpenAIServerTokenUsage
	for recovered := false; ; {
		headers, expectedTaskID, headerErr := s.buildCodexQuotaHeaders(ctx, accountID, accessToken, chatGPTAccountID, fedRAMP)
		if headerErr != nil {
			return nil, fmt.Errorf("build authentication: %w", headerErr)
		}
		resp, err := client.R().
			SetContext(ctx).
			SetHeaders(headers).
			SetSuccessResult(&payload).
			Get(chatGPTTokenUsageProfileURL)
		if err != nil {
			return nil, fmt.Errorf("request failed: %w", err)
		}
		if resp.IsSuccessState() {
			return &payload, nil
		}
		if agentIdentity && !recovered && IsAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, []byte(resp.String())) {
			recovered = true
			if err := s.recoverAgentIdentityTask(ctx, accountID, expectedTaskID); err != nil {
				return nil, fmt.Errorf("agent identity recovery failed: %w", err)
			}
			continue
		}
		return nil, fmt.Errorf("upstream returned %d", resp.StatusCode)
	}
}

func (s *OpenAIQuotaService) queryResetCreditDetails(ctx context.Context, client *req.Client, accessToken, chatGPTAccountID string, fedRAMP bool, accountID int64) *openAIRateLimitResetCreditDetails {
	quotaHeaders, _, headerErr := s.buildCodexQuotaHeaders(ctx, accountID, accessToken, chatGPTAccountID, fedRAMP)
	if headerErr != nil {
		slog.Warn("openai_quota_reset_credit_details_auth_failed", "account_id", accountID, "error", headerErr)
		return nil
	}
	resp, err := client.R().
		SetContext(ctx).
		SetHeaders(quotaHeaders).
		Get(chatGPTRateLimitCreditsURL)
	if err != nil {
		slog.Warn("openai_quota_reset_credit_details_failed", "account_id", accountID, "error", err)
		return nil
	}
	if !resp.IsSuccessState() {
		slog.Warn("openai_quota_reset_credit_details_failed", "account_id", accountID, "status", resp.StatusCode)
		return nil
	}

	details, err := ParseOpenAIRateLimitResetCreditDetails(resp.Bytes())
	if err != nil {
		slog.Warn("openai_quota_reset_credit_details_parse_failed", "account_id", accountID, "error", err)
		if details.AvailableCount == nil {
			return nil
		}
	}
	if details.AvailableCount == nil && !details.CreditListPresent {
		return nil
	}
	captureAutoResetCandidates(ctx, &details)
	return &details
}

// ResetCredit consumes one rate_limit_reset_credit for the given OpenAI account.
// The redeem_request_id is auto-generated (uuid-like) — upstream uses it for
// idempotency. Returns the consumed credit metadata so the UI can refresh.
func (s *OpenAIQuotaService) ResetCredit(ctx context.Context, accountID int64) (*domain.OpenAIQuotaResetResult, error) {
	return s.resetCredit(ctx, accountID, "", "")
}

func (s *OpenAIQuotaService) ResetCreditTargeted(ctx context.Context, accountID int64, creditID, redeemRequestID string) (*domain.OpenAIQuotaResetResult, error) {
	if strings.TrimSpace(creditID) == "" || strings.TrimSpace(redeemRequestID) == "" {
		return nil, infraerrors.BadRequest("OPENAI_QUOTA_TARGETED_RESET_INVALID", "credit_id and redeem_request_id are required")
	}
	return s.resetCredit(ctx, accountID, creditID, redeemRequestID)
}

// A targeted redemption belongs to the automatic worker. Check current
// consent after preparing credentials, including after any task recovery.
func (s *OpenAIQuotaService) checkAutoResetConsent(ctx context.Context, accountID int64) error {
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("recheck automatic reset configuration: %w", err)
	}
	if account == nil || account.ID != accountID || !domain.ResolveOpenAIAutoResetCreditConfig(account).Enabled || !account.IsActive() || !account.Schedulable {
		return infraerrors.Conflict("OPENAI_AUTO_RESET_DISABLED", "automatic credit reset is no longer enabled for this account")
	}
	return nil
}

func (s *OpenAIQuotaService) resetCredit(ctx context.Context, accountID int64, creditID, redeemRequestID string) (*domain.OpenAIQuotaResetResult, error) {
	// Shadow guard: resetting credits via a shadow account would silently
	// operate on the parent's quota; that is surprising and unwanted. Callers
	// must reset the parent account directly.
	//
	// Fail-closed: if the account cannot be loaded (transient DB error), we
	// must NOT fall through to prepareUpstreamCall. That function resolves a
	// shadow to its parent and would perform a parent-level reset — exactly
	// what this guard must prevent. Return the load error instead.
	if s.accountRepo != nil {
		acc, loadErr := s.accountRepo.GetByID(ctx, accountID)
		if loadErr != nil {
			return nil, infraerrors.Newf(http.StatusNotFound, "OPENAI_QUOTA_ACCOUNT_NOT_FOUND", "account not found: %v", loadErr)
		}
		if acc == nil {
			return nil, infraerrors.New(http.StatusNotFound, "OPENAI_QUOTA_ACCOUNT_NOT_FOUND", "account not found")
		}
		if acc.IsShadow() {
			return nil, ErrSparkShadowResetNotSupported
		}
	}
	if s != nil && appsettings.CLevelTransportSimulationEnabledForPresence(s.settingsAvailable) && s.httpUpstream != nil {
		return s.resetCreditWithAccountTransport(ctx, accountID, creditID, redeemRequestID)
	}

	var route platformegress.Route
	accessToken, chatGPTAccountID, proxyURL, fedRAMP, err := s.prepareUpstreamCall(ctx, accountID, &route)
	if err != nil {
		return nil, err
	}

	if redeemRequestID == "" {
		redeemRequestID, err = generateRedeemRequestID()
		if err != nil {
			return nil, infraerrors.Newf(http.StatusInternalServerError, "OPENAI_QUOTA_REDEEM_ID_FAILED", "failed to generate redeem id: %v", err)
		}
	}

	ctx = accounttransport.WithEgressRouteContext(ctx, route, s.cfg)
	client, err := s.privacyClientFactory(ctx, proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_CLIENT_ERROR", "failed to build upstream client: %v", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, openaiQuotaUpstreamTimeout)
	defer cancel()
	agentIdentity := s.isAgentIdentityAccount(ctx, accountID)

	requestBody := map[string]string{"redeem_request_id": redeemRequestID, "credit_id": creditID}
	if creditID == "" {
		lookupCtx, cancelLookup := context.WithTimeout(callCtx, openAIManualResetCreditLookupTimeout)
		details := s.queryResetCreditDetails(lookupCtx, client, accessToken, chatGPTAccountID, fedRAMP, accountID)
		cancelLookup()
		requestBody = OpenAIManualResetCreditBody(redeemRequestID, details, time.Now())
	}

	var payload domain.OpenAIQuotaResetResult
	for recovered := false; ; {
		headers, expectedTaskID, headerErr := s.buildCodexQuotaHeaders(callCtx, accountID, accessToken, chatGPTAccountID, fedRAMP)
		if headerErr != nil {
			return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_AUTH_FAILED", "failed to build upstream authentication: %v", headerErr)
		}
		if creditID != "" {
			if err := s.checkAutoResetConsent(callCtx, accountID); err != nil {
				return nil, err
			}
		}
		headers["content-type"] = "application/json"
		resp, err := client.R().
			SetContext(callCtx).
			SetHeaders(headers).
			SetBody(requestBody).
			SetSuccessResult(&payload).
			Post(chatGPTRateLimitResetURL)
		if err != nil {
			return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_RESET_REQUEST_FAILED", "upstream request failed: %v", err)
		}
		if !resp.IsSuccessState() {
			if agentIdentity && !recovered && IsAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, []byte(resp.String())) {
				recovered = true
				if err := s.recoverAgentIdentityTask(ctx, accountID, expectedTaskID); err != nil {
					return nil, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_AUTH_FAILED", "agent identity task recovery failed: %v", err)
				}
				continue
			}
			status := resp.StatusCode
			return nil, gatewayprotocol.OpenAIAuthenticatedError(gatewayprotocol.MapUpstreamStatus(status), "OPENAI_QUOTA_RESET_UPSTREAM_ERROR", "quota reset failed", status, resp.Header, resp.Bytes())
		}
		break
	}

	slog.Info("openai_quota_reset_success",
		"account_id", accountID,
		"code", payload.Code,
		"windows_reset", payload.WindowsReset,
	)
	return &payload, nil
}

// prepareUpstreamCall loads the account, validates it, obtains a fresh access
// token via the shared TokenProvider, and resolves the chatgpt-account-id and
// proxy URL. Centralized so QueryUsage / ResetCredit share validation.
func (s *OpenAIQuotaService) prepareUpstreamCall(ctx context.Context, accountID int64, route *platformegress.Route) (accessToken, chatGPTAccountID, proxyURL string, fedRAMP bool, err error) {
	if s == nil || s.accountRepo == nil || s.privacyClientFactory == nil {
		return "", "", "", false, infraerrors.New(http.StatusInternalServerError, "OPENAI_QUOTA_NOT_CONFIGURED", "openai quota service is not configured")
	}

	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return "", "", "", false, infraerrors.Newf(http.StatusNotFound, "OPENAI_QUOTA_ACCOUNT_NOT_FOUND", "account not found: %v", err)
	}
	if account == nil {
		return "", "", "", false, infraerrors.New(http.StatusNotFound, "OPENAI_QUOTA_ACCOUNT_NOT_FOUND", "account not found")
	}
	if account.Platform != domain.PlatformOpenAI {
		return "", "", "", false, infraerrors.New(http.StatusBadRequest, "OPENAI_QUOTA_INVALID_PLATFORM", "account is not an OpenAI account")
	}
	if account.Type != domain.AccountTypeOAuth {
		return "", "", "", false, infraerrors.New(http.StatusBadRequest, "OPENAI_QUOTA_INVALID_TYPE", "account is not an OAuth account")
	}

	// Spark shadow accounts do not hold their own credentials; resolve to the
	// parent account so that chatgpt_account_id / access_token / proxy all come
	// from the parent. This must happen BEFORE the chatgpt_account_id check.
	if account.IsShadow() {
		resolved, rerr := gatewayprotocol.ResolveCredentialAccount(ctx, s.accountRepo, account)
		if rerr != nil {
			return "", "", "", false, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_SHADOW_RESOLVE_FAILED", "failed to resolve shadow account: %v", rerr)
		}
		account = resolved
	}

	if err := validateUsageOwner(ctx, account); err != nil {
		return "", "", "", false, err
	}
	if quotaWorkspaceID(account) == "" && !account.IsOpenAISIWC() {
		return "", "", "", false, infraerrors.New(http.StatusBadRequest, "OPENAI_QUOTA_MISSING_ACCOUNT_ID", "chatgpt_account_id is missing; please re-authorize this account")
	}

	if !account.IsOpenAIAgentIdentity() {
		if s.tokenProvider == nil {
			return "", "", "", false, infraerrors.New(http.StatusInternalServerError, "OPENAI_QUOTA_NOT_CONFIGURED", "openai quota token provider is not configured")
		}
		accessToken, err = s.tokenProvider.GetAccessToken(ctx, account)
		if err != nil {
			if status, _ := gatewayprotocol.OpenAIRefreshRejection(err); status != 0 {
				return "", "", "", false, infraerrors.New(http.StatusBadGateway, "OPENAI_QUOTA_TOKEN_UNAVAILABLE",
					"failed to acquire access token").WithMetadata(infraerrors.FromError(err).Metadata)
			}
			return "", "", "", false, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_TOKEN_UNAVAILABLE", "failed to acquire access token: %v", err)
		}
		if strings.TrimSpace(accessToken) == "" {
			return "", "", "", false, infraerrors.New(http.StatusBadGateway, "OPENAI_QUOTA_TOKEN_UNAVAILABLE", "access token is empty")
		}
	}
	// SIWC accounts created before claim rehydration may not have a persisted
	// chatgpt_account_id. Resolve it from the already refreshed bearer so those
	// accounts remain usable without a needless re-authorization.
	chatGPTAccountID = quotaWorkspaceIDForToken(account, accessToken)
	if chatGPTAccountID == "" && s.accountRepo != nil {
		// The refresh coordinator persists newly recovered SIWC claims on a
		// durable account snapshot. Reload only when the in-memory projection
		// still has no principal; normal quota requests stay single-read.
		latest, reloadErr := s.accountRepo.GetByID(ctx, account.ID)
		if reloadErr != nil {
			return "", "", "", false, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_ACCOUNT_STATE_UNAVAILABLE", "failed to reload account credentials: %v", reloadErr)
		}
		if latest != nil {
			account = latest
			chatGPTAccountID = quotaWorkspaceIDForToken(account, accessToken)
		}
	}
	// account.Proxy is eager-loaded by accountRepo.GetByID (see
	// repository.accountsToService), so we can read the proxy URL directly
	// instead of round-tripping the DB again. Fall back to proxyRepo only
	// when Proxy isn't pre-populated (defensive — e.g. callers that built
	// the Account by hand).
	if account.ProxyID != nil {
		switch {
		case account.Proxy != nil:
			proxyURL = account.Proxy.URL()
		case s.proxyRepo != nil:
			if proxy, perr := s.proxyRepo.GetByID(ctx, *account.ProxyID); perr == nil && proxy != nil {
				proxyURL = proxy.URL()
			}
		}
	}
	if chatGPTAccountID == "" && account.IsOpenAISIWC() {
		chatGPTAccountID = s.hydrateSIWCWorkspaceID(ctx, account, accessToken, proxyURL)
	}
	if chatGPTAccountID == "" {
		return "", "", "", false, infraerrors.New(http.StatusBadRequest, "OPENAI_QUOTA_MISSING_ACCOUNT_ID", "chatgpt_account_id is missing; please re-authorize this account")
	}
	// A rotated SIWC bearer is authoritative for the workspace principal. Keep
	// the durable row aligned when the token claim changed; opaque tokens still
	// retain the existing row and only hydrate when no principal is available.
	tokenWorkspaceID := openAIAuthAccountIDFromToken(accessToken)
	if tokenWorkspaceID == "" {
		tokenWorkspaceID = openAIAuthAccountIDFromToken(account.GetCredential("id_token"))
	}
	if account.IsOpenAISIWC() && (strings.TrimSpace(account.GetChatGPTAccountID()) == "" ||
		(tokenWorkspaceID != "" && !strings.EqualFold(strings.TrimSpace(account.GetChatGPTAccountID()), tokenWorkspaceID))) {
		if err := s.persistSIWCWorkspaceID(ctx, account, chatGPTAccountID); err != nil {
			return "", "", "", false, infraerrors.Newf(http.StatusBadGateway, "OPENAI_QUOTA_ACCOUNT_SYNC_FAILED", "failed to persist chatgpt_account_id: %v", err)
		}
	}
	fedRAMP = account.IsChatGPTAccountFedRAMP()
	if route != nil {
		*route = accounttransport.AccountEgressRoute(account, proxyURL)
	}

	return accessToken, chatGPTAccountID, proxyURL, fedRAMP, nil
}

// hydrateSIWCWorkspaceID resolves the workspace from ChatGPT's account-check
// response when a legacy SIWC row has no persisted chatgpt_account_id. SIWC
// access tokens are opaque, so account-check is the upstream source for the
// header value. Persist the recovered identity and return it immediately.
func (s *OpenAIQuotaService) hydrateSIWCWorkspaceID(ctx context.Context, account *domain.Account, accessToken, proxyURL string) string {
	if s == nil || account == nil || !account.IsOpenAISIWC() || strings.TrimSpace(accessToken) == "" {
		return ""
	}
	info := FetchChatGPTAccountInfo(ctx, s.privacyClientFactory, accessToken, proxyURL, siwcWorkspaceLookupOrgID(account, accessToken))
	if info == nil || strings.TrimSpace(info.AccountID) == "" {
		return ""
	}
	workspaceID := strings.TrimSpace(info.AccountID)
	if err := s.persistSIWCWorkspaceID(ctx, account, workspaceID); err != nil {
		slog.Warn("openai_siwc_workspace_persist_failed", "account_id", account.ID, "error", err)
	}
	return workspaceID
}

func siwcWorkspaceLookupOrgID(account *domain.Account, accessToken string) string {
	if account != nil {
		if orgID := strings.TrimSpace(account.GetOpenAIOrganizationID()); orgID != "" {
			return orgID
		}
	}
	if claims, err := openai.DecodeIDToken(strings.TrimSpace(accessToken)); err == nil && claims != nil && claims.OpenAIAuth != nil {
		return strings.TrimSpace(claims.OpenAIAuth.POID)
	}
	return ""
}

func (s *OpenAIQuotaService) persistSIWCWorkspaceID(ctx context.Context, account *domain.Account, workspaceID string) error {
	if s == nil || s.accountRepo == nil || account == nil {
		return fmt.Errorf("account repository is unavailable")
	}
	credentials := maputil.ShallowCopyMap(account.Credentials)
	credentials["chatgpt_account_id"] = strings.TrimSpace(workspaceID)
	if updater, ok := s.accountRepo.(ports.AccountCredentialsUpdater); ok {
		if err := updater.UpdateCredentials(ctx, account.ID, credentials); err != nil {
			return err
		}
	} else {
		updated := *account
		updated.Credentials = credentials
		if err := s.accountRepo.Update(ctx, &updated); err != nil {
			return err
		}
	}
	account.Credentials = credentials
	return nil
}

func (s *OpenAIQuotaService) recoverAgentIdentityTask(ctx context.Context, accountID int64, expectedTaskID string) error {
	if s == nil || s.accountRepo == nil {
		return fmt.Errorf("account repository is unavailable")
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return fmt.Errorf("account is unavailable")
	}
	if account.IsShadow() {
		account, err = gatewayprotocol.ResolveCredentialAccount(ctx, s.accountRepo, account)
		if err != nil || account == nil {
			return fmt.Errorf("credential account is unavailable")
		}
	}
	if !account.IsOpenAIAgentIdentity() {
		return nil
	}
	err = EnsureAgentIdentityTaskForAccount(ctx, s.accountRepo, s.agentIdentityWS, &s.agentIdentityTaskMu, account, expectedTaskID, s.cfg)
	if err != nil && ctx.Err() == nil {
		_ = SetOpenAIAgentIdentityAccountError(ctx, s.accountRepo, s.agentIdentityWS, account, "Agent Identity task recovery failed: "+err.Error())
	}
	return err
}

func (s *OpenAIQuotaService) isAgentIdentityAccount(ctx context.Context, accountID int64) bool {
	if s == nil || s.accountRepo == nil {
		return false
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return false
	}
	if account.IsShadow() {
		account, err = gatewayprotocol.ResolveCredentialAccount(ctx, s.accountRepo, account)
		if err != nil || account == nil {
			return false
		}
	}
	return account.IsOpenAIAgentIdentity()
}

func (s *OpenAIQuotaService) buildCodexQuotaHeaders(ctx context.Context, accountID int64, accessToken, chatGPTAccountID string, fedRAMP bool) (map[string]string, string, error) {
	headers := buildCodexCommonHeaders(accessToken, chatGPTAccountID, fedRAMP)
	if s == nil || s.accountRepo == nil {
		return headers, "", nil
	}
	account, err := s.quotaCredentialAccount(ctx, accountID)
	if err != nil {
		return nil, "", err
	}
	if !account.IsOpenAIOAuth() || !strings.EqualFold(quotaWorkspaceIDForToken(account, accessToken), chatGPTAccountID) ||
		account.IsOpenAIAgentIdentity() != (strings.TrimSpace(accessToken) == "") {
		return nil, "", NewOpenAIOAuthPrincipalChangedError()
	}
	if err := ValidateOpenAIOAuthRequestPrincipal(account, accessToken); err != nil {
		return nil, "", err
	}
	if account.IsOpenAISIWC() {
		// SIWC access tokens are issued for direct OpenAI access. WHAM still
		// expects the account principal and Codex quota headers, but the client
		// identity must match the SIWC agent instead of Codex Desktop. Keep the
		// common WHAM headers because they are part of the first-party quota
		// contract; only replace the client identity here.
		headers["user-agent"] = fmt.Sprintf("%s (%s; %s)", openai.SIWCAgentNameHint, runtime.GOOS, runtime.GOARCH)
	}
	if !account.IsOpenAIAgentIdentity() {
		return headers, "", nil
	}
	if err := EnsureAgentIdentityTaskForAccount(ctx, s.accountRepo, s.agentIdentityWS, &s.agentIdentityTaskMu, account, "", s.cfg); err != nil {
		if ctx.Err() == nil {
			_ = SetOpenAIAgentIdentityAccountError(ctx, s.accountRepo, s.agentIdentityWS, account, "Agent Identity authentication failed: "+err.Error())
		}
		return nil, "", err
	}
	key, err := AgentIdentityKeyFromAccount(account)
	if err != nil {
		if ctx.Err() == nil {
			_ = SetOpenAIAgentIdentityAccountError(ctx, s.accountRepo, s.agentIdentityWS, account, "Agent Identity authentication failed: "+err.Error())
		}
		return nil, "", err
	}
	assertion, err := BuildAgentAssertion(key, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			_ = SetOpenAIAgentIdentityAccountError(ctx, s.accountRepo, s.agentIdentityWS, account, "Agent Identity authentication failed: "+err.Error())
		}
		return nil, "", err
	}
	headers["authorization"] = assertion
	return headers, key.taskID, nil
}

// buildCodexCommonHeaders sets the request headers expected by the chatgpt.com
// backend so calls succeed past Cloudflare/WASM checks.
func buildCodexCommonHeaders(accessToken, chatGPTAccountID string, fedRAMP bool) map[string]string {
	headers := map[string]string{
		"authorization":      "Bearer " + accessToken,
		"chatgpt-account-id": chatGPTAccountID,
		"openai-beta":        openaiQuotaCodexBeta,
		"oai-language":       openaiQuotaCodexLanguageTag,
		"originator":         openaiQuotaCodexOriginator,
		"accept":             "application/json",
		"sec-fetch-site":     openaiQuotaSecFetchSite,
		"sec-fetch-mode":     openaiQuotaSecFetchMode,
		"sec-fetch-dest":     openaiQuotaSecFetchDest,
		"priority":           "u=4, i",
	}
	if fedRAMP {
		headers["x-openai-fedramp"] = "true"
	}
	return headers
}

// generateRedeemRequestID produces a UUID-v4-shaped string without pulling in a
// new dependency. ChatGPT uses this as an idempotency key for the consume call.
func generateRedeemRequestID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// Set version (4) and variant (RFC 4122) bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	hexStr := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexStr[0:8], hexStr[8:12], hexStr[12:16], hexStr[16:20], hexStr[20:]), nil
}

// BuildCodexSparkWindowExtraUpdates 将影子账号的 Spark 额度投影到通用的 5h/7d 窗口。
func BuildCodexSparkWindowExtraUpdates(usage *gatewayprotocol.OpenAIQuotaUsage, fallback time.Time) map[string]any {
	if usage == nil {
		return nil
	}
	at := usage.ObservedAt
	if at.IsZero() {
		at = fallback
	}
	_, windows := projectSparkUsage(usage, at)
	return windows
}

type OpenAIQuotaTLSProfileResolver interface {
	ResolveTLSProfile(account *domain.Account) *tlsfingerprint.Profile
}

// SetAgentIdentityWSConnectionInvalidator binds credential rotation cleanup.
func (s *OpenAIQuotaService) SetAgentIdentityWSConnectionInvalidator(invalidator ports.AgentIdentityWSConnectionInvalidator) {
	s.agentIdentityWS = invalidator
}

// SetCodexSimulationSettingsAvailable binds only the presence used by the C-level policy.
func (s *OpenAIQuotaService) SetCodexSimulationSettingsAvailable(available bool) {
	if s != nil {
		s.settingsAvailable = available
	}
}
