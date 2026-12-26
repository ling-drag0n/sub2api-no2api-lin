package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// noAvailableOpenAISelectionError builds the standard "no account available" error
// while preserving the compact-specific error when applicable.
func NormalizeOpenAICompatiblePlatform(platform string) string {
	switch platform {
	case domain.PlatformGrok, domain.PlatformKimi, domain.PlatformZhipu, domain.PlatformDeepseek, domain.PlatformMiniMax, domain.PlatformOpenCodeGo, domain.PlatformCommandCode, domain.PlatformCline, domain.PlatformMultimodal:
		return platform
	default:
		return domain.PlatformOpenAI
	}
}

// details carries an optional machine-parseable exclusion summary (e.g.
// "pool=2, filtered: quota_auto_pause_7d=1 runtime_blocked=1") appended in
// parentheses. It is for server-side logs / ops diagnostics only: handlers
// never forward this error text to OpenAI-platform clients (they respond with
// the generic classification message). Callers that must preserve the legacy
// message pass "".
func NoAvailableOpenAISelectionError(requestedModel string, compactBlocked bool, details string) error {
	if compactBlocked {
		return ErrNoAvailableCompactAccounts
	}
	message := "no available OpenAI accounts"
	if requestedModel != "" {
		message = fmt.Sprintf("no available OpenAI accounts supporting model: %s", requestedModel)
	}
	if details != "" {
		message += " (" + details + ")"
	}
	return openAINoAvailableSelectionError{message: message}
}

type openAINoAvailableSelectionError struct {
	message string
}

func (e openAINoAvailableSelectionError) Error() string {
	return e.message
}

func (e openAINoAvailableSelectionError) Unwrap() error {
	return domain.ErrNoAvailableAccounts
}

// openAICompactSupportTier classifies an OpenAI-compatible account by compact capability.
// 0 = explicitly unsupported, 1 = unknown / not yet probed, 2 = explicitly supported.
func OpenAICompactSupportTier(account *domain.Account) int {
	if account == nil {
		return 0
	}
	if account.IsGrok() {
		return 2
	}
	if !account.IsOpenAI() {
		return 0
	}
	supported, known := account.OpenAICompactSupportKnown()
	if !known {
		return 1
	}
	if supported {
		return 2
	}
	return 0
}

// 两窗同时命中时，优先处理已到阈值的用卡，其次为普通暂停，最后才查询卡余额。
type quotaPauseAction uint8

const (
	quotaCheckCredit quotaPauseAction = iota + 1
	quotaPauseOnly
	quotaResetPending
)

type OpenAIQuotaAutoPauseDecision struct {
	Window      string    `json:"-" yaml:"-"`
	Threshold   float64   `json:"-" yaml:"-"`
	Utilization float64   `json:"-" yaml:"-"`
	Reason      string    `json:"-" yaml:"-"`
	Both        bool      `json:"-" yaml:"-"`
	Until       time.Time `json:"-" yaml:"-"` // 两窗全部解除的已知时间
	NextChange  time.Time `json:"-" yaml:"-"` // 首个窗口到期或无截止观测失效的时间
	action      quotaPauseAction
}

func ShouldAutoPauseOpenAIAccountByQuota(ctx context.Context, account *domain.Account) (bool, OpenAIQuotaAutoPauseDecision) {
	d := EvaluateOpenAIQuotaPause(account, openAIQuotaAutoPauseSettingsFromContext(ctx), time.Now())
	if d.action == quotaResetPending || d.action == quotaCheckCredit {
		NotifyOpenAIAutoReset(account.ID)
	}
	return d.Window != "", d
}

