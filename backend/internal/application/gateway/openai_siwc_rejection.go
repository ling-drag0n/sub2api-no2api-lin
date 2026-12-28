package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAISIWCPermissionCode                                 = "subscription_sharing_user_not_eligible"
	openAISIWCCapabilityCode                                 = "subscription_sharing_unsupported_capability"
	siwcCapabilityMismatchReason domain.GatewayFailureReason = "openai_siwc_capability_mismatch"
)

type siwcRejection struct {
	status        int
	code, message string
	account       *domain.Account
	evidence      SIWCCapabilityMask
	usage         *domain.OpenAIUsage
	replayUnsafe  bool
}

func (e *siwcRejection) Error() string { return "SIWC upstream rejection: " + e.code }

func (e *siwcRejection) capabilityMismatch() bool {
	return e != nil && (e.code == openAISIWCCapabilityCode || e.code == "codex_unsupported_capability")
}

func (e *siwcRejection) sharingLimit() bool {
	return e != nil && e.code == gatewayprotocol.SIWCUsageLimitCode
}

func (e *siwcRejection) maySwitch() bool {
	return e.capabilityMismatch() || (e.sharingLimit() && !e.replayUnsafe)
}

// 能力不匹配只影响本次请求。共享额度耗尽属于账号，不得在原账号重放。
func (e *siwcRejection) failoverError() *domain.UpstreamFailoverError {
	if !e.maySwitch() {
		return nil
	}
	body, _ := json.Marshal(gin.H{
		"error": gin.H{"code": e.code, "message": e.message},
	})
	failure := &domain.UpstreamFailoverError{
		StatusCode:        e.status,
		ResponseBody:      body,
		Scope:             domain.GatewayFailureScopeRequest,
		Reason:            siwcCapabilityMismatchReason,
		NextAccountAction: domain.NextAccountRetry,
		ClientStatusCode:  e.status,
		ClientMessage:     e.message,
	}
	if e.sharingLimit() {
		failure.Scope = domain.GatewayFailureScopeAccount
		failure.Reason = gatewayprotocol.SIWCUsageLimitCode
		failure.StreamUsageLimitReached = true
	}
	return failure
}

func siwcFailover(c *gin.Context, e *siwcRejection) *domain.UpstreamFailoverError {
	failover := e.failoverError()
	if failover != nil && c != nil {
		c.Set(ops.OpsUpstreamErrorDetailKey, "")
	}
	return failover
}

// 先处理账号级状态，是否能换号由各传输路径按下游是否已有输出决定。
func (s *OpenAIGatewayService) observeSIWCRejection(c *gin.Context, account *domain.Account, status int, body []byte) *siwcRejection {
	rejection := classifySIWCRejection(account, status, body)
	if !rejection.sharingLimit() {
		return rejection
	}
	ctx := context.Background()
	if c != nil {
		if c.Request != nil {
			ctx = c.Request.Context()
		}
		ops.InternalSetOpsUpstreamError(c, rejection.status, rejection.code, "")
		c.Set(ops.OpsUpstreamErrorDetailKey, "")
		ops.AppendOpsUpstreamError(c, domain.OpsUpstreamErrorEvent{
			Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
			UpstreamStatusCode: rejection.status, Kind: "http_error", Message: rejection.code,
		})
	}
	if s != nil && gatewayprotocol.PauseSIWCUsageLimit(ctx, s.accountRepo, account) == nil {
		s.BlockAccountScheduling(account, time.Time{}, domain.AccountPauseSourceSIWCUsageLimit)
	}
	return rejection
}

