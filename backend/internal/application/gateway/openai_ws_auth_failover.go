package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/tidwall/gjson"
)

// newOpenAIWSDialAuthFailover converts an upstream WS 401/403 handshake into
// the same account-failover contract used by HTTP inference. It deliberately
// does not expose the dialer's transport error, which can otherwise be written
// as JSON before the outer streaming handler emits response.failed.
func (s *OpenAIGatewayService) newOpenAIWSDialAuthFailover(
	ctx context.Context,
	account *domain.Account,
	canonicalModel string,
	wsErr error,
) *domain.UpstreamFailoverError {
	if wsErr == nil {
		return nil
	}
	var fallbackErr *openaiws.OpenAIWSFallbackError
	var dialErr *openaiws.OpenAIWSDialError
	if errors.As(wsErr, &fallbackErr) && fallbackErr != nil {
		if strings.TrimPrefix(strings.TrimSpace(fallbackErr.Reason), "prewarm_") != "auth_failed" {
			return nil
		}
		if !errors.As(fallbackErr.Err, &dialErr) || dialErr == nil {
			return nil
		}
	} else if !errors.As(wsErr, &dialErr) || dialErr == nil {
		return nil
	}
	statusCode := openaiws.OpenAIWSDialAuthStatus(wsErr)
	if statusCode == 0 {
		return nil
	}

	responseBody := append([]byte(nil), dialErr.ResponseBody...)
	if len(responseBody) == 0 {
		responseBody = []byte(`{"error":{"type":"upstream_error","message":"Upstream websocket authentication failed"}}`)
	}
	// Agent Identity owns its own task recovery/disable policy. A generic WS 401
	// must not accidentally run the OAuth token-invalid policy against it.
	if account != nil && !account.IsOpenAIAgentIdentity() {
		s.handleOpenAIAccountUpstreamError(
			ctx,
			account,
			statusCode,
			dialErr.ResponseHeaders,
			responseBody,
			canonicalModel,
		)
	}

	safeBody, marshalErr := gatewayprotocol.MarshalOpenAIUpstreamJSON(map[string]any{
		"error": map[string]any{
			"type":    "upstream_error",
			"message": openaiws.OpenAIWSAuthenticationFailureClientMessage,
		},
	})
	if marshalErr != nil {
		safeBody = []byte(`{"error":{"type":"upstream_error","message":"Upstream websocket authentication failed"}}`)
	}
	return &domain.UpstreamFailoverError{
		StatusCode:        statusCode,
		ResponseBody:      safeBody,
		ResponseHeaders:   openaiws.CloneHeader(dialErr.ResponseHeaders),
		Scope:             domain.GatewayFailureScopeAccount,
		NextAccountAction: domain.NextAccountRetry,
	}
}

// newOpenAIWSDialUsageLimitFailover handles only a structured pre-submit
// usage_limit_reached 429. Ordinary rate-limit 429s keep their existing path.
func (s *OpenAIGatewayService) newOpenAIWSDialUsageLimitFailover(
	ctx context.Context,
	account *domain.Account,
	canonicalModel string,
	wsErr error,
) *domain.UpstreamFailoverError {
	var dialErr *openaiws.OpenAIWSDialError
	if !errors.As(wsErr, &dialErr) || dialErr.StatusCode != http.StatusTooManyRequests || !gatewayprotocol.IsOpenAIUsageLimitReachedError(dialErr.ResponseBody) {
		return nil
	}
	return s.newOpenAIWSUsageLimitFailover(ctx, account, canonicalModel, dialErr.ResponseHeaders, dialErr.ResponseBody)
}