// EvaluateOpenAIQuotaPause 只读额度快照。列表、统计和探针可复用，不触发用卡或修改开关。
func EvaluateOpenAIQuotaPause(account *domain.Account, settings domain.OpsOpenAIAccountQuotaAutoPauseSettings, now time.Time) OpenAIQuotaAutoPauseDecision {
	if account == nil {
		return OpenAIQuotaAutoPauseDecision{}
	}
	five, week := EvaluateOpenAIQuotaWindows(account, settings, account.Extra, now)
	if five.Window == "" {
		return week
	}
	if week.Window == "" {
		return five
	}
	d := five
	if week.action > five.action {
		d = week
	}
	d.Both = true
	d.NextChange = five.NextChange
	if d.NextChange.IsZero() || !week.NextChange.IsZero() && week.NextChange.Before(d.NextChange) {
		d.NextChange = week.NextChange
	}
	if five.Until.IsZero() || week.Until.IsZero() {
		d.Until = time.Time{}
	} else if week.Until.After(five.Until) {
		d.Until = week.Until
	} else {
		d.Until = five.Until
	}
	return d
}

// EvaluateOpenAIQuotaWindows 按账号配置判定传入的窗口样本。响应头可以只含一窗，
// 未返回的窗口由调用方保留，不需要复制账号的整份 extra。
func EvaluateOpenAIQuotaWindows(account *domain.Account, settings domain.OpsOpenAIAccountQuotaAutoPauseSettings, samples map[string]any, now time.Time) (OpenAIQuotaAutoPauseDecision, OpenAIQuotaAutoPauseDecision) {
	if !account.IsOpenAI() {
		return OpenAIQuotaAutoPauseDecision{}, OpenAIQuotaAutoPauseDecision{}
	}
	var card domain.OpenAIAutoResetCreditConfig
	if account.Extra[domain.OpenAIAutoResetCreditEnabledExtraKey] == true {
		card = domain.ResolveOpenAIAutoResetCreditConfig(account)
	}
	if !card.Enabled && account.IsCodexPrewarmContinuationEnabled() {
		return OpenAIQuotaAutoPauseDecision{}, OpenAIQuotaAutoPauseDecision{}
	}
	p5, p7 := openAIQuotaThresholds(settings, account, samples)
	window := func(name string, threshold, cardThreshold float64, cardDisabled bool) OpenAIQuotaAutoPauseDecision {
		if ResolveAccountExtraBool(account.Extra, "auto_pause_"+name+"_disabled") {
			threshold = 0
		}
		useCard := card.Enabled && !cardDisabled
		if !useCard && threshold <= 0 {
			return OpenAIQuotaAutoPauseDecision{}
		}
		usage, until := openAIQuotaUsage(samples, name, now)
		reset := useCard && usage >= cardThreshold
		if !reset && !(threshold > 0 && usage >= threshold) {
			return OpenAIQuotaAutoPauseDecision{}
		}
		d := OpenAIQuotaAutoPauseDecision{
			Window: name, Utilization: usage, Threshold: threshold, Until: until, NextChange: until, action: quotaPauseOnly,
		}
		if until.IsZero() {
			if observed, ok := gatewayprotocol.OpenAICodexWindowObservedAt(samples, name); ok {
				d.NextChange = observed.Add(appsettings.OpenAICodexAutoPauseStaleAfter)
			}
		}
		if reset {
			d.action = quotaResetPending
			d.Threshold = cardThreshold
			d.Reason = "quota_auto_reset_pending_" + name
		} else if useCard {
			state := domain.OpenAIAutoResetStateFromExtra(account.Extra)
			if state != nil && state.Status == domain.OpenAIAutoResetStatusAvailable && state.AvailableCount > 0 && !domain.OpenAIAutoResetStateStale(state, now) {
				return OpenAIQuotaAutoPauseDecision{}
			}
			d.action = quotaCheckCredit
			d.Reason = "quota_auto_reset_credit_check_" + name
		}
		return d
	}
	five := window("5h", p5, card.Threshold5h, card.Disabled5h)
	week := window("7d", p7, card.Threshold7d, card.Disabled7d)
	return five, week
}

// ResolveAccountExtraBool reads a bool-like value from account extra, tolerating
// the few shapes JSON unmarshalling may produce (real bool, "true"/"false"
// strings, 0/1 numbers).
func ResolveAccountExtraBool(extra map[string]any, key string) bool {
	if len(extra) == 0 {
		return false
	}
	value, ok := extra[key]
	if !ok || value == nil {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		return err == nil && parsed
	case float64:
		return v != 0
	case float32:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i != 0
		}
	}
	return false
}

