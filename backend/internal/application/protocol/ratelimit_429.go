package protocol

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

var openCodeGoUsageLimitResetPattern = regexp.MustCompile(`(?i)\bresets\s+in\s+`)

var openCodeGoUsageLimitDurationPartPattern = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*(s|sec|secs|second|seconds|m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days|w|week|weeks)\b`)

// CalculateOpenAI429ResetTime 只考虑已耗尽的窗口；多个窗口同时耗尽时需等到全部恢复。
func CalculateOpenAI429ResetTime(headers http.Header) *time.Time {
	normalized := ParseCodexRateLimitHeaders(headers).Normalize()
	if normalized == nil {
		return nil
	}

	seconds := 0
	if normalized.Used7dPercent != nil && *normalized.Used7dPercent >= 100 && normalized.Reset7dSeconds != nil {
		seconds = *normalized.Reset7dSeconds
	}
	if normalized.Used5hPercent != nil && *normalized.Used5hPercent >= 100 && normalized.Reset5hSeconds != nil {
		seconds = max(seconds, *normalized.Reset5hSeconds)
	}
	if seconds <= 0 {
		return nil
	}
	resetAt := time.Now().Add(time.Duration(seconds) * time.Second)
	return &resetAt
}

// OpenAI429QuotaResetTime 返回额度窗口或结构化错误给出的重置时间。
// Retry-After 仅表示最短等待时间，不提供额度归属证据。
func OpenAI429QuotaResetTime(headers http.Header, body []byte) *time.Time {
	return LatestOpenAIQuotaResetAt(time.Now(), CalculateOpenAI429ResetTime(headers), parseOpenAIRateLimitResetAt(body))
}

// OpenAI429ResetTime 供网关、调度和探针共用，避免在上游允许重试前解除冷却。
func OpenAI429ResetTime(headers http.Header, body []byte) *time.Time {
	return openAIResetWithRetryAfter(OpenAI429QuotaResetTime(headers, body), headers, body)
}

// OpenAI429AccountResetTime 不把中转返回的 Codex 窗口归给 API Key。
// Lin 的兼容供应商仍可用错误体或 Retry-After 声明自己的等待时间。
func OpenAI429AccountResetTime(account *domain.Account, headers http.Header, body []byte) *time.Time {
	if account != nil && account.IsOpenAIApiKey() {
		return openAIResetWithRetryAfter(parseOpenAIRateLimitResetAt(body), headers, body)
	}
	return OpenAI429ResetTime(headers, body)
}

func openAIResetWithRetryAfter(reset *time.Time, headers http.Header, body []byte) *time.Time {
	if delay := OpenAIUpstreamRetryAfterDelay(headers, body); delay > 0 {
		retryAt := time.Now().Add(delay)
		if reset == nil || retryAt.After(*reset) {
			return &retryAt
		}
	}
	return reset
}

// ParseOpenAIRateLimitResetTime 解析 OpenAI 兼容格式的 429 响应，返回重置时间的 Unix 时间戳
// OpenAI 的 usage_limit_reached 错误格式：
//
//	{
//	  "error": {
//	    "message": "The usage limit has been reached",
//	    "type": "usage_limit_reached",
//	    "resets_at": 1769404154,
//	    "resets_in_seconds": 133107
//	  }
//	}
func ParseOpenAIRateLimitResetTime(body []byte) *int64 {
	reset := parseOpenAIRateLimitResetAt(body)
	if reset == nil {
		return nil
	}
	unix := reset.Unix()
	return &unix
}

// IsOpenAIQuotaExhaustionCode 只识别明确的额度耗尽标识，不根据错误描述推断。
func IsOpenAIQuotaExhaustionCode(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "usage_limit_reached", "insufficient_quota", "quota_exceeded":
		return true
	default:
		return false
	}
}

func parseOpenAIRateLimitResetAt(body []byte) *time.Time {
	if len(body) == 0 {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	// Responses 失败事件把额度信息放在 response.error；显式顶层 error（含 null）始终优先。
	errorValue, present := parsed["error"]
	if !present && parsed["type"] == "response.failed" {
		if response, ok := parsed["response"].(map[string]any); ok {
			errorValue = response["error"]
		}
	}
	errObj, ok := errorValue.(map[string]any)
	if !ok {
		return nil
	}

	// 检查是否为已知的账号用量限制类型。
	errType, _ := errObj["type"].(string)
	if errType == "" || errType == "error" || errType == "rate_limit_error" || errType == "server_error" {
		// 兼容上游会把具体的限流原因放在 code，type 仅说明错误类别。
		errType, _ = errObj["code"].(string)
	}
	if code, _ := errObj["code"].(string); IsOpenAIQuotaExhaustionCode(errType) && strings.TrimSpace(code) != "" &&
		!IsOpenAIQuotaExhaustionCode(code) && code != "rate_limit_exceeded" {
		return nil
	}
	if !IsOpenAIQuotaExhaustionCode(errType) && errType != "rate_limit_exceeded" && errType != "GoUsageLimitError" {
		return nil
	}

	now := time.Now()
	if unix, ok := ResolveAccountExtraNumber(errObj, "resets_at"); ok {
		if reset := time.Unix(int64(unix), 0); reset.After(now) {
			return &reset
		}
	}
	if seconds, ok := ResolveAccountExtraNumber(errObj, "resets_in_seconds"); ok && seconds > 0 {
		reset := now.Add(time.Duration(seconds * float64(time.Second)))
		return &reset
	}

	// OpenCode Go subscriptions expose the reset only in a human-readable
	// message, for example: "Weekly usage limit reached. Resets in 2 days."
	if errType == "GoUsageLimitError" {
		message, _ := errObj["message"].(string)
		if resetAfter := parseOpenCodeGoUsageLimitResetDuration(message); resetAfter > 0 {
			reset := now.Add(resetAfter)
			return &reset
		}
	}

	return nil
}

func parseOpenCodeGoUsageLimitResetDuration(message string) time.Duration {
	resetPrefix := openCodeGoUsageLimitResetPattern.FindStringIndex(message)
	if resetPrefix == nil {
		return 0
	}

	remainder := message[resetPrefix[1]:]
	var total time.Duration
	parsedPart := false
	for {
		remainder = strings.TrimSpace(remainder)
		matches := openCodeGoUsageLimitDurationPartPattern.FindStringSubmatchIndex(remainder)
		if matches == nil {
			break
		}

		value, err := strconv.ParseFloat(remainder[matches[2]:matches[3]], 64)
		if err != nil || value <= 0 {
			return 0
		}

		unit := openCodeGoUsageLimitDurationUnit(remainder[matches[4]:matches[5]])
		if unit <= 0 {
			return 0
		}

		const maxDuration = time.Duration(1<<63 - 1)
		if value >= float64(maxDuration)/float64(unit) {
			return 0
		}
		part := time.Duration(value * float64(unit))
		if part <= 0 || total > maxDuration-part {
			return 0
		}
		total += part
		parsedPart = true
		remainder = remainder[matches[1]:]
	}

	if !parsedPart || !openCodeGoUsageLimitDurationHasValidTerminator(remainder) {
		return 0
	}
	return total
}

func openCodeGoUsageLimitDurationHasValidTerminator(remainder string) bool {
	remainder = strings.TrimSpace(remainder)
	if remainder == "" {
		return true
	}
	switch remainder[0] {
	case '.', ',', ';', ':', '!', '?', ')', ']', '}':
		return true
	default:
		return false
	}
}

func openCodeGoUsageLimitDurationUnit(raw string) time.Duration {
	switch strings.ToLower(raw) {
	case "s", "sec", "secs", "second", "seconds":
		return time.Second
	case "m", "min", "mins", "minute", "minutes":
		return time.Minute
	case "h", "hr", "hrs", "hour", "hours":
		return time.Hour
	case "d", "day", "days":
		return 24 * time.Hour
	case "w", "week", "weeks":
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}
