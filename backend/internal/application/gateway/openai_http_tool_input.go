package gateway

import (
	"slices"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// HTTPToolInputProblem 只包含固定分类，不能把用户的调用 ID、参数或结果带到日志里。
type HTTPToolInputProblem string

const (
	httpToolMissingID  HTTPToolInputProblem = "function_call_output_missing_call_id"
	httpToolBadPair    HTTPToolInputProblem = "function_call_output_invalid_pair"
	httpToolNoHistory  HTTPToolInputProblem = "function_call_output_missing_call"
	httpToolUnknownRef HTTPToolInputProblem = "function_call_output_unresolved_reference"
	httpToolAmbiguous  HTTPToolInputProblem = "function_call_output_ambiguous_input"
)

func (p HTTPToolInputProblem) Message() string {
	switch p {
	case httpToolMissingID:
		return "function_call_output requires call_id on HTTP requests; continuation via previous_response_id is only supported on Responses WebSocket v2"
	case httpToolBadPair:
		return "Each function_call_output must include output and match exactly one earlier function_call by call_id. Send the original call with name and arguments and its result once."
	case httpToolAmbiguous:
		return "Ambiguous Responses input. Send a single input array with unique JSON fields and the original tool calls."
	default:
		return "Missing tool call history. Include the original input and previous response.output items before each function_call_output, using the original call_id. An item_reference identifies an item, not a call_id. For previous_response_id use Responses WebSocket v2."
	}
}

// 首次 HTTP 转发按结果逐个配对，不要求其他异步调用已经完成，也不要求
// 结果是末项。自动重试仍走 openAICompleteToolResultRequest 的更严格条件。
func checkHTTPToolPairs(input gjson.Result) HTTPToolInputProblem {
	type state uint8
	const (
		pending state = iota + 1
		invalid
		consumed
	)
	calls := make(map[string]state)
	var problem HTTPToolInputProblem
	hasReference := false
	input.ForEach(func(_, item gjson.Result) bool {
		kind := item.Get("type").Str
		switch {
		case kind == "item_reference" || (kind == "" && item.Get("id").Str != "" && !item.Get("role").Exists()):
			hasReference = true
		case gatewayprotocol.IsCodexToolCallContextItemType(kind):
			id := item.Get("call_id").Str
			if id == "" {
				return true
			}
			switch {
			case calls[id] == consumed:
				problem = httpToolBadPair
				return false
			case calls[id] != 0 || (kind != "function_call" && kind != "tool_call" && kind != "local_shell_call"):
				// 其他工具族和无关的待执行项不在本校验器的职责范围内。
				calls[id] = invalid
			case hasDuplicateJSONObjectKeys(item) || (kind == "function_call" && !completeHTTPFunctionCall(item)):
				calls[id] = invalid
			default:
				calls[id] = pending
			}
		case kind == "function_call_output":
			id := item.Get("call_id").Str
			if strings.TrimSpace(id) == "" {
				// 受支持的委派、自动化与页面上下文已由入口转换为消息。
				// 仅凭 name/namespace 不足以证明它是独立通知。
				problem = httpToolMissingID
				return false
			}
			output := item.Get("output")
			if strings.TrimSpace(id) != id || hasDuplicateJSONObjectKeys(item) || (output.Type != gjson.String && !output.IsArray()) {
				problem = httpToolBadPair
				return false
			}
			switch calls[id] {
			case 0:
				problem = httpToolNoHistory
			case invalid, consumed:
				problem = httpToolBadPair
				return false
			}
			// 保留已经消费过的 ID，防止重复结果或先有结果后有调用。
			calls[id] = consumed
		}
		return true
	})
	if problem == httpToolNoHistory && hasReference {
		return httpToolUnknownRef
	}
	return problem
}

func completeHTTPFunctionCall(item gjson.Result) bool {
	id := item.Get("call_id").Str
	return id != "" && strings.TrimSpace(id) == id && strings.TrimSpace(item.Get("name").Str) != "" &&
		item.Get("arguments").Type == gjson.String
}

func httpToolFieldsOnly(item gjson.Result, allowed ...string) bool {
	valid := item.IsObject() && !hasDuplicateJSONObjectKeys(item)
	item.ForEach(func(key, _ gjson.Result) bool {
		valid = valid && slices.Contains(allowed, key.Str)
		return valid
	})
	return valid
}

// 部分兼容客户端在 Responses.input 中保留了 Chat 的 assistant.tool_calls。
// 只展开有完整原文的函数调用；这里的 id 是 Chat tool_call.id，而不是
// Responses item.id。保留原始参数字符串，不从工具结果或引用猜调用。
func expandHTTPChatCalls(body []byte, input gjson.Result) ([]byte, bool) {
	if !strings.Contains(input.Raw, `"tool_calls"`) {
		return body, false
	}
	var items []string
	changed, valid := false, true
	input.ForEach(func(_, item gjson.Result) bool {
		calls := item.Get("tool_calls")
		if item.Get("role").Str != "assistant" || !calls.IsArray() || calls.Get("#").Int() == 0 {
			items = append(items, item.Raw)
			return true
		}
		if typ := item.Get("type"); (typ.Exists() && typ.Str != "message") || hasDuplicateJSONObjectKeys(item) {
			valid = false
			return false
		}
		if content := item.Get("content"); content.Exists() && content.Type != gjson.Null && content.Raw != `""` {
			text, err := sjson.Delete(item.Raw, "tool_calls")
			if err != nil {
				valid = false
				return false
			}
			items = append(items, text)
		} else if !httpToolFieldsOnly(item, "role", "type", "content", "tool_calls") {
			// 无正文时只可移除空包装，不能悄悄丢失推理内容或其他扩展字段。
			valid = false
			return false
		}
		calls.ForEach(func(_, call gjson.Result) bool {
			fn := call.Get("function")
			id, name, args := call.Get("id"), fn.Get("name"), fn.Get("arguments")
			if call.Get("type").Str != "function" || strings.TrimSpace(id.Str) == "" || strings.TrimSpace(name.Str) == "" ||
				args.Type != gjson.String || !httpToolFieldsOnly(call, "type", "id", "function", "index") ||
				!httpToolFieldsOnly(fn, "name", "arguments") {
				valid = false
				return false
			}
			items = append(items, `{"type":"function_call","call_id":`+id.Raw+`,"name":`+name.Raw+`,"arguments":`+args.Raw+`}`)
			return true
		})
		changed = true
		return valid
	})
	if !valid || !changed {
		return body, false
	}
	return replaceOpenAIRawInput(body, input, items), true
}

func prepareInlineHTTPToolInput(body []byte) ([]byte, HTTPToolInputProblem) {
	root := jsonview.ParseRaw(body)
	if hasDuplicateJSONObjectKeys(root) {
		return body, httpToolAmbiguous
	}
	input := root.Get("input")
	if !input.IsArray() {
		return body, ""
	}
	if expanded, changed := expandHTTPChatCalls(body, input); changed {
		body = expanded
		input = jsonview.ParseRaw(body).Get("input")
	}
	return body, checkHTTPToolPairs(input)
}
