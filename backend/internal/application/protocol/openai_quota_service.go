package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

// OpenAIRateLimitWindow describes a single rate-limit window returned by
// /wham/usage. The upstream returns an explicit `null` window when the slot
// is unused, so consumers should treat a nil pointer as "no data".
type OpenAIRateLimitWindow struct {
	UsedPercent        float64 `json:"used_percent"`
	LimitWindowSeconds int64   `json:"limit_window_seconds"`
	ResetAfterSeconds  int64   `json:"reset_after_seconds"`
	ResetAt            int64   `json:"reset_at"`
}

// OpenAIRateLimit is a rate-limit envelope (primary + optional secondary window).
type OpenAIRateLimit struct {
	LimitID         string                 `json:"limit_id,omitempty"`
	LimitName       string                 `json:"limit_name,omitempty"`
	Allowed         bool                   `json:"allowed"`
	LimitReached    bool                   `json:"limit_reached"`
	PrimaryWindow   *OpenAIRateLimitWindow `json:"primary_window,omitempty"`
	SecondaryWindow *OpenAIRateLimitWindow `json:"secondary_window,omitempty"`
}

// OpenAIAdditionalRateLimit describes a per-feature rate limit (e.g. Codex Spark).
type OpenAIAdditionalRateLimit struct {
	LimitName      string           `json:"limit_name"`
	MeteredFeature string           `json:"metered_feature"`
	RateLimit      *OpenAIRateLimit `json:"rate_limit,omitempty"`
}

// OpenAIAppServerRateLimitWindow is the normalized representation of an
// App Server ChatGPT rate-limit window.  The upstream protocol uses camelCase
// names (usedPercent/windowDurationMins/resetsAt), while the admin API uses
// the repository's snake_case JSON convention.  openai_quota_rate_limits.go
// accepts both spellings at the protocol boundary.
type OpenAIAppServerRateLimitWindow struct {
	UsedPercent        float64 `json:"used_percent"`
	WindowDurationMins int64   `json:"window_duration_mins"`
	ResetsAt           int64   `json:"resets_at"`
}

// OpenAIAppServerRateLimitBucket is one entry in ChatGPT's
// rateLimitsByLimitId map.  The official shape carries primary/secondary
// windows; the direct fields are retained for compatibility with early
// implementations that flattened a bucket to one window.
type OpenAIAppServerRateLimitBucket struct {
	LimitID              string                          `json:"limit_id"`
	LimitName            string                          `json:"limit_name,omitempty"`
	UsedPercent          float64                         `json:"used_percent,omitempty"`
	WindowDurationMins   int64                           `json:"window_duration_mins,omitempty"`
	ResetsAt             int64                           `json:"resets_at,omitempty"`
	Primary              *OpenAIAppServerRateLimitWindow `json:"primary,omitempty"`
	Secondary            *OpenAIAppServerRateLimitWindow `json:"secondary,omitempty"`
	RateLimitReachedType string                          `json:"rate_limit_reached_type,omitempty"`
	// RawFields/RawValue keep forward-compatible bucket data visible when a
	// newer server changes the window shape before this version can normalize
	// it. They are display fallbacks, not scheduling inputs.
	RawFields map[string]any `json:"raw_fields,omitempty"`
	RawValue  any            `json:"raw_value,omitempty"`
}

// OpenAITokenUsageSummary is the server-reported ChatGPT token activity
// summary returned by the profile/usage endpoint.
type OpenAITokenUsageSummary struct {
	LifetimeTokens            *int64 `json:"lifetime_tokens,omitempty"`
	PeakDailyTokens           *int64 `json:"peak_daily_tokens,omitempty"`
	LongestRunningTurnSeconds *int64 `json:"longest_running_turn_seconds,omitempty"`
	CurrentStreakDays         *int64 `json:"current_streak_days,omitempty"`
	LongestStreakDays         *int64 `json:"longest_streak_days,omitempty"`
}

// OpenAITokenUsageDailyBucket is one server-reported daily token bucket.
type OpenAITokenUsageDailyBucket struct {
	StartDate string `json:"start_date"`
	Tokens    int64  `json:"tokens"`
}

// OpenAIServerTokenUsage contains the optional server-side counters. It is
// deliberately separate from local usage-log WindowStats so the UI can show
// both sources without conflating their scopes.
type OpenAIServerTokenUsage struct {
	Summary                        OpenAITokenUsageSummary       `json:"summary"`
	DailyUsageBuckets              []OpenAITokenUsageDailyBucket `json:"daily_usage_buckets,omitempty"`
	CurrentResetCycleTokens        *int64                        `json:"current_reset_cycle_tokens,omitempty"`
	CurrentResetCycleWindowMinutes int64                         `json:"current_reset_cycle_window_minutes,omitempty"`
	CurrentResetCycleLimitID       string                        `json:"current_reset_cycle_limit_id,omitempty"`
	CurrentResetCycleApproximate   bool                          `json:"current_reset_cycle_approximate,omitempty"`
}

// OpenAIRateLimitResetCreditDetail is the sanitized metadata surfaced for one
// available reset credit. Do not add upstream ids or tokens here.
type OpenAIRateLimitResetCreditDetail struct {
	ExpiresAt string `json:"expires_at,omitempty"`
}