func (s *OpenAIGatewayService) newOpenAIWSUsageLimitFailover(ctx context.Context, account *domain.Account, canonicalModel string, headers http.Header, body []byte) *domain.UpstreamFailoverError {
	codeRaw, typeRaw, messageRaw := openaiws.ParseOpenAIWSErrorEventFields(body)
	responseBody := append([]byte(nil), body...)
	responseHeaders := openaiws.CloneHeader(headers)
	s.persistOpenAIWSRateLimitSignal(ctx, account, responseHeaders, responseBody, codeRaw, typeRaw, messageRaw, canonicalModel)

	return &domain.UpstreamFailoverError{
		StatusCode:              http.StatusTooManyRequests,
		ResponseBody:            responseBody,
		ResponseHeaders:         responseHeaders,
		UpstreamRetryAfter:      gatewayprotocol.OpenAIUpstreamRetryAfterDelay(responseHeaders, responseBody),
		StreamUsageLimitReached: true,
		Scope:                   domain.GatewayFailureScopeAccount,
		NextAccountAction:       domain.NextAccountRetry,
	}
}

// response.status 是 Responses 生命周期，其余显式 HTTP 状态必须一致。
func explicitHTTPWSQuotaRejection(message []byte) bool {
	if !gatewayprotocol.IsOpenAIUsageLimitReachedError(message) {
		return false
	}
	root := gjson.ParseBytes(message)
	if hasDuplicateJSONObjectKeys(root) || hasDuplicateJSONObjectKeys(root.Get("response")) ||
		hasDuplicateJSONObjectKeys(root.Get("error")) || hasDuplicateJSONObjectKeys(root.Get("response.error")) ||
		(root.Get("error").IsObject() && root.Get("response.error").IsObject()) {
		return false
	}
	for _, key := range []string{"status", "status_code", "error.status", "error.status_code", "response.status_code", "response.error.status", "response.error.status_code"} {
		if status := root.Get(key); status.Exists() && status.Raw != "429" {
			return false
		}
	}
	return true
}

// 已提交的 WS 请求只有在明确拒绝、无执行迹象且不依赖原账号时才可重新调度。
func (r *openAIWSResponseRelay) canRescheduleHTTPWSQuota(message []byte) bool {
	if r.attempt != 1 || r.previousResponseID != "" || r.preferredConnID != "" || r.turnState != "" ||
		!r.canReplay() || ops.IsResponseCommitted(r.c) || openAIResponseFailureReportsUsage(message) || openAIJSONFailureHasSemanticOutput(message) {
		return false
	}
	route := currentHTTPWSSession(r.c)
	return !route.recovering && openAIOriginalRequestReplaySafe(r.c) && openAIPlainTextReplayBody(route.originalBody) &&
		openaiws.OpenAIWSHTTPReplaySafeBody(r.httpWSSessionPlan.Payload) && !openAIRequestNeedsOriginalAccount(r.requestBody)
}

func (r *openAIWSResponseRelay) handleHTTPWSQuotaRejection(message []byte, eventType string, onlyPreamble bool) error {
	// 成功握手的头不是当前帧的限流快照，只持久化事件自身报告的额度。
	failure := r.service.newOpenAIWSUsageLimitFailover(r.ctx, r.account, r.mappedModel, nil, openAICapacityShedRuleBody(message))
	StopOpenAICompactSSEKeepaliveCommitted(r.c)
	if onlyPreamble && !r.c.Writer.Written() && r.canRescheduleHTTPWSQuota(message) {
		r.c.Writer.Header().Del(openaiws.OpenAIWSTurnStateHeader)
		return failure
	}
	const detail = "The usage limit has been reached"
	if !r.clientDisconnected && r.ctx.Err() == nil {
		ops.MarkResponseCommitted(r.c)
		ops.MarkOpsStreamFailure(r.c, "rate_limit_error", "usage_limit_reached", detail, http.StatusTooManyRequests)
		if eventType == "response.failed" {
			r.sendStreamEvent(message, eventType, false, true)
		} else {
			r.flushBufferedStreamEvents("quota_failure", false)
			r.finishStreamProjection()
			writeOpenAIResponsesFailureEvent(r.c, "usage_limit_reached", detail, r.delivered)
		}
	}
	return errors.New("openai ws: usage_limit_reached")
}