// 资格、额度和能力拒绝只读取已知错误字段。流内错误
// 可以没有 HTTP 状态，显式状态优先。普通 delta 和自由文本不参与判断。
func classifySIWCRejection(account *domain.Account, status int, body []byte) *siwcRejection {
	if account == nil || !account.IsOpenAISIWC() {
		return nil
	}
	if gatewayprotocol.IsSIWCUsageLimitError(body) {
		rejection := &siwcRejection{
			status: http.StatusTooManyRequests, code: gatewayprotocol.SIWCUsageLimitCode,
			message: "Subscription sharing usage limit reached.", account: account,
			replayUnsafe: openAIJSONFailureHasSemanticOutput(body) || openAIResponseFailureReportsUsage(body),
		}
		// 终态本身也可能携带已计费用量。即使首字还未写出也不重放。
		if usage, ok := gatewayprotocol.ExtractOpenAIUsageFromJSONBytes(body); ok && openAIResponseHasReportedUsage(&usage) {
			rejection.usage = &usage
			rejection.replayUnsafe = true
		}
		return rejection
	}
	if status == http.StatusOK {
		if typ := gjson.GetBytes(body, "type").Str; typ != "" && typ != "error" && typ != "response.failed" {
			return nil
		}
		if _, failed := extractOpenAIJSONFailureEnvelope(body); !failed {
			return nil
		}
		status = openAIWSEventStatus(body)
	} else if !gjson.ValidBytes(body) {
		return nil
	}
	code := firstSIWCJSONCode(body)
	if (status == 0 || status == http.StatusForbidden || status == http.StatusBadGateway) && code == openAISIWCPermissionCode {
		return &siwcRejection{
			status: http.StatusForbidden, code: openAISIWCPermissionCode,
			message: "Subscription sharing is unavailable for this account.", account: account,
		}
	}
	if (status == 0 || status == http.StatusBadRequest) &&
		(code == openAISIWCCapabilityCode || code == "codex_unsupported_capability") {
		return &siwcRejection{
			status: http.StatusBadRequest, code: code,
			message: "This account does not support the requested capability.", account: account,
			evidence: inferSIWCCapabilityEvidence(body),
		}
	}
	return nil
}

// firstSIWCJSONCode reads only provider-defined machine-code fields. Free-form
// messages are deliberately excluded so an arbitrary upstream error cannot be
// mistaken for a SIWC permission or capability rejection.
func firstSIWCJSONCode(body []byte) string {
	for _, path := range []string{
		"error.code", "error.upstream_error.code", "response.error.code",
		"detail.code", "code", "error.type", "error.upstream_error.type",
		"response.error.type",
	} {
		if value := gjson.GetBytes(body, path); value.Type == gjson.String {
			if code := strings.ToLower(strings.TrimSpace(value.Str)); code != "" {
				switch code {
				case openAISIWCPermissionCode, openAISIWCCapabilityCode, "codex_unsupported_capability":
					return code
				}
			}
		}
	}
	return ""
}

func inferSIWCCapabilityEvidence(body []byte) SIWCCapabilityMask {
	param := strings.ToLower(strings.TrimSpace(firstSIWCJSONField(body, "error.param", "response.error.param", "detail.param", "param")))
	message := strings.ToLower(strings.TrimSpace(firstSIWCJSONField(body, "error.message", "response.error.message", "detail.message", "message")))

	// A provider parameter is stronger evidence than a human-readable message,
	// but contradictory markers remain unknown rather than being guessed.
	var paramEvidence SIWCCapabilityMask
	switch param {
	case "max_tool_calls":
		paramEvidence = SIWCCapabilityMaxToolCalls
	case "item_reference":
		paramEvidence = SIWCCapabilityItemReference
	case "tools":
		paramEvidence = SIWCCapabilityHostedTools
	case "input":
		if strings.Contains(message, "agent_message") || strings.Contains(message, "configuration_update") || strings.Contains(message, "unsupported input") {
			paramEvidence = SIWCCapabilityUnsupportedInput
		}
	}

	// Message matching is only used after the provider has already supplied a
	// known SIWC capability code. Require one unambiguous capability marker.
	markers := []struct {
		mask SIWCCapabilityMask
		text string
	}{
		{SIWCCapabilityMaxToolCalls, "max_tool_calls"},
		{SIWCCapabilityItemReference, "item_reference"},
		{SIWCCapabilityHostedTools, "hosted tool"},
		{SIWCCapabilityHostedTools, "unsupported tool"},
		{SIWCCapabilityHostedTools, "tool_search"},
		{SIWCCapabilityHostedTools, "image_generation"},
		{SIWCCapabilityHostedTools, "code_interpreter"},
		{SIWCCapabilityUnsupportedInput, "agent_message"},
		{SIWCCapabilityUnsupportedInput, "configuration_update"},
		{SIWCCapabilityUnsupportedInput, "unsupported input"},
		{SIWCCapabilityMultimodal, "input_image"},
		{SIWCCapabilityMultimodal, "input_file"},
		{SIWCCapabilityMultimodal, "image input"},
		{SIWCCapabilityMultimodal, "file input"},
		{SIWCCapabilityMultimodal, "multimodal"},
	}
	var evidence SIWCCapabilityMask
	for _, marker := range markers {
		if strings.Contains(message, marker.text) {
			if evidence != 0 && evidence != marker.mask {
				return 0 // 多种归因同时出现，不猜其中一项。
			}
			evidence = marker.mask
		}
	}
	if paramEvidence != 0 && evidence != 0 && paramEvidence != evidence {
		return 0
	}
	if paramEvidence != 0 {
		return paramEvidence
	}
	return evidence
}

