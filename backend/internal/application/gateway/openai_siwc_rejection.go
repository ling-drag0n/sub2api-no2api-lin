package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAISIWCPermissionCode = "subscription_sharing_user_not_eligible"
	openAISIWCCapabilityCode = "subscription_sharing_unsupported_capability"
)

type siwcRejection struct {
	status        int
	code, message string
	account       *domain.Account
	evidence      SIWCCapabilityMask
}

func (e *siwcRejection) Error() string { return "SIWC upstream rejection: " + e.code }

// ranxi 的资格拒绝和 kiss 的能力拒绝只读取已知错误字段。流内错误
// 可以没有 HTTP 状态，显式状态优先。普通 delta 和自由文本不参与判断。
func classifySIWCRejection(account *domain.Account, status int, body []byte) *siwcRejection {
	if account == nil || !account.IsOpenAISIWC() {
		return nil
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
	if status == 0 || status == http.StatusForbidden || status == http.StatusBadGateway {
		for _, path := range []string{"error.code", "error.type", "error.upstream_error.code", "error.upstream_error.type", "response.error.code", "response.error.type", "code"} {
			if gjson.GetBytes(body, path).Str == openAISIWCPermissionCode {
				return &siwcRejection{http.StatusForbidden, openAISIWCPermissionCode, "Subscription sharing is unavailable for this account.", account, 0}
			}
		}
	}
	if status == 0 || status == http.StatusBadRequest {
		for _, path := range []string{"error.code", "response.error.code", "detail.code", "code"} {
			code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).Str))
			if code == openAISIWCCapabilityCode || code == "codex_unsupported_capability" {
				evidence := inferSIWCCapabilityEvidence(body)
				return &siwcRejection{http.StatusBadRequest, code, "This account does not support the requested capability.", account, evidence}
			}
		}
	}
	return nil
}

func inferSIWCCapabilityEvidence(body []byte) SIWCCapabilityMask {
	param := strings.ToLower(strings.TrimSpace(firstSIWCJSONField(body, "error.param", "response.error.param", "detail.param", "param")))
	message := strings.ToLower(strings.TrimSpace(firstSIWCJSONField(body, "error.message", "response.error.message", "detail.message", "message")))
	var evidence SIWCCapabilityMask
	if param == "max_tool_calls" || strings.Contains(message, "max_tool_calls") {
		evidence |= SIWCCapabilityMaxToolCalls
	}
	if param == "item_reference" || strings.Contains(message, "item_reference") {
		evidence |= SIWCCapabilityItemReference
	}
	if param == "tools" || strings.Contains(message, "hosted tool") || strings.Contains(message, "unsupported tool") || strings.Contains(message, "tool_search") || strings.Contains(message, "image_generation") || strings.Contains(message, "code_interpreter") {
		evidence |= SIWCCapabilityHostedTools
	}
	if param == "input" && (strings.Contains(message, "agent_message") || strings.Contains(message, "configuration_update") || strings.Contains(message, "unsupported input")) {
		evidence |= SIWCCapabilityUnsupportedInput
	}
	if strings.Contains(message, "input_image") || strings.Contains(message, "input_file") || strings.Contains(message, "image input") || strings.Contains(message, "file input") || strings.Contains(message, "multimodal") {
		evidence |= SIWCCapabilityMultimodal
	}
	if evidence&(evidence-1) != 0 {
		return 0 // 多种归因同时出现，不猜其中一项。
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

func siwcEventRejection(account *domain.Account, eventType string, body []byte) *siwcRejection {
	// Some upstreams omit `type` on a failed SSE data frame. The structured
	// failure-envelope check below keeps ordinary deltas out of this path.
	if eventType != "" && eventType != "error" && eventType != "response.failed" {
		return nil
	}
	return classifySIWCRejection(account, http.StatusOK, body)
}

func (e *siwcRejection) writeHTTP(c *gin.Context, upstreamStatus int) error {
	if e != nil && e.code == openAISIWCCapabilityCode && e.account != nil {
		learnSIWCCapabilityEvidence(c, e.account, e.evidence)
	}
	if c != nil && c.Writer != nil {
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
	}
	if param != "" {
		detail["param"] = param
	}
	c.JSON(status, gin.H{"error": detail})
}

// 只重建下行错误事件。调用方在替换前从原始事件采集用量。
func (e *siwcRejection) clientEvent(raw []byte) []byte {
	detail := gin.H{"type": "upstream_error", "code": e.code, "message": e.message}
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
