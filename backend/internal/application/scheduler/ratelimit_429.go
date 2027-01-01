package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

const (
	DefaultRateLimit429CooldownSeconds = 5
	maxRateLimit429CooldownSeconds     = 7200
	rateLimit429NoReset                = "no_reset_time"
	OpenAIModelFallbackReason          = domain.OpenAIModelRateLimitReason + ":" + rateLimit429NoReset
)

// handle429 处理429限流错误
// 解析响应头获取重置时间，标记账号为限流状态
func (s *RateLimitService) Handle429(ctx context.Context, account *domain.Account, headers http.Header, responseBody []byte, requestedModel string) {
	if account == nil {
		return
	}
	// Spark 影子：限流/熔断状态 100% 由 QueryUsage(/wham/usage body 的 codex_bengalfox)驱动。
	// /responses 的 429 携带的 x-codex-*/usage_limit_reached 是 global codex 道(plan/spec §8),
	// 套到影子会把 spark 误耦合到 global 窗口——即便 spark 仍有配额也会被冷却到 global reset,
	// 单影子场景直接变成无可用账号(外审第8轮 P1)。整段跳过;影子的 codex_* 仅由 account_usage 的
	// QueryUsage→persistOpenAICodexProbeSnapshot 维护,枯竭由调度守卫处理。
	if account.IsShadow() {
		return
	}
	if s.handleOllamaCloudUsage429(ctx, account, headers) {
		return
	}
	if provider := account.GetCodingPlanProvider(); provider != "" {
		if provider == domain.PlatformZhipu && s.cooldownZhipuQuotaToStatedReset(ctx, account, responseBody) {
			return
		}
		if cnProviderResponseIndicatesFrequencyLimit(responseBody) &&
			!cnProviderQuotaSnapshotNearExhausted(account, cnFrequencyLimitQuotaGuardPercent) {
			s.apply429FallbackRateLimit(ctx, account, "cn_frequency_limit", requestedModel)
			return
		}
		if s.cooldownCodingPlan429ToSnapshot(ctx, account, provider) {
			return
		}
	}
	// 1. OpenAI：统一解析额度窗口、结构化重置时间和 Retry-After。
	if account.Platform == domain.PlatformOpenAI {
		s.observeOpenAI429(ctx, account, headers, responseBody)
		if resetAt := gatewayprotocol.OpenAI429AccountResetTime(account, headers, responseBody); resetAt != nil {
			if s.setOpenAIModelRateLimit(ctx, account, requestedModel, *resetAt, "") {
				return
			}
			s.notifyAccountSchedulingBlocked(account, *resetAt, "429")
			if err := s.accountRepo.SetRateLimited(ctx, account.ID, *resetAt); err != nil {
				slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
				return
			}
			slog.Info("openai_account_rate_limited", "account_id", account.ID, "reset_at", *resetAt)
			return
		}
	}

	// 2. Anthropic 平台：尝试解析 per-window 头（5h / 7d），选择实际触发的窗口
	if result := calculateAnthropic429ResetTime(headers); result != nil {
		s.notifyAccountSchedulingBlocked(account, result.resetAt, "429")
		if err := s.accountRepo.SetRateLimited(ctx, account.ID, result.resetAt); err != nil {
			slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
			return
		}

		// 更新 session window：优先使用 5h-reset 头精确计算，否则从 resetAt 反推
		windowEnd := result.resetAt
		if result.fiveHourReset != nil {
			windowEnd = *result.fiveHourReset
		}
		windowStart := windowEnd.Add(-5 * time.Hour)
		if err := s.accountRepo.UpdateSessionWindow(ctx, account.ID, &windowStart, &windowEnd, "rejected"); err != nil {
			slog.Warn("rate_limit_update_session_window_failed", "account_id", account.ID, "error", err)
		}

		slog.Info("anthropic_account_rate_limited", "account_id", account.ID, "reset_at", result.resetAt, "reset_in", time.Until(result.resetAt).Truncate(time.Second))
		return
	}

	// 3. 尝试从响应头解析重置时间（Anthropic 聚合头，向后兼容）
	resetTimestamp := headers.Get("anthropic-ratelimit-unified-reset")

	// 4. 如果响应头没有，尝试从响应体解析 Gemini 限流。
	if resetTimestamp == "" {
		if account.Platform == domain.PlatformGemini || account.Platform == domain.PlatformAntigravity {
			if resetAt := gatewayprotocol.ParseGeminiRateLimitResetTime(responseBody); resetAt != nil {
				resetTime := time.Unix(*resetAt, 0)
				s.notifyAccountSchedulingBlocked(account, resetTime, "429")
				if err := s.accountRepo.SetRateLimited(ctx, account.ID, resetTime); err != nil {
					slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
					return
				}
				slog.Info("account_rate_limited", "account_id", account.ID, "platform", account.Platform, "reset_at", resetTime, "reset_in", time.Until(resetTime).Truncate(time.Second))
				return
			}
		}

		// Anthropic 平台：没有限流重置时间的 429 可能是非真实限流（如 Extra usage required），
		// 不适合按 5h/7d 窗口长时间封禁；但完全不标记会导致账号永不冷却，
		// 调度器让每个请求反复撞同一批持续 429 的账号（failover 预算被白白烧掉，
		// 客户端稳定收到 429）。因此同样走可配置的秒级兜底回避，管理端可调大或关闭。
		if account.Platform == domain.PlatformAnthropic {
			slog.Warn("rate_limit_429_no_reset_time",
				"account_id", account.ID,
				"platform", account.Platform,
				"reason", "no rate limit reset time in headers, likely not a real rate limit")
			s.apply429FallbackRateLimit(ctx, account, "anthropic_no_reset_time")
			return
		}

		// 其他平台：没有重置时间，使用可配置的秒级默认回避，避免误伤长时间不可调度。
		s.apply429FallbackRateLimit(ctx, account, rateLimit429NoReset, requestedModel)
		return
	}

	// 解析Unix时间戳
	ts, err := strconv.ParseInt(resetTimestamp, 10, 64)
	if err != nil {
		slog.Warn("rate_limit_reset_parse_failed", "reset_timestamp", resetTimestamp, "error", err)
		s.apply429FallbackRateLimit(ctx, account, "reset_parse_failed", requestedModel)
		return
	}

	resetAt := time.Unix(ts, 0)
	if s.setOpenAIModelRateLimit(ctx, account, requestedModel, resetAt, "") {
		return
	}

	// 标记限流状态
	s.notifyAccountSchedulingBlocked(account, resetAt, "429")
	if err := s.accountRepo.SetRateLimited(ctx, account.ID, resetAt); err != nil {
		slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
		return
	}

	// 根据重置时间反推5h窗口
	windowEnd := resetAt
	windowStart := resetAt.Add(-5 * time.Hour)
	if err := s.accountRepo.UpdateSessionWindow(ctx, account.ID, &windowStart, &windowEnd, "rejected"); err != nil {
		slog.Warn("rate_limit_update_session_window_failed", "account_id", account.ID, "error", err)
	}

	slog.Info("account_rate_limited", "account_id", account.ID, "reset_at", resetAt)
}

