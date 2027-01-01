package gateway

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Use the original failure frame for account policy. The HTTP 200 headers
// describe a successful stream and cannot establish an in-band 429 reset.
func (s *OpenAIGatewayService) applyCompatStreamTerminalAccountError(c *gin.Context, account *domain.Account, payload []byte, model string) bool {
	var state openAIStreamRuleState
	return state.apply(s, c, account, payload, model)
}

func (r *openAIStreamRuleState) apply(s *OpenAIGatewayService, c *gin.Context, account *domain.Account, payload []byte, model string) bool {
	if GetOpsCyberPolicy(c) != nil {
		return false
	}
	if r != nil && r.handled {
		return r.blocked
	}
	if s == nil || s.rateLimitService == nil || account == nil || len(payload) == 0 || !gjson.ValidBytes(payload) ||
		gatewayprotocol.IsOpenAIUpstreamCapacityShedEvent(payload) || isOpenAIWorkspaceIPEvent(account, payload) {
		return false
	}
	if _, policy := openAIUpstreamPolicyErrorDetails(payload); policy || isOpenAIStreamDeterministicClientError(payload, extractOpenAISSEErrorMessage(payload)) {
		return false
	}
	status := openAIStreamUpstreamErrorStatus(payload)
	code := gatewayprotocol.OpenAIStreamFailedEventErrorCode(payload)
	if code == "" && gjson.GetBytes(payload, "type").Str == "error" {
		code = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "code").Str))
	}
	if status == 0 {
		switch {
		case openAIStreamCredentialError(code):
			status = http.StatusUnauthorized
		case code == "rate_limit_exceeded" || OpenAIStreamFailedEventSemanticStatus(payload, "") == http.StatusTooManyRequests:
			status = http.StatusTooManyRequests
		}
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = gatewayprotocol.FirstNonEmptyString(gjson.GetBytes(payload, "model").Str, gjson.GetBytes(payload, "response.model").Str)
	}
	// Ordinary permission denials are request-scoped. Only structured account
	// or credential failures may reach the built-in account policy.
	builtin := status == http.StatusUnauthorized || status == http.StatusTooManyRequests || status == 529 ||
		(status == http.StatusForbidden && openAIStreamAccountForbidden(code))
	if !builtin && !account.IsTempUnschedulableEnabled() {
		return false
	}
	if status == 0 {
		status = OpenAIStreamFailedEventSemanticStatus(payload, extractOpenAISSEErrorMessage(payload))
	}
	if !account.ShouldHandleErrorCode(status) {
		return false
	}
	var headers http.Header
	if status == http.StatusTooManyRequests && r != nil && r.pending.body != nil {
		r.pending.add(payload)
		headers = r.pending.schedulingHeaders(nil)
		payload = r.pending.body
		r.pending = openAIQuotaEvidence{}
	}
	var body []byte
	if field := gjson.GetBytes(payload, "error"); status == http.StatusTooManyRequests && field.Exists() {
		body = append(append([]byte(`{"error":`), field.Raw...), '}')
	} else {
		body = openAICapacityShedRuleBody(payload)
	}
	if len(body) == 0 {
		return false
	}
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	var blocked bool
	if account.IsTempUnschedulableEnabled() && scheduler.TempUnschedRulesApply(account, status, body, model) {
		stateCtx, cancel := gatewayprotocol.OpenAIAccountStateContext(ctx)
		blocked = s.rateLimitService.TryTempUnschedulable(stateCtx, account, status, headers, body, model)
		cancel()
	}
	if !blocked && builtin && s.rateLimitService.HasAccountRepository() {
		blocked = s.handleOpenAIAccountUpstreamError(ctx, account, status, headers, body, model)
	}
	if r != nil {
		r.handled, r.blocked = blocked || builtin, blocked
	}
	return blocked
}

func openAIStreamCredentialError(code string) bool {
	switch code {
	case "invalid_api_key", "token_invalidated", "token_revoked", "invalid_token", "authentication_error":
		return true
	}
	return false
}

func openAIStreamAccountForbidden(code string) bool {
	return isOpenAIUpstreamAccessStateCode(code) || code == "invalid_api_key" || code == "token_revoked"
}

func openAIStreamUpstreamErrorStatus(payload []byte) int {
	for _, path := range [...]string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status"} {
		if status := int(gjson.GetBytes(payload, path).Int()); status >= 400 && status <= 599 {
			return status
		}
	}
	return 0
}

// An upstream may send error followed by response.failed for one failure.
// Keep the result on this attempt, never on the reused Gin context.
type openAIStreamRuleState struct {
	handled          bool
	blocked          bool
	pending          openAIQuotaEvidence
	preambleProgress bool
}

func (r *openAIStreamRuleState) observePreamble(eventType string, payload []byte) {
	if !r.preambleProgress && openAIStreamEventIsPreambleTrimmed(eventType) {
		r.preambleProgress = openAIFrameHasProgress(payload)
	}
}

// 只暂存未计量的额度提示，避免把上游随后已恢复的错误发给客户端。
func (r *openAIStreamRuleState) stageQuota(payload []byte) bool {
	if !openAIStreamBareQuotaErrorEvent(payload) || openAIFrameHasProgress(payload) {
		return false
	}
	r.pending.add(payload)
	return true
}

func (r *openAIStreamRuleState) flushPending(s *OpenAIGatewayService, c *gin.Context, account *domain.Account, model string) {
	if r.pending.body != nil {
		r.apply(s, c, account, r.pending.body, model)
	}
}

// 一轮只保留一份额度证据。Retry-After 可以延长等待，但不能替代模型窗口的 reset。
type openAIQuotaEvidence struct {
	body    []byte
	resetAt time.Time
	retryAt time.Time
}

func (p *openAIQuotaEvidence) add(payload []byte) bool {
	if delay := gatewayprotocol.OpenAIUpstreamRetryAfterDelay(nil, payload); delay > 0 {
		if until := time.Now().Add(delay); until.After(p.retryAt) {
			p.retryAt = until
		}
	}
	reset := gatewayprotocol.OpenAI429QuotaResetTime(nil, payload)
	if !p.resetAt.IsZero() && (reset == nil || !reset.After(p.resetAt)) {
		return false
	}
	if reset != nil {
		p.resetAt = *reset
	}
	p.body = payload
	return true
}

func (p *openAIQuotaEvidence) schedulingHeaders(headers http.Header) http.Header {
	if delay := time.Until(p.retryAt); delay > 0 && delay > gatewayprotocol.OpenAIUpstreamRetryAfterDelay(headers, p.body) {
		headers = headers.Clone()
		if headers == nil {
			headers = make(http.Header)
		}
		headers.Set("Retry-After", strconv.FormatFloat(delay.Seconds(), 'f', -1, 64))
	}
	return headers
}

func (p *openAIQuotaEvidence) discardOnSuccess(terminal string) {
	if p.body != nil && (terminal == "response.completed" || terminal == "response.done") {
		*p = openAIQuotaEvidence{}
	}
}
