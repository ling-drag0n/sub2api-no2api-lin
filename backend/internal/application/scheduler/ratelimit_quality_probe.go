package scheduler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// 探针只改变被测目标的健康状态，不执行网关的删号、套餐同步或工作区联动。
type QualityProbeHealthRepository interface {
	SetOpenAIOAuthErrorIfCredentialsUnchanged(context.Context, int64, map[string]any, *int64, string) (bool, error)
	SetQualityProbeCooldown(context.Context, *domain.Account, QualityProbeCooldown) (bool, error)
}

// 复用网关的策略与运行态，但探针只能经由按目标校验的仓储写入。
type QualityProbeHealth struct {
	limits *RateLimitService
	repo   QualityProbeHealthRepository
}

func NewQualityProbeHealth(limits *RateLimitService, repo QualityProbeHealthRepository) *QualityProbeHealth {
	return &QualityProbeHealth{limits: limits, repo: repo}
}

type QualityProbeCooldown struct {
	Kind   string
	Until  time.Time
	Model  string // 非空时只冷却这一模型
	Reason string
}

const (
	ProbeRateLimit = "429"
	ProbeOverload  = "529"
	ProbeTemporary = "temp_unschedulable"
	ProbeOAuth401  = "oauth_401"
)

// HandleQualityProbeError 只返回实际生效的冷却时间；永久错误和未写入的故障不启动补测。
func (h *QualityProbeHealth) HandleQualityProbeError(ctx context.Context, account *domain.Account, model string, failure *protocol.ProbeUpstreamError) time.Time {
	status, body := failure.Status, failure.Body
	if status < 400 || account.IsCredentialShadow() || account.IsOpenAIAgentIdentity() ||
		!account.ShouldHandleErrorCode(status) || protocol.IsOpenAIWorkspaceIPDenied(account, status, body) {
		return time.Time{}
	}
	if status == http.StatusTooManyRequests && account.BypassesLocalOpenAI429SchedulingBlocks() {
		return time.Time{}
	}
	ctx, cancel := protocol.OpenAIAccountStateContext(ctx)
	defer cancel()
	s := h.limits

	var cooldown QualityProbeCooldown
	var authError string
	if account.IsOpenAIOAuth() && (status == http.StatusUnauthorized || status == http.StatusPaymentRequired && failure.Code == "deactivated_workspace") {
		cooldown, authError = s.probeOAuthFailure(ctx, account, failure)
	} else {
		cooldown = s.probeCooldown(ctx, account, model, failure)
	}

	var applied bool
	var err error
	switch {
	case authError != "":
		applied, err = h.repo.SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx, account.ID, account.Credentials, account.ProxyID, authError)
	case !cooldown.Until.IsZero():
		applied, err = h.repo.SetQualityProbeCooldown(ctx, account, cooldown)
	default:
		return time.Time{}
	}
	if err != nil {
		slog.Warn("quality_probe_health_update_failed", "account_id", account.ID, "error", err)
		return time.Time{}
	}
	// 条件写成功后才通知运行态；模型冷却不阻断其他模型，也不清理令牌。
	if !applied {
		return time.Time{}
	}
	if cooldown.Model != "" {
		return cooldown.Until
	}
	if authError != "" {
		s.notifyAccountSchedulingBlocked(account, time.Time{}, "auth_error")
		// 只同步已通过凭据校验的明确终态。普通 401 仍按质量探针自身的冷却策略处理。
		if reason := protocol.OpenAIGuardRejectionReason(failure.Code); reason != "" {
			if _, err := s.handoffOpenAIAuthorizationFailure(ctx, account, reason); err != nil {
				slog.Warn("quality_probe_guard_handoff_failed", "account_id", account.ID, "error", err)
			}
		}
	} else {
		s.notifyAccountSchedulingBlocked(account, cooldown.Until, cooldown.Kind)
		if cooldown.Kind == ProbeOAuth401 || cooldown.Kind == ProbeTemporary {
			s.invalidateTempUnschedCache(ctx, account.ID)
		}
	}
	if (authError != "" || cooldown.Kind == ProbeOAuth401) && s.tokenCacheInvalidator != nil {
		if err := s.tokenCacheInvalidator.InvalidateToken(ctx, account); err != nil {
			slog.Warn("quality_probe_invalidate_token_failed", "account_id", account.ID, "error", err)
		}
	}
	return cooldown.Until
}

func (s *RateLimitService) probeOAuthFailure(ctx context.Context, account *domain.Account, failure *protocol.ProbeUpstreamError) (QualityProbeCooldown, string) {
	switch failure.Code {
	case "token_revoked", "token_invalidated":
		return QualityProbeCooldown{}, "Token revoked (401): OpenAI OAuth authorization is invalid. Please reauthorize this account."
	case "deactivated_workspace":
		if failure.Status == http.StatusPaymentRequired {
			return QualityProbeCooldown{}, "Workspace deactivated (402): workspace has been deactivated"
		}
	case "", "token_expired":
		if strings.TrimSpace(account.GetOpenAIRefreshToken()) == "" {
			return QualityProbeCooldown{}, "Authentication failed (401): refresh_token missing, please reauthorize this account."
		}
		if GlobalTempUnschedulableEnabled(ctx, s.settingService) {
			until, reason := s.oauth401Cooldown(failure.Error())
			return QualityProbeCooldown{Kind: ProbeOAuth401, Until: until, Reason: reason}, ""
		}
	}
	return QualityProbeCooldown{}, ""
}

func (s *RateLimitService) probeCooldown(ctx context.Context, account *domain.Account, model string, failure *protocol.ProbeUpstreamError) QualityProbeCooldown {
	status, body := failure.Status, failure.Body
	if matches := MatchTempUnschedulableRules(account, status, body); len(matches) > 0 && GlobalTempUnschedulableEnabled(ctx, s.settingService) {
		key := modelRateLimitKeyForUpstreamModelNotFound(ctx, account, model)
		if hit := matches[0]; hit.Rule.DurationMinutes > 0 && TempUnschedRulesApply(account, status, body, key) {
			until, reason, scoped := hit.state(account, status, key, failure.Headers, body, failure.Error())
			if !scoped {
				key = ""
			}
			return QualityProbeCooldown{Kind: ProbeTemporary, Until: until, Model: key, Reason: reason}
		}
	}
	if account.IsPoolMode() && !account.IsCustomErrorCodesEnabled() {
		return QualityProbeCooldown{}
	}
	switch status {
	case http.StatusTooManyRequests:
		var until time.Time
		if account.IsOpenAI() {
			if reset := protocol.OpenAI429ResetTime(failure.Headers, body); reset != nil {
				until = *reset
			}
		} else if account.IsGemini() || account.Platform == domain.PlatformAntigravity {
			if unix := protocol.ParseGeminiRateLimitResetTime(body); unix != nil {
				until = time.Unix(*unix, 0)
			}
		}
		fallback := ""
		if until.IsZero() {
			d, enabled := s.Get429FallbackCooldown(ctx, account)
			if !enabled {
				return QualityProbeCooldown{}
			}
			until, fallback = time.Now().Add(d), rateLimit429NoReset
		}
		key, reason := openAI429ModelScope(ctx, account, model, fallback)
		return QualityProbeCooldown{Kind: ProbeRateLimit, Until: until, Model: key, Reason: reason}
	case 529:
		return QualityProbeCooldown{Kind: ProbeOverload, Until: s.overloadUntil(ctx, account)}
	}
	return QualityProbeCooldown{}
}
