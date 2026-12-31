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
	openAISIWCPermissionCode                                       = "subscription_sharing_user_not_eligible"
	openAISIWCCapabilityCode                                       = "subscription_sharing_unsupported_capability"
	OpenAISIWCCapabilityMismatchReason domain.GatewayFailureReason = "openai_siwc_capability_mismatch"
)

type siwcRejection struct {
	status        int
	code, message string
	evidence      SIWCCapabilityMask
	usage         *domain.OpenAIUsage
	replayUnsafe  bool
}

func (e *siwcRejection) Error() string { return "SIWC upstream rejection: " + e.code }

func (e *siwcRejection) capabilityMismatch() bool {
	return e != nil && (e.code == openAISIWCCapabilityCode || e.code == "codex_unsupported_capability" || e.evidence&SIWCCapabilityMultimodal != 0)
}

func (e *siwcRejection) sharingLimit() bool {
	return e != nil && e.code == gatewayprotocol.SIWCUsageLimitCode
}

func (e *siwcRejection) maySwitch() bool {
	return e != nil && !e.replayUnsafe && (e.capabilityMismatch() || e.sharingLimit())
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
		Reason:            OpenAISIWCCapabilityMismatchReason,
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
	rejection := classifySIWCDispatchRejection(c, account, status, body)
	if rejection.sharingLimit() {
		s.observeSIWCUsageLimit(c, account, rejection)
	}
	return rejection
}

func (s *OpenAIGatewayService) observeSIWCUsageLimit(c *gin.Context, account *domain.Account, rejection *siwcRejection) {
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
}

// 资格、额度和能力拒绝只读取已知错误字段。流内错误
// 可以没有 HTTP 状态，显式状态优先。普通 delta 和自由文本不参与判断。
func classifySIWCRejection(account *domain.Account, status int, body []byte) *siwcRejection {
	return classifySIWCDispatchRejection(nil, account, status, body)
}

func classifySIWCDispatchRejection(c *gin.Context, account *domain.Account, status int, body []byte) *siwcRejection {
	rejection := parseSIWCRejection(c, account, status, body)
	if rejection == nil {
		return nil
	}
	// HTTP 在脱敏前保留执行证据，已执行的请求不重放、不更新能力缓存。
	if usage, ok := gatewayprotocol.ExtractOpenAIUsageFromJSONBytes(body); ok && openAIResponseHasReportedUsage(&usage) {
		rejection.usage = &usage
	}
	rejection.replayUnsafe = rejection.usage != nil || openAIResponseFailureReportsUsage(body) || openAIJSONFailureHasSemanticOutput(body)
	if rejection.replayUnsafe {
		rejection.evidence = 0
	}
	return rejection
}

// 分类只读取业务错误。WS 中继已逐帧计量，不再从错误信封提取另一份用量。
func parseSIWCRejection(c *gin.Context, account *domain.Account, status int, body []byte) *siwcRejection {
	if account == nil || !account.IsOpenAISIWC() {
		return nil
	}
	if gatewayprotocol.IsSIWCUsageLimitError(body) {
		return &siwcRejection{
			status: http.StatusTooManyRequests, code: gatewayprotocol.SIWCUsageLimitCode,
			message: "Subscription sharing usage limit reached.",
		}
	}
	var eventType string
	if status == http.StatusOK {
		eventType = gjson.GetBytes(body, "type").Str
		if eventType != "" && eventType != "error" && eventType != "response.failed" {
			return nil
		}
		status = openAIWSEventStatus(body)
		if _, failed := extractOpenAIJSONFailureEnvelope(body); !failed {
			// 无 type 的 WS 错误也可直接携带数值状态和 error 对象。
			if status < http.StatusBadRequest || !gjson.ValidBytes(body) || !gjson.GetBytes(body, "error").IsObject() {
				return nil
			}
		}
	} else if !gjson.ValidBytes(body) {
		return nil
	}
	code := firstSIWCJSONCode(body)
	if (status == 0 || status == http.StatusForbidden || status == http.StatusBadGateway) && code == openAISIWCPermissionCode {
		return &siwcRejection{
			status: http.StatusForbidden, code: openAISIWCPermissionCode,
			message: "Subscription sharing is unavailable for this account.",
		}
	}
	if (status == 0 || status == http.StatusBadRequest) &&
		(code == openAISIWCCapabilityCode || code == "codex_unsupported_capability") {
		return &siwcRejection{
			status: http.StatusBadRequest, code: code,
			message:  "This account does not support the requested capability.",
			evidence: inferSIWCCapabilityEvidence(body),
		}
	}
	// 只有明确的失败事件才可补足缺失状态，保留上游显式状态。
	if status == 0 && eventType != "" {
		status = http.StatusBadRequest
	}
	if c != nil && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
		return siwcMultimodalRejection(c, account, status, body)
	}
	return nil
}

