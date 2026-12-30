package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/tidwall/gjson"
)

const openAIHTTPWSSessionReplayReason = "http_ws_auto_continuation_miss"
const openAIHTTPWSSessionSizeReason = "http_ws_request_too_large"

// 仅恢复网关注入的增量锚点。原请求仍由外层持有，重试时原样重建完整
// WS 请求；客户端自己传入的 previous_response_id 不走这条恢复路径。
func (r *openAIWSResponseRelay) recoverHTTPWSSessionRejection(message []byte, eventType string) (bool, error) {
	if !r.httpWSSession || r.httpWSSessionPlan == nil ||
		(eventType != "error" && eventType != "response.failed") ||
		!r.canReplay() {
		return false, nil
	}
	code, kind, text := openaiws.ParseOpenAIWSErrorEventFields(message)
	reason, _ := openaiws.ClassifyOpenAIWSErrorEventFromRaw(code, kind, text)
	toolRejected := reason == "invalid_encrypted_content" && isEncryptedFunctionOutputError(text)
	if !toolRejected && r.attempt == 1 && openaiws.OpenAIWSPayloadString(r.requestBody, "previous_response_id") == "" {
		if repair := r.repairHTTPWSSession(message, reason, text); repair != nil {
			r.lease.MarkBroken()
			return false, repair
		}
	}
	if !r.httpWSSessionPlan.Delta && !r.prewarmContinuation {
		return false, nil
	}
	if reason != "previous_response_not_found" {
		// 裸参数错误还可能跟随携带用量的终态。只有真实失败终态，且完整
		// 原输入中确有被拒绝的调用及结果，才证明本次自动裁剪可以撤销。
		if toolRejected {
			if r.attempt != 1 || !r.httpWSSessionPlan.Delta || !isOpenAIStreamDeterministicClientError(message, text) ||
				!openAIOriginalRequestReplaySafe(r.c) || !openAIPairedToolResults(currentHTTPWSSession(r.c).originalBody, true) {
				return false, nil
			}
		} else if !httpWSSessionMissingToolInFullInput(r.requestBody, code, kind, text) {
			return false, nil
		}
		if eventType == "error" {
			// 等待确认失败，后续终态可能仍带用量。
			r.pendingHTTPWSSessionError = bytes.Clone(message)
			return true, nil
		}
	}
	// 外层保留了投影后的完整请求。新连接没有旧 checkpoint，会直接发送完整历史。
	r.lease.MarkBroken()
	return false, openaiws.WrapOpenAIWSFallback(openAIHTTPWSSessionReplayReason, errors.New(text))
}

func httpWSSessionMissingToolInFullInput(request map[string]any, code, kind, text string) bool {
	if (kind != "" && kind != "invalid_request_error") || (code != "" && code != "invalid_request_error") {
		return false
	}
	for _, tool := range []struct{ call, message string }{
		{"function_call", "No tool output found for function call "},
		{"custom_tool_call", "No tool output found for custom tool call "},
	} {
		if !strings.HasPrefix(text, tool.message) {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(text, tool.message), ".")
		if id == "" || strings.ContainsAny(id, " \r\n\t") {
			return false
		}
		input, err := json.Marshal(request["input"])
		if err != nil {
			return false
		}
		items, err := httpWSSessionInputItems(input)
		if err != nil || !httpWSSessionToolOutputsPaired(items, nil) {
			return false
		}
		for _, item := range items {
			if gjson.GetBytes(item, "type").Str == tool.call && gjson.GetBytes(item, "call_id").Str == id {
				return true
			}
		}
	}
	return false
}