// 网关和探针共用作用域：没有重置时间只改变冷却时长，不扩大到整个账号。
func openAI429ModelScope(ctx context.Context, account *domain.Account, requestedModel, fallback string) (string, string) {
	if account == nil || !account.IsOpenAI() {
		return "", ""
	}
	key := modelRateLimitKeyForUpstreamModelNotFound(ctx, account, requestedModel)
	if key == "" {
		return "", ""
	}
	reason := domain.OpenAIModelRateLimitReason
	if fallback != "" {
		reason += ":" + fallback
	}
	return key, reason
}

func (s *RateLimitService) setOpenAIModelRateLimit(ctx context.Context, account *domain.Account, requestedModel string, resetAt time.Time, fallback string) bool {
	modelKey, reason := openAI429ModelScope(ctx, account, requestedModel, fallback)
	if modelKey == "" || s == nil || s.accountRepo == nil {
		return false
	}
	setRateLimit := s.accountRepo.SetModelRateLimit
	if fallback != "" {
		if extender, ok := s.accountRepo.(modelRateLimitExtender); ok {
			setRateLimit = extender.SetModelRateLimitIfLater
		}
	}
	if err := setRateLimit(ctx, account.ID, modelKey, resetAt, reason); err != nil {
		slog.Warn("openai_model_rate_limit_set_failed", "account_id", account.ID, "model", modelKey, "reset_at", resetAt, "error", err)
		return true
	}
	slog.Info("openai_model_rate_limited", "account_id", account.ID, "model", modelKey, "reset_at", resetAt, "reset_in", time.Until(resetAt).Truncate(time.Second))
	return true
}

func (s *RateLimitService) apply429FallbackRateLimit(ctx context.Context, account *domain.Account, reason string, requestedModel ...string) {
	if account == nil {
		return
	}
	cooldown, enabled := s.Get429FallbackCooldown(ctx, account)
	if !enabled {
		slog.Info("rate_limit_429_fallback_ignored", "account_id", account.ID, "platform", account.Platform, "reason", reason)
		return
	}

	resetAt := time.Now().Add(cooldown)
	if s.setOpenAIModelRateLimit(ctx, account, FirstRequestedModel(requestedModel), resetAt, reason) {
		return
	}
	slog.Warn("rate_limit_429_fallback_used", "account_id", account.ID, "platform", account.Platform, "reason", reason, "using_default", cooldown.String())
	s.notifyAccountSchedulingBlocked(account, resetAt, "429_fallback")
	setRateLimit := s.accountRepo.SetRateLimited
	if extender, ok := s.accountRepo.(rateLimitIfLaterSetter); ok {
		setRateLimit = extender.SetRateLimitedIfLater
	}
	if err := setRateLimit(ctx, account.ID, resetAt); err != nil {
		slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
	}
}

