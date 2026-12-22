package protocol

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// ProbeUpstreamError 携带本次响应供调度器判断。历史和日志只取 Error() 的固定分类。
type ProbeUpstreamError struct {
	Status  int
	Code    string
	Headers http.Header `json:"-"`
	Body    []byte      `json:"-"`
}

func (e *ProbeUpstreamError) Error() string {
	if e.Status == 0 {
		return "Upstream stream error"
	}
	if e.Code == "" {
		return fmt.Sprintf("API returned %d", e.Status)
	}
	return fmt.Sprintf("API returned %d: %s", e.Status, e.Code)
}

func NewProbeUpstreamError(status int, headers http.Header, body []byte) *ProbeUpstreamError {
	code := ExtractUpstreamErrorCode(body)
	if code == "" {
		code = gjson.GetBytes(body, "error.type").String()
	}
	switch code {
	case "token_revoked", "token_invalidated", "token_expired", "invalid_api_key",
		"deactivated_workspace", "ip_not_authorized", "workspace_ip_not_authorized", "validate_whitelist_failed",
		"usage_limit_reached", "rate_limit_exceeded", "overloaded", "insufficient_scope", "model_not_supported":
	case "unsupported_model":
		code = "model_not_supported"
	case "missing_scope":
		code = "insufficient_scope"
	default:
		code = ""
		if status == http.StatusUnauthorized && IsOpenAITokenRevoked(body) {
			code = "token_revoked"
		} else if status == http.StatusBadRequest {
			message := strings.ToLower(gjson.GetBytes(body, "error.message").String())
			if strings.Contains(message, "unsupported model") || strings.Contains(message, "model") && strings.Contains(message, "not supported") {
				code = "model_not_supported"
			}
		}
	}
	return &ProbeUpstreamError{Status: status, Code: code, Headers: headers, Body: body}
}

// NewProbeStreamError 只处理协议的错误事件，不从回答内容或自由文本猜测状态码。
func NewProbeStreamError(event string) *ProbeUpstreamError {
	body := []byte(event)
	if response := gjson.Get(event, "response"); response.IsObject() {
		body = []byte(response.Raw)
	} else if !gjson.Get(event, "error").Exists() && gjson.Get(event, "type").String() == "error" {
		body = []byte(`{"error":` + event + `}`)
	}
	// Gemini 流内的 error.code 是数值型 HTTP 状态，外层响应本身仍是 200。
	if code := gjson.GetBytes(body, "error.code"); code.Type == gjson.Number && code.Num >= 400 && code.Num <= 599 && code.Num == float64(code.Int()) {
		return NewProbeUpstreamError(int(code.Int()), nil, body)
	}
	err := NewProbeUpstreamError(0, nil, body)
	switch err.Code {
	case "token_revoked", "token_invalidated", "token_expired", "invalid_api_key":
		err.Status = http.StatusUnauthorized
	case "deactivated_workspace":
		err.Status = http.StatusPaymentRequired
	case "usage_limit_reached", "rate_limit_exceeded":
		err.Status = http.StatusTooManyRequests
	case "model_not_supported":
		err.Status = http.StatusBadRequest
	case "insufficient_scope":
		err.Status = http.StatusForbidden
	case "overloaded":
		err.Status = 529
	}
	return err
}