// OpenAIRateLimitResetCredits captures the "available_count" surfaced for the
// rate_limit_reset_credit grant type, which the reset action consumes.
type OpenAIRateLimitResetCredits struct {
	AvailableCount int                                `json:"available_count"`
	Credits        []OpenAIRateLimitResetCreditDetail `json:"credits,omitempty"`
}

// OpenAIUsageSnapshotTarget 由本地查询或订阅固定持证主体，不接受上游赋值，也不出现在管理端响应中。
type OpenAIUsageSnapshotTarget struct {
	AccountID, OwnerID int64
	Workspace, User    string
}

type OpenAIUsageSnapshotRepository interface {
	SaveOpenAIUsageSnapshot(ctx context.Context, target OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error)
}

func OpenAIQuotaWorkspaceID(account *domain.Account) string {
	if id := strings.TrimSpace(account.GetChatGPTAccountID()); id != "" {
		return id
	}
	return strings.TrimSpace(account.GetOpenAIOrganizationID())
}

// 请求持证者与落库账号可以不同，例如 Spark 影子使用母账号的凭据。
func NewOpenAIUsageSnapshotTarget(accountID int64, owner *domain.Account) OpenAIUsageSnapshotTarget {
	target := OpenAIUsageSnapshotTarget{AccountID: accountID}
	if owner.IsOpenAIOAuth() {
		target.OwnerID = owner.ID
		target.Workspace = OpenAIQuotaWorkspaceID(owner)
		target.User = strings.TrimSpace(owner.GetChatGPTUserID())
	}
	return target
}

// 响应头和探测只更新额度观测。换绑时丢弃旧结果，只有非 OAuth 账号按原路径写入。
func SaveCodexUsageObservation(ctx context.Context, repo ports.AccountRepository, target OpenAIUsageSnapshotTarget, updates map[string]any) error {
	if target.OwnerID == 0 {
		return repo.UpdateExtra(ctx, target.AccountID, updates)
	}
	store, ok := repo.(OpenAIUsageSnapshotRepository)
	if !ok {
		return errors.New("usage snapshot repository is not configured")
	}
	_, err := store.SaveOpenAIUsageSnapshot(ctx, target, updates)
	return err
}

// OpenAIQuotaUsage is the typed projection of the ChatGPT quota and token
// activity queries exposed to the UI. Local usage-log counters stay on the
// admin usage endpoint; ServerTokenUsage is the optional upstream view.
type OpenAIQuotaUsage struct {
	// HTTP 按发起时间、推送按本地接收时间排序。对外 fetched_at 继续以秒表示。
	ObservedAt           time.Time                   `json:"observed_at,omitzero" yaml:"-"`
	SnapshotTarget       OpenAIUsageSnapshotTarget   `json:"-" yaml:"-"`
	UserID               string                      `json:"user_id,omitempty"`
	AccountID            string                      `json:"account_id,omitempty"`
	Email                string                      `json:"email,omitempty"`
	PlanType             string                      `json:"plan_type,omitempty"`
	RateLimit            *OpenAIRateLimit            `json:"rate_limit,omitempty"`
	AdditionalRateLimits []OpenAIAdditionalRateLimit `json:"additional_rate_limits,omitempty"`
	// RateLimitsByLimitID is the multi-bucket App Server view.  Keep the
	// legacy RateLimit field above: older ChatGPT responses still return only a
	// single bucket and existing callers rely on it.
	RateLimitsByLimitID   map[string]OpenAIAppServerRateLimitBucket `json:"rate_limits_by_limit_id,omitempty"`
	RateLimitResetCredits *OpenAIRateLimitResetCredits              `json:"rate_limit_reset_credits,omitempty"`
	ServerTokenUsage      *OpenAIServerTokenUsage                   `json:"server_token_usage,omitempty"`
	FetchedAt             int64                                     `json:"fetched_at"`
	CodeReviewRateLimit   *OpenAIRateLimit                          `json:"code_review_rate_limit,omitempty"`
	SpendControl          json.RawMessage                           `json:"spend_control,omitempty"`
	Credits               json.RawMessage                           `json:"credits,omitempty"`
}

// mapUpstreamStatus collapses upstream HTTP statuses into a stable set we
// surface from the admin handler. 4xx upstream errors are surfaced as 502
// (BadGateway) so callers can distinguish "your input is bad" (400) from
// "upstream said no" (502); 401/403 are bubbled directly to hint at re-auth.
func MapUpstreamStatus(status int) int {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return status
	case status == http.StatusTooManyRequests:
		return http.StatusTooManyRequests
	case status >= 400 && status < 500:
		return http.StatusBadGateway
	case status >= 500:
		return http.StatusBadGateway
	default:
		return http.StatusBadGateway
	}
}

// Short aliases keep the protocol terminology convenient for callers while
// retaining the explicit AppServer prefix in the canonical type name.
type OpenAIRateLimitBucket = OpenAIAppServerRateLimitBucket

type OpenAIRateLimitBucketWindow = OpenAIAppServerRateLimitWindow
