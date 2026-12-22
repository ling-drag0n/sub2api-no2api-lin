package protocol

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
)

func ResolveAccountExtraNumber(extra map[string]any, keys ...string) (float64, bool) {
	if len(extra) == 0 {
		return 0, false
	}
	for _, key := range keys {
		value, ok := extra[key]
		if !ok || value == nil {
			continue
		}
		switch v := value.(type) {
		case float64:
			return v, true
		case float32:
			return float64(v), true
		case int:
			return float64(v), true
		case int64:
			return float64(v), true
		case json.Number:
			parsed, err := v.Float64()
			if err == nil {
				return parsed, true
			}
		case string:
			parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil {
				return parsed, true
			}
		}
	}
	return 0, false
}

// 单窗响应不能延长另一窗的寿命。只有旧数据共用整包时间。
func OpenAICodexWindowObservedAt(extra map[string]any, window string) (time.Time, bool) {
	raw, ok := extra["codex_"+window+"_observed_at"].(string)
	if !ok && extra["codex_5h_observed_at"] == nil && extra["codex_7d_observed_at"] == nil {
		raw, _ = extra["codex_usage_updated_at"].(string)
	}
	if raw == "" {
		return time.Time{}, false
	}
	at, err := ParseTime(raw)
	return at, err == nil && !at.IsZero()
}

func OpenAIQuotaWindowReset(extra map[string]any, window string, now time.Time) bool {
	resetAt, ok := OpenAICodexWindowResetAt(extra, window)
	return ok && !now.Before(resetAt)
}

// Absolute reset timestamps take precedence. Relative durations are anchored
// to the snapshot sample time so scoring cannot slide the reset into the future.
func OpenAICodexWindowResetAt(extra map[string]any, window string) (time.Time, bool) {
	if len(extra) == 0 {
		return time.Time{}, false
	}
	if resetAtRaw, ok := extra["codex_"+window+"_reset_at"]; ok {
		if resetAt, err := ParseTime(fmt.Sprint(resetAtRaw)); err == nil {
			return resetAt, true
		}
	}
	resetAfter := domain.ParseExtraInt(extra["codex_"+window+"_reset_after_seconds"])
	if resetAfter <= 0 {
		return time.Time{}, false
	}
	updatedAt, ok := OpenAICodexWindowObservedAt(extra, window)
	if !ok {
		return time.Time{}, false
	}
	return updatedAt.Add(time.Duration(resetAfter) * time.Second), true
}

const (
	OpenCodeSessionAffinityHeader = "X-Session-Affinity"
	OpenCodeSessionIDHeader       = "X-Session-Id"
	OpenCodeNativeSessionHeader   = "X-OpenCode-Session"
	CodeBuddyConversationHeader   = "X-Conversation-ID"
)

var ExplicitOpenAIHeaderSessionNames = []string{
	"session-id",
	"session_id",
	"conversation_id",
	ClaudeCodeSessionHeader,
	OpenCodeSessionAffinityHeader,
	OpenCodeSessionIDHeader,
	OpenCodeNativeSessionHeader,
	CodeBuddyConversationHeader,
}

// explicitOpenAIHeaderSessionID resolves stable conversation identifiers sent
// by OpenAI-compatible clients. Keep this list limited to session-scoped
// fields: request/message IDs rotate every turn and would defeat sticky routing
// and upstream prompt caching.
func ExplicitOpenAIHeaderSessionID(c *gin.Context) string {
	if c == nil {
		return ""
	}

	for _, header := range ExplicitOpenAIHeaderSessionNames {
		if sessionID := strings.TrimSpace(c.GetHeader(header)); sessionID != "" {
			return sessionID
		}
	}
	return ""
}
