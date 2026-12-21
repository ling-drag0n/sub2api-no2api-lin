package gateway

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
)

type httpToolWireKey struct{}

// 只随当前 HTTP 转发传递，不携带历史、账号或 Gin 上下文。
type httpToolWireGuard struct {
	ids      []string
	restored bool
	used     atomic.Bool
}

// 在所有适配器改写后、压缩前检查实际要发送的内容。入口配对成功不代表
// 出站仍是一一对应，例如 call_x 和 fc_x 在某些适配器中都会变为 fc_x。
func validateHTTPToolWire(ctx context.Context, body []byte, chat bool) error {
	if ctx == nil {
		return nil
	}
	guard, _ := ctx.Value(httpToolWireKey{}).(*httpToolWireGuard)
	if guard == nil {
		return nil
	}
	if guard.restored && !guard.used.CompareAndSwap(false, true) {
		return newCodexContinuationTerminalError("Tool results were already forwarded. Check the previous request before resending.", nil)
	}
	root := jsonview.ParseRaw(body)
	if !hasDuplicateJSONObjectKeys(root) {
		if chat && !guard.restored && validHTTPChatPairs(root.Get("messages"), guard.ids) {
			return nil
		}
		if !chat {
			ids, problem := checkHTTPToolPairs(root.Get("input"), true)
			if problem == "" && matchingHTTPToolIDs(guard.ids, ids) {
				return nil
			}
		}
	}
	return &CodexContinuationTerminalError{
		HTTPStatus: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		Message:    "Tool calls and outputs could not be preserved one-to-one for this endpoint. Send complete calls with distinct call_id values and supported outputs.",
	}
}

func matchingHTTPToolIDs(expected, actual []string) bool {
	// 两端均由 checkHTTPToolPairs 生成；重复调用、重复结果和合并 ID 已在那里拒绝。
	if len(expected) != len(actual) {
		return false
	}
	for i, id := range expected {
		if actual[i] != id && actual[i] != sanitizeOpenAIResponsesCallID(id) && actual[i] != normalizeCodexCallID(id) {
			return false
		}
	}
	return true
}

func validHTTPChatPairs(messages gjson.Result, expected []string) bool {
	// 保留已回执的键，重复调用、重复结果和没有前置调用的结果均不合法。
	pending := make(map[string]bool, len(expected))
	valid := messages.IsArray()
	messages.ForEach(func(_, message gjson.Result) bool {
		if hasDuplicateJSONObjectKeys(message) {
			valid = false
			return false
		}
		switch message.Get("role").Str {
		case "assistant":
			message.Get("tool_calls").ForEach(func(_, call gjson.Result) bool {
				id := call.Get("id").Str
				_, exists := pending[id]
				fn := call.Get("function")
				valid = valid && id != "" && !exists && call.Get("type").Str == "function" &&
					fn.Get("name").Str != "" && fn.Get("arguments").Type == gjson.String &&
					!hasDuplicateJSONObjectKeys(call) && !hasDuplicateJSONObjectKeys(fn)
				pending[id] = true
				return valid
			})
		case "tool":
			id := message.Get("tool_call_id").Str
			content := message.Get("content")
			valid = valid && pending[id] && (content.Type == gjson.String || content.IsArray())
			pending[id] = false
		}
		return valid
	})
	if !valid {
		return false
	}
	// Chat 会按调用顺序重排并行回执。逐个消费实际已配对的 ID，其他工具族
	// 的独立回执既不抵数，也不影响匹配；保留长 ID 在出站前被压缩的兼容性。
	for _, id := range expected {
		if _, exists := pending[id]; !exists {
			id = sanitizeOpenAIResponsesCallID(id)
		}
		if waiting, exists := pending[id]; !exists || waiting {
			return false
		}
		delete(pending, id)
	}
	return true
}
