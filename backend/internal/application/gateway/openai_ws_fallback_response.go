package gateway

import (
	"errors"
	"math"
	"net/http"
	"strings"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (s *OpenAIGatewayService) writeOpenAIWSFallbackErrorResponse(c *gin.Context, account *domain.Account, wsErr error) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	StopOpenAICompactSSEKeepaliveCommitted(c)
	if errors.Is(wsErr, ErrOpenAIUpstreamStreamTruncated) {
		return writeHTTPWSTruncatedResponse(c, account, openAIResponsesStreamPosition{})
	}
	if ops.IsResponseCommitted(c) || openAIStreamClientOutputStarted(c, false) {
		return false
	}
	statusCode, errType, clientMessage, upstreamMessage, ok := openaiws.ResolveOpenAIWSFallbackErrorResponse(wsErr)
	if !ok {
		return false
	}
	if strings.TrimSpace(clientMessage) == "" {
		clientMessage = "Upstream request failed"
	}
	if strings.TrimSpace(upstreamMessage) == "" {
		upstreamMessage = clientMessage
	}

	ops.InternalSetOpsUpstreamError(c, statusCode, upstreamMessage, "")
	if account != nil {
		ops.AppendOpsUpstreamError(c, domain.OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: statusCode,
			Kind:               "ws_error",
			Message:            upstreamMessage,
		})
	}
	ops.MarkResponseCommitted(c)
	if writeOpenAIResponsesErrorAfterKeepalive(c, statusCode, errType, clientMessage) {
		return true
	}
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": clientMessage,
		},
	})
	return true
}

// 按投影后实际写出的帧推进；顶层 id 可能只是事件 ID。
type openAIResponsesStreamPosition struct {
	responseID string
	next       int64
}

func (p *openAIResponsesStreamPosition) observe(message []byte) {
	if p.responseID == "" {
		p.responseID = gjson.GetBytes(message, "response.id").Str
		if p.responseID == "" {
			p.responseID = gjson.GetBytes(message, "response_id").Str
		}
	}
	seq := gjson.GetBytes(message, "sequence_number")
	if n := seq.Int(); seq.Type == gjson.Number && n >= p.next && n < math.MaxInt64 {
		p.next = n + 1
	} else if p.next < math.MaxInt64 {
		p.next++
	}
}

func writeHTTPWSTruncatedResponse(c *gin.Context, account *domain.Account, pos openAIResponsesStreamPosition) bool {
	if ops.IsResponseCommitted(c) || (c.Request != nil && c.Request.Context().Err() != nil) {
		return false
	}
	code, message := classifyOpenAIUpstreamStreamReadError(ErrOpenAIUpstreamStreamTruncated)
	// WS 已升级成功，502 是网关的失败状态，不是上游返回的 HTTP 状态。
	c.Set(ops.OpsUpstreamStatusCodeKey, 0)
	ops.InternalSetOpsUpstreamError(c, 0, message, "")
	if account != nil {
		ops.AppendOpsUpstreamError(c, domain.OpsUpstreamErrorEvent{
			Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
			Kind: "ws_stream_incomplete", Message: message,
		})
	}
	ops.MarkResponseCommitted(c)
	if c.Writer.Written() {
		ops.MarkOpsStreamFailure(c, "upstream_error", code, message, http.StatusBadGateway)
		writeOpenAIResponsesFailureEvent(c, code, message, pos)
	} else {
		// 握手时预设的 SSE 头尚未提交，失败响应改回 JSON。
		c.Header("Content-Type", "application/json")
		c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "upstream_error", "code": code, "message": message}})
	}
	return true
}