func (s *RateLimitService) Get429FallbackCooldown(ctx context.Context, account *domain.Account) (time.Duration, bool) {
	if s.settingService != nil {
		settings, err := s.settingService.GetRateLimit429CooldownSettings(ctx)
		if err == nil && settings != nil {
			if !settings.Enabled {
				return 0, false
			}
			seconds := clampRateLimit429CooldownSeconds(settings.CooldownSeconds)
			return time.Duration(seconds) * time.Second, true
		}
		slog.Warn("rate_limit_429_settings_read_failed", "account_id", account.ID, "error", err)
	}

	seconds := DefaultRateLimit429CooldownSeconds
	seconds = clampRateLimit429CooldownSeconds(seconds)
	return time.Duration(seconds) * time.Second, true
}

func clampRateLimit429CooldownSeconds(seconds int) int {
	if seconds < 1 {
		return 1
	}
	if seconds > maxRateLimit429CooldownSeconds {
		return maxRateLimit429CooldownSeconds
	}
	return seconds
}

func (s *RateLimitService) CalculateOpenAI429ResetTime(headers http.Header) *time.Time {
	return gatewayprotocol.CalculateOpenAI429ResetTime(headers)
}

// 自定义停调规则会提前返回，仍需与常规 429 一样保留套餐和额度快照。
func (s *RateLimitService) observeOpenAI429(ctx context.Context, account *domain.Account, headers http.Header, body []byte) {
	PersistOpenAI429PlanType(ctx, s.accountRepo, account, body)
	s.PersistOpenAICodexSnapshot(ctx, account, headers)
}

func (s *RateLimitService) PersistOpenAICodexSnapshot(ctx context.Context, account *domain.Account, headers http.Header) {
	if s == nil || s.accountRepo == nil || account == nil || !account.IsOpenAIOAuth() || headers == nil {
		return
	}
	// spark 影子的 codex_* 仅由 QueryUsage(/wham/usage bengalfox 道)更新,不能被 /responses 的
	// x-codex-* 全局头快照污染(外审第7轮 P1,与 updateCodexUsageSnapshot 同口径)。
	if account.IsShadow() {
		return
	}
	snapshot := gatewayprotocol.ParseCodexRateLimitHeaders(headers)
	if snapshot == nil {
		return
	}
	updates := gatewayprotocol.BuildCodexUsageExtraUpdates(snapshot, time.Now())
	if len(updates) == 0 {
		return
	}
	target := gatewayprotocol.NewOpenAIUsageSnapshotTarget(account.ID, account)
	if err := gatewayprotocol.SaveCodexUsageObservation(ctx, s.accountRepo, target, updates); err != nil {
		slog.Warn("openai_codex_snapshot_persist_failed", "account_id", account.ID, "error", err)
	}
}

func parseOpenAIRateLimitPlanType(body []byte) string {
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}

	errObj, ok := parsed["error"].(map[string]any)
	if !ok {
		return ""
	}

	errType, _ := errObj["type"].(string)
	if errType != "usage_limit_reached" && errType != "rate_limit_exceeded" {
		return ""
	}

	planType, _ := errObj["plan_type"].(string)
	return strings.ToLower(strings.TrimSpace(planType))
}

func PersistOpenAI429PlanType(ctx context.Context, repo ports.AccountRepository, account *domain.Account, body []byte) {
	if repo == nil || account == nil || !account.IsOpenAIOAuth() {
		return
	}
	// spark 影子账号恒不持凭据:即便收到带 plan_type 的 429,也不能把 plan_type 写进影子 credentials
	// ——该路径走 repo.BulkUpdate 直写、不经 persistAccountCredentials 守卫(外审第7轮 P1)。
	// plan_type 由母账号在自己的请求上维护,影子跳过。
	if account.IsCredentialShadow() {
		return
	}

	planType := parseOpenAIRateLimitPlanType(body)
	if planType == "" {
		return
	}

	current := strings.TrimSpace(account.GetCredential("plan_type"))
	if strings.EqualFold(current, planType) {
		return
	}

	if _, err := repo.BulkUpdate(ctx, []int64{account.ID}, domain.AccountBulkUpdate{
		Credentials: map[string]any{"plan_type": planType},
	}); err != nil {
		slog.Warn("openai_429_plan_type_sync_failed", "account_id", account.ID, "plan_type", planType, "error", err)
		return
	}

	if account.Credentials == nil {
		account.Credentials = make(map[string]any, 1)
	}
	account.Credentials["plan_type"] = planType
	slog.Info("openai_429_plan_type_synced", "account_id", account.ID, "previous_plan_type", current, "plan_type", planType)
}

// Implemented atomically by the repository; fallbacks must not overwrite a
// longer reset discovered by another request or node.
type modelRateLimitExtender interface {
	SetModelRateLimitIfLater(context.Context, int64, string, time.Time, ...string) error
}