func firstSIWCJSONField(body []byte, paths ...string) string {
	for _, path := range paths {
		if value := gjson.GetBytes(body, path); value.Type == gjson.String && value.Str != "" {
			return value.Str
		}
	}
	return ""
}

func (s *OpenAIGatewayService) siwcEventRejection(c *gin.Context, account *domain.Account, eventType string, body []byte) *siwcRejection {
	// Some upstreams omit `type` on a failed SSE data frame. The structured
	// failure-envelope check below keeps ordinary deltas out of this path.
	if eventType != "" && eventType != "error" && eventType != "response.failed" {
		return nil
	}
	return s.observeSIWCRejection(c, account, http.StatusOK, body)
}

// 共享额度拒绝在判定能否重放时已经读过用量，脱敏帧不再携带这些字段。
func (e *siwcRejection) captureStreamUsage(body []byte, dst *domain.OpenAIUsage) {
	if e.sharingLimit() {
		if e.usage != nil {
			*dst = *e.usage
		}
	} else if usage, ok := gatewayprotocol.ExtractOpenAIUsageFromJSONBytes(body); ok {
		*dst = usage
	}
}

func (e *siwcRejection) markLimitStreamFailure(c *gin.Context) {
	ops.MarkOpsStreamFailure(c, "rate_limit_error", e.code, e.message, e.status)
}

func (e *siwcRejection) writeHTTP(c *gin.Context, upstreamStatus int) error {
	if e != nil && e.code == openAISIWCCapabilityCode && e.account != nil {
		learnSIWCCapabilityEvidence(c, e.account, e.evidence)
	}
	if c != nil && c.Writer != nil {
		if e.sharingLimit() {
			upstreamStatus = e.status
			if gatewaySSEStarted(c) {
				e.markLimitStreamFailure(c)
			}
		}
		ops.InternalSetOpsUpstreamError(c, upstreamStatus, e.code, "")
		c.Set(ops.OpsUpstreamErrorDetailKey, "")
		writeSIWCError(c, e.status, e.code, e.message, "")
	}
	return e
}

func writeSIWCError(c *gin.Context, status int, code, message, param string) {
	if gatewaySSEStarted(c) && c.Request != nil && c.Request.URL != nil && strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/chat/completions") {
		ops.MarkResponseCommitted(c)
		ops.MarkOpsStreamError(c, code, message, status)
		_, _ = io.WriteString(c.Writer, buildChatStreamErrorSSE(code, message)+"data: [DONE]\n\n")
		c.Writer.Flush()
		return
	}
	if writeOpenAIResponsesErrorAfterKeepalive(c, status, code, message) {
		return
	}
	if gatewaySSEStarted(c) {
		writeResponsesError(c, status, code, message)
		return
	}
	ops.MarkResponseCommitted(c)
	c.Header("Content-Type", "application/json; charset=utf-8")
	detail := gin.H{"type": "invalid_request_error", "code": code, "message": message}
	if status == http.StatusForbidden {
		detail["type"] = "permission_error"
	} else if status == http.StatusTooManyRequests {
		detail["type"] = "rate_limit_error"
	}
	if param != "" {
		detail["param"] = param
	}
	c.JSON(status, gin.H{"error": detail})
}

// 只重建下行错误事件。调用方在替换前从原始事件采集用量。
func (e *siwcRejection) clientEvent(raw []byte) []byte {
	detail := gin.H{"type": "upstream_error", "code": e.code, "message": e.message}
	if e.sharingLimit() {
		detail["type"] = "rate_limit_error"
	}
	event := gin.H{"type": "error", "status": e.status, "error": detail}
	if gjson.GetBytes(raw, "type").Str == "response.failed" {
		response := gin.H{"object": "response", "status": "failed", "error": detail}
		if id := gjson.GetBytes(raw, "response.id").Str; id != "" {
			response["id"] = id
		}
		event = gin.H{"type": "response.failed", "response": response}
	}
	body, _ := json.Marshal(event)
	return body
}