func ResolveOpenAIQuotaAutoPauseThresholds(ctx context.Context, account *domain.Account) (float64, float64) {
	return openAIQuotaThresholds(openAIQuotaAutoPauseSettingsFromContext(ctx), account, account.Extra)
}

func openAIQuotaThresholds(settings domain.OpsOpenAIAccountQuotaAutoPauseSettings, account *domain.Account, samples map[string]any) (float64, float64) {
	threshold5h, _ := gatewayprotocol.ResolveAccountExtraNumber(account.Extra, "auto_pause_5h_threshold")
	threshold7d, _ := gatewayprotocol.ResolveAccountExtraNumber(account.Extra, "auto_pause_7d_threshold")
	threshold5h = gatewayprotocol.Clamp01(threshold5h)
	threshold7d = gatewayprotocol.Clamp01(threshold7d)
	if threshold5h > 0 && threshold7d > 0 {
		return threshold5h, threshold7d
	}
	if threshold5h <= 0 {
		threshold5h = gatewayprotocol.Clamp01(settings.DefaultThreshold5h)
	}
	if threshold7d <= 0 {
		threshold7d = gatewayprotocol.Clamp01(settings.DefaultThreshold7d)
	}
	// 只有能确定截止时间或采样时间的窗口才应用巡检兜底，避免无时间的历史值永久停调。
	if settings.PauseExhaustedOAuth && account.IsOpenAIOAuth() {
		hasTime := func(name string) bool {
			if _, ok := gatewayprotocol.OpenAICodexWindowResetAt(samples, name); ok {
				return true
			}
			_, ok := gatewayprotocol.OpenAICodexWindowObservedAt(samples, name)
			return ok
		}
		if threshold5h == 0 && hasTime("5h") {
			threshold5h = 1
		}
		if threshold7d == 0 && hasTime("7d") {
			threshold7d = 1
		}
	}
	return threshold5h, threshold7d
}

func ResolveOpenAIQuotaUtilization(extra map[string]any, window string, now time.Time) (float64, bool) {
	usage, _ := openAIQuotaUsage(extra, window, now)
	return usage, usage > 0
}

func openAIQuotaUsage(extra map[string]any, window string, now time.Time) (float64, time.Time) {
	used := ReadOpenAIQuotaUsedPercent(extra, window)
	if used <= 0 {
		return 0, time.Time{}
	}
	if reset, ok := gatewayprotocol.OpenAICodexWindowResetAt(extra, window); ok {
		if !now.Before(reset) {
			return 0, time.Time{}
		}
		return used / 100, reset
	}
	// 只有缺少明确重置点的观测才受陈旧保护，不能提前放行仍在限额期的账号。
	if observed, ok := gatewayprotocol.OpenAICodexWindowObservedAt(extra, window); ok && now.Sub(observed) >= appsettings.OpenAICodexAutoPauseStaleAfter {
		return 0, time.Time{}
	}
	return used / 100, time.Time{}
}

func ReadOpenAIQuotaUsedPercent(extra map[string]any, window string) float64 {
	if len(extra) == 0 {
		return 0
	}
	if value, ok := gatewayprotocol.ResolveAccountExtraNumber(extra, "codex_"+window+"_used_percent"); ok {
		return value
	}
	return 0
}

type OpenAIQuotaAutoPauseCtxKey struct{}

func openAIQuotaAutoPauseSettingsFromContext(ctx context.Context) domain.OpsOpenAIAccountQuotaAutoPauseSettings {
	if ctx == nil {
		return domain.OpsOpenAIAccountQuotaAutoPauseSettings{}
	}
	settings, _ := ctx.Value(OpenAIQuotaAutoPauseCtxKey{}).(domain.OpsOpenAIAccountQuotaAutoPauseSettings)
	return settings
}
