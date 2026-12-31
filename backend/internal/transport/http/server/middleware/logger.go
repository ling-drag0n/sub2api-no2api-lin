package middleware

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ctxkey"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/ip"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const responsesAffinityLogKey = "responses_affinity_log"

type responsesAffinityLog struct {
	source, id, hit string
	switches, turns int
	input, cached   int
}

// RecordResponsesAffinity 复用一条访问日志。原生 WS 按连接累计已结算轮次，
// 选路结果取最后一次成功的尝试。上游 input_tokens 已包含 cached_tokens。
func RecordResponsesAffinity(c *gin.Context, source, sessionHash string, decision domain.OpenAIAccountScheduleDecision, switches int, result *domain.OpenAIForwardResult) {
	if source == "" {
		return
	}
	previous, _ := c.Get(responsesAffinityLogKey)
	entry, _ := previous.(responsesAffinityLog)
	if entry.turns == 0 && sessionHash != "" && source != "none" {
		sum := sha256.Sum256([]byte(sessionHash))
		entry.id = hex.EncodeToString(sum[:8])
	}
	entry.source, entry.switches = source, switches
	switch {
	case decision.StickyPreviousHit:
		entry.hit = "previous"
	case decision.StickySessionHit:
		entry.hit = "session"
	default:
		entry.hit = "none"
	}
	entry.turns++
	entry.input += result.Usage.InputTokens
	entry.cached += result.Usage.CacheReadInputTokens
	c.Set(responsesAffinityLogKey, entry)
}

// Logger 请求日志中间件
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		if isCredentialKeyRequestPath(c.Request.URL.Path) {
			c.Next()
			return
		}
		// 开始时间
		startTime := time.Now()

		// 请求路径
		path := c.Request.URL.Path

		// 处理请求
		c.Next()

		// 跳过健康检查等高频探针路径的日志
		if path == "/health" || path == "/setup/status" {
			return
		}

		endTime := time.Now()
		latency := endTime.Sub(startTime)

		method := c.Request.Method
		statusCode := c.Writer.Status()
		clientIP := ip.GetClientIP(c)
		protocol := c.Request.Proto
		accountID, hasAccountID := c.Request.Context().Value(ctxkey.AccountID).(int64)
		platform, _ := c.Request.Context().Value(ctxkey.Platform).(string)
		model, _ := c.Request.Context().Value(ctxkey.Model).(string)
		reason, rejected := GetIngressRejectReason(c)
		if rejected {
			recordIngressReject(c, reason)
			allowed, droppedSummary := globalIngressRejectAccessSampler.allow(endTime)
			if droppedSummary > 0 {
				logger.FromContext(c.Request.Context()).Info("ingress rejection access logs dropped",
					zap.String("component", "http.access"),
					zap.Uint64("dropped_count", droppedSummary),
					zap.Bool(logger.OpsSystemLogSkipField, true),
				)
			}
			if !allowed {
				return
			}
		}

		fields := []zap.Field{
			zap.String("component", "http.access"),
			zap.Int("status_code", statusCode),
			zap.Int64("latency_ms", latency.Milliseconds()),
			zap.String("client_ip", clientIP),
			zap.String("protocol", protocol),
			zap.String("method", method),
			zap.String("path", path),
		}
		if rejected {
			fields = append(fields,
				zap.String("ingress_reject_reason", string(reason)),
				zap.Bool(logger.OpsSystemLogSkipField, true),
			)
		}
		if hasAccountID && accountID > 0 {
			fields = append(fields, zap.Int64("account_id", accountID))
		}
		if platform != "" {
			fields = append(fields, zap.String("platform", platform))
		}
		if model != "" {
			fields = append(fields, zap.String("model", model))
		}
		value, _ := c.Get(responsesAffinityLogKey)
		if entry, ok := value.(responsesAffinityLog); ok {
			fields = append(fields, zap.String("affinity_source", entry.source),
				zap.String("affinity_id", entry.id), zap.String("sticky_hit", entry.hit),
				zap.Int("switch_count", entry.switches), zap.Int("turns", entry.turns),
				zap.Int("input_tokens", entry.input), zap.Int("cached_tokens", entry.cached))
		}

		value, _ = c.Get(domain.OpsHTTPWSFirstFrameKey)
		if turn, ok := value.(*domain.HTTPWSFirstFrame); ok {
			fields = append(fields, zap.String("ws_plan", turn.Plan), zap.Bool("ws_reused", turn.Reused),
				zap.Bool("ws_preferred_hit", turn.PreferredHit), zap.String("ws_parent", turn.Parent),
				zap.String("ws_image_tool", turn.ImageTool), zap.String("ws_tool_choice", turn.ToolChoice))
			if turn.Disconnect != "" {
				fields = append(fields, zap.String("ws_disconnect", turn.Disconnect))
			}
		}

		l := logger.FromContext(c.Request.Context()).With(fields...)
		l.Info("http request completed", zap.Time("completed_at", endTime))

		if len(c.Errors) > 0 {
			l.Warn("http request contains gin errors", zap.String("errors", c.Errors.String()))
		}
	}
}