// 参考 kiss-kedaya/sub2api #1170、#1192，只处理实际发送图片或文件的请求。
// 上游通用错误不能污染纯文本请求，也不把原始错误内容回显给客户端。
func siwcMultimodalRejection(c *gin.Context, account *domain.Account, status int, body []byte) *siwcRejection {
	value, _ := c.Get(siwcCapabilityDispatchKey)
	dispatch, _ := value.(siwcCapabilityDispatch)
	if dispatch.accountID != account.ID || dispatch.mask&SIWCCapabilityMultimodal == 0 {
		return nil
	}
	requested := dispatch.mask & SIWCCapabilityMultimodal
	code := strings.ToLower(strings.TrimSpace(firstSIWCJSONField(body, "error.code", "response.error.code", "detail.code", "code")))
	var evidence SIWCCapabilityMask
	switch code {
	case "image_input_not_supported", "vision_not_supported":
		evidence = SIWCCapabilityImage
	case "file_input_not_supported":
		evidence = SIWCCapabilityFile
	case "multimodal_not_supported":
		if requested != SIWCCapabilityMultimodal {
			evidence = requested
		}
	case "", "invalid_request_error", "invalid_parameter", "unsupported_parameter", "unsupported_value":
		message := firstSIWCJSONField(body, "error.message", "response.error.message", "detail.message", "message")
		evidence = siwcMediaMessageEvidence(message, requested)
		code = "multimodal_not_supported"
	}
	if evidence&requested == 0 {
		return nil
	}
	return &siwcRejection{
		status: status, code: code, evidence: evidence,
		message: "This account does not support image or file input.",
	}
}

// 只匹配完整的拒绝语句。后面带尺寸、格式、detail 等限定条件时不推断账号能力。
func siwcMediaMessageEvidence(message string, requested SIWCCapabilityMask) SIWCCapabilityMask {
	message = strings.TrimRight(strings.ToLower(strings.TrimSpace(message)), ".。!")
	endsWith := func(phrases ...string) bool {
		for _, phrase := range phrases {
			if strings.HasSuffix(message, phrase) {
				return true
			}
		}
		return false
	}
	switch {
	case endsWith("only supports text input", "supports only text input", "仅支持纯文本"):
		return SIWCCapabilityMultimodal
	case endsWith("does not support image input", "does not support images", "does not support input_image",
		"image input is not supported", "image input not supported", "images are not supported",
		"does not support image_url", "image_url is not supported", "input_image is not supported",
		"image input is unsupported", "input_image is unsupported", "image content is not supported",
		"does not support vision", "vision is not supported", "vision not supported",
		"not a vision model", "不支持视觉输入", "不支持图片输入", "不支持图像输入"):
		return SIWCCapabilityImage
	case endsWith("does not support file input", "file input is not supported", "input_file is not supported",
		"file input is unsupported", "input_file is unsupported", "不支持文件输入"):
		return SIWCCapabilityFile
	case requested != SIWCCapabilityMultimodal && endsWith("does not support multimodal", "multimodal input is not supported",
		"multimodal is not supported", "multimodal not supported", "model is not multimodal", "不支持多模态"):
		return requested
	}
	return 0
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
	}
	evidence := siwcMediaMessageEvidence(message, 0)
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

func (e *siwcRejection) captureStreamUsage(dst *domain.OpenAIUsage) {
	if e.usage != nil {
		*dst = *e.usage
	}
}

func (e *siwcRejection) errorType() string {
	switch e.status {
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "invalid_request_error"
	}
}

func (e *siwcRejection) markStreamFailure(c *gin.Context) {
	ops.MarkOpsStreamFailure(c, e.errorType(), e.code, e.message, e.status)
}

func (e *siwcRejection) writeAnthropic(c *gin.Context) {
	if gatewaySSEStarted(c) {
		e.markStreamFailure(c)
	}
	writeAnthropicError(c, e.status, e.errorType(), e.message)
}

func (e *siwcRejection) writeHTTP(c *gin.Context, upstreamStatus int) error {
	if c != nil && c.Writer != nil {
		if e.sharingLimit() {
			upstreamStatus = e.status
			if gatewaySSEStarted(c) {
				e.markStreamFailure(c)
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
	switch status {
	case http.StatusForbidden:
		detail["type"] = "permission_error"
	case http.StatusTooManyRequests:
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
