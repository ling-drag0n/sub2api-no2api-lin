package gateway

import (
	"maps"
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
	httpToolIDConflict HTTPToolInputProblem = "tool_call_id_conflict"
)

func (p HTTPToolInputProblem) Message() string {
	switch p {
	case httpToolMissingID:
		return "function_call_output requires call_id on HTTP requests; continuation via previous_response_id is only supported on Responses WebSocket v2"
	case httpToolBadPair:
		return "Each function_call_output must include output and match exactly one earlier function_call by call_id. Send the original call with name and arguments and its result once."
	case httpToolAmbiguous:
		return "Ambiguous Responses input. Send a single input array with unique JSON fields and the original tool calls."
	case httpToolIDConflict:
		return "Conflicting tool call IDs. Use a distinct call_id for each tool call and its matching output."
	default:
		return "Missing tool call history. Include the original input and previous response.output items before each function_call_output, using the original call_id. An item_reference identifies an item, not a call_id. For previous_response_id use Responses WebSocket v2."
	}
}

// 以桥接后的 ID 为键，同时保留原值，防止压缩后的短 ID 冒充长 ID。
type httpToolIDOwner struct{ id, family string }

type httpToolIDOwners map[string]httpToolIDOwner

func (owners httpToolIDOwners) claim(id, family string) bool {
	if id == "" {
		return true
	}
	key := sanitizeOpenAIResponsesCallID(id)
	owner := httpToolIDOwner{id, family}
	if previous, ok := owners[key]; ok {
		return previous == owner
	}
	owners[key] = owner
	return true
}

// Chat 会把不同工具族折叠为同一种消息，因此要在转换前核对 ID 归属。
func (owners httpToolIDOwners) claimItem(item gjson.Result, kind string) bool {
	if !gatewayprotocol.IsCodexToolCallContextItemType(kind) && !gatewayprotocol.IsCodexToolCallOutputItemType(kind) {
		return true
	}
	family := strings.TrimSuffix(kind, "_output")
	switch kind {
	case "tool_call", "local_shell_call": // 沿用现有的 function_call_output 回执协议。
		family = "function_call"
	case "tool_search_output":
		family = "tool_search_call"
	}
	return owners.claim(item.Get("call_id").Str, family)
}

// 首次 HTTP 转发按结果逐个配对，不要求其他异步调用已经完成，也不要求
// 结果是末项。自动重试仍走 openAICompleteToolResultRequest 的更严格条件。
func checkHTTPToolPairs(input gjson.Result, nativeWire bool) ([]string, HTTPToolInputProblem) {
	type state uint8
	const (
		pending state = iota + 1
		invalid
		consumed
	)
	calls := make(map[string]state)
	owners := make(httpToolIDOwners)
	var problem HTTPToolInputProblem
	var ids []string
	var references map[string]bool
	input.ForEach(func(_, item gjson.Result) bool {
		kind := item.Get("type").Str
		if kind != strings.TrimSpace(kind) || hasDuplicateJSONObjectKeys(item) || strings.TrimSpace(item.Get("role").Str) == "tool" {
			problem = httpToolAmbiguous
			return false
		}
		// 原生适配器也可能改写 ID，须按实际出站的值再次核对归属。
		if nativeWire && !owners.claimItem(item, kind) {
			problem = httpToolIDConflict
			return false
		}
		switch {
		case kind == "item_reference" || (kind == "" && item.Get("id").Str != "" && !item.Get("role").Exists()):
			// 引用还可能指向消息或推理项。校验形状，但绝不据此推断函数调用。
			id := item.Get("id").Str
			if id == "" || strings.TrimSpace(id) != id || references[id] || !httpToolFieldsOnly(item, "id", "type") {
				problem = httpToolAmbiguous
				return false
			}
			if references == nil {
				references = make(map[string]bool)
			}
			references[id] = true
		case gatewayprotocol.IsCodexToolCallContextItemType(kind):
			id := item.Get("call_id").Str
			if id == "" {
				return true
			}
			switch {
			case calls[id] == consumed:
				problem = httpToolBadPair
				return false
			case calls[id] != 0 || !completeHTTPToolCall(item, kind):
				// 其他工具族和无关的待执行项不在本校验器的职责范围内。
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
			if strings.TrimSpace(id) != id || !httpToolCompleted(item) || item.Get("tool_call_id").Exists() ||
				(output.Type != gjson.String && !output.IsArray() && (nativeWire || !output.IsObject())) {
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
			ids = append(ids, id)
		}
		return true
	})
	if problem == httpToolNoHistory && len(references) != 0 {
		return ids, httpToolUnknownRef
	}
	return ids, problem
}

func httpToolCompleted(item gjson.Result) bool {
	status := item.Get("status")
	return !status.Exists() || status.Str == "completed"
}

func completeHTTPToolCall(item gjson.Result, kind string) bool {
	switch kind {
	case "function_call", "tool_call":
		return completeHTTPFunctionCall(item)
	case "local_shell_call":
		return httpToolCompleted(item) && item.Get("action.type").Str == "exec" && item.Get("action.command").IsArray()
	default:
		return false
	}
}

func completeHTTPFunctionCall(item gjson.Result) bool {
	id := item.Get("call_id").Str
	return id != "" && strings.TrimSpace(id) == id && strings.TrimSpace(item.Get("name").Str) != "" &&
		item.Get("arguments").Type == gjson.String && httpToolCompleted(item) && !item.Get("tool_call_id").Exists()
}

func httpToolFieldsOnly(item gjson.Result, allowed ...string) bool {
	valid := item.IsObject() && !hasDuplicateJSONObjectKeys(item)
	item.ForEach(func(key, _ gjson.Result) bool {
		valid = valid && slices.Contains(allowed, key.Str)
		return valid
	})
	return valid
}

// 仅展开明确提供的别名。不能把 Chat 包装原样交给原生接口，也不能
// 静默删除扩展字段、选取冲突参数或填写兜底名称。
func normalizeHTTPFunctionAliases(item gjson.Result) (string, bool) {
	alias, function := item.Get("tool_name"), item.Get("function")
	if !alias.Exists() && !function.Exists() {
		return item.Raw, true
	}
	if function.Exists() && !httpToolFieldsOnly(function, "name", "arguments") {
		return "", false
	}
	raw := item.Raw
	merge := func(key string, field gjson.Result) bool {
		if !field.Exists() {
			return true
		}
		if field.Type != gjson.String {
			return false
		}
		current := gjson.Get(raw, key)
		blankName := key == "name" && current.Type == gjson.String && strings.TrimSpace(current.Str) == ""
		if current.Exists() && !blankName {
			return current.Type == gjson.String && current.Str == field.Str
		}
		var err error
		raw, err = sjson.SetRaw(raw, key, field.Raw)
		return err == nil
	}
	if !merge("name", alias) || !merge("name", function.Get("name")) || !merge("arguments", function.Get("arguments")) {
		return "", false
	}
	for _, key := range []string{"tool_name", "function"} {
		if item.Get(key).Exists() {
			var err error
			if raw, err = sjson.Delete(raw, key); err != nil {
				return "", false
			}
		}
	}
	return raw, true
}

func normalizeHTTPChatResult(item gjson.Result) (string, bool) {
	if typ := item.Get("type"); (typ.Exists() && typ.Str != "message") ||
		!httpToolFieldsOnly(item, "role", "type", "content", "output", "call_id", "tool_call_id") {
		return "", false
	}
	id, alias := item.Get("tool_call_id"), item.Get("call_id")
	if !id.Exists() {
		id = alias
	}
	if id.Str == "" || (alias.Exists() && alias.Str != id.Str) {
		return "", false
	}
	content, output := item.Get("content"), item.Get("output")
	if !content.Exists() || content.Type == gjson.Null {
		content = output
	} else if output.Exists() {
		return "", false
	}
	if !content.Exists() {
		return "", false
	}
	return `{"type":"function_call_output","call_id":` + id.Raw + `,"output":` + content.Raw + `}`, true
}

// 只在 Chat 消息展开或历史去重改变下标时记录客户端的 input 位置。
type toolInputPositions []int

func (p toolInputPositions) original(i int) int {
	if p == nil {
		return i
	}
	return p[i]
}

// 同时展开 Chat 的调用和结果，防止后置 role:tool 转换产生未校验的孤儿回执。
// Chat tool_call.id 是调用 ID，Responses item.id 则永远不能用作调用 ID。
func normalizeHTTPToolItems(body []byte, input gjson.Result) ([]byte, toolInputPositions, HTTPToolInputProblem) {
	var items []string
	var sourcePositions toolInputPositions
	changed, valid := false, true
	input.ForEach(func(index, item gjson.Result) bool {
		source := int(index.Int())
		appendItem := func(raw string) {
			if sourcePositions == nil && source != len(items) {
				sourcePositions = make(toolInputPositions, len(items), cap(items))
				for i := range sourcePositions {
					sourcePositions[i] = i
				}
			}
			if sourcePositions != nil {
				sourcePositions = append(sourcePositions, source)
			}
			items = append(items, raw)
		}
		if hasDuplicateJSONObjectKeys(item) {
			valid = false
			return false
		}
		if item.Get("role").Str == "tool" {
			raw, ok := normalizeHTTPChatResult(item)
			valid, changed = ok, true
			appendItem(raw)
			return valid
		}
		if item.Get("type").Str == "function_call" {
			raw, ok := normalizeHTTPFunctionAliases(item)
			valid, changed = ok, changed || raw != item.Raw
			appendItem(raw)
			return valid
		}
		calls := item.Get("tool_calls")
		if item.Get("role").Str != "assistant" || !calls.IsArray() || calls.Get("#").Int() == 0 {
			appendItem(item.Raw)
			return true
		}
		if typ := item.Get("type"); typ.Exists() && typ.Str != "message" {
			valid = false
			return false
		}
		if content := item.Get("content"); content.Exists() && content.Type != gjson.Null && content.Raw != `""` {
			text, err := sjson.Delete(item.Raw, "tool_calls")
			if err != nil {
				valid = false
				return false
			}
			appendItem(text)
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
			appendItem(`{"type":"function_call","call_id":` + id.Raw + `,"name":` + name.Raw + `,"arguments":` + args.Raw + `}`)
			return true
		})
		changed = true
		return valid
	})
	if !valid {
		return body, nil, httpToolAmbiguous
	}
	if !changed {
		return body, nil, ""
	}
	return replaceOpenAIRawInput(body, input, items), sourcePositions, ""
}

// 数字按原文比较，字符串不再解析为 JSON。只允许对象字段顺序、空白和
// 字符串转义不同，保留数组顺序，避免把大整数或重键对象误判为同一结果。
func sameToolReplayValue(a, b gjson.Result) bool {
	if a.Raw == b.Raw {
		return true
	}
	switch {
	case a.Type == gjson.String && b.Type == gjson.String:
		return a.Str == b.Str
	case a.IsArray() && b.IsArray():
		return slices.EqualFunc(a.Array(), b.Array(), sameToolReplayValue)
	case a.IsObject() && b.IsObject():
		return !hasDuplicateJSONObjectKeys(a) && !hasDuplicateJSONObjectKeys(b) &&
			maps.EqualFunc(a.Map(), b.Map(), sameToolReplayValue)
	default:
		return false
	}
}

// 只在配对失败时合并等价副本。保留不同的调用或结果，让原校验器
// 报告真正的冲突。只有已完成的回执才能确认前面的重复调用。
func deduplicateToolHistory(body []byte, input gjson.Result, source toolInputPositions) ([]byte, toolInputPositions) {
	type pair struct {
		call, result string
		pending      int // 首个待确认的重复调用，其下标必定大于 0。
	}
	pairs := make(map[httpToolIDOwner]pair)
	var items []string
	removed := 0
	input.ForEach(func(_, item gjson.Result) bool {
		i := len(items)
		items = append(items, item.Raw)
		kind := item.Get("type").Str
		key := httpToolIDOwner{item.Get("call_id").Str, strings.TrimSuffix(kind, "_output")}
		if key.id == "" || (key.family != "function_call" && key.family != "custom_tool_call") || !httpToolCompleted(item) {
			return true
		}

		p := pairs[key]
		switch {
		case kind == key.family:
			if p.call == "" {
				p.call = item.Raw
			} else if sameToolReplayValue(gjson.Parse(p.call), item) {
				if p.pending != 0 {
					items[i] = ""
					removed++
				} else {
					p.pending = i
				}
			}
		case p.call != "": // 不推测仅有增量回执时的调用。
			if p.pending != 0 {
				items[p.pending] = ""
				removed++
				p.pending = 0
			}
			if p.result == "" {
				p.result = item.Raw
			} else if sameToolReplayValue(gjson.Parse(p.result), item) {
				items[i] = ""
				removed++
			}
		}
		pairs[key] = p
		return true
	})
	if removed == 0 {
		return body, nil
	}

	// 最后一次性移除副本，保留原下标，避免逐项移动后面的消息。
	positions := make(toolInputPositions, 0, len(items)-removed)
	for i, raw := range items {
		if raw != "" {
			items[len(positions)] = raw
			positions = append(positions, source.original(i))
		}
	}
	return replaceOpenAIRawInput(body, input, items[:len(positions)]), positions
}

func prepareInlineHTTPToolInput(body []byte) ([]byte, []string, HTTPToolInputProblem) {
	root := jsonview.ParseRaw(body)
	var input gjson.Result
	hasOutput, normalize, conflict := false, false, false
	owners := make(httpToolIDOwners)
	inspect := func(_, item gjson.Result) bool {
		role, kind := strings.TrimSpace(item.Get("role").Str), strings.TrimSpace(item.Get("type").Str)
		hasOutput = hasOutput || kind == "function_call_output" || role == "tool"
		// 无函数回执的混合历史只核对 ID，不展开或改写原始消息。
		if !owners.claimItem(item, kind) {
			conflict = true
			return false
		}
		switch role {
		case "tool":
			id := item.Get("tool_call_id")
			if !id.Exists() {
				id = item.Get("call_id")
			}
			conflict = !owners.claim(id.Str, "function_call")
			normalize = true
		case "assistant":
			if calls := item.Get("tool_calls"); calls.IsArray() {
				normalize = true
				calls.ForEach(func(_, call gjson.Result) bool {
					conflict = !owners.claim(call.Get("id").Str, "function_call")
					return !conflict
				})
			}
		}
		normalize = normalize || (kind == "function_call" && (item.Get("tool_name").Exists() || item.Get("function").Exists()))
		return !conflict
	}
	// 普通消息不引入新的请求校验。检查每个同名 input，防止只看首个值漏掉回执。
	root.ForEach(func(key, value gjson.Result) bool {
		if key.Str != "input" {
			return true
		}
		input = value
		if value.IsArray() {
			value.ForEach(inspect)
		} else if value.IsObject() {
			inspect(gjson.Result{}, value)
		}
		return !hasOutput && !conflict
	})
	if conflict {
		return body, nil, httpToolIDConflict
	}
	if !hasOutput {
		return body, nil, ""
	}
	if hasDuplicateJSONObjectKeys(root) {
		return body, nil, httpToolAmbiguous
	}
	// 透传会把单个对象包装成数组。对单条回执提前做同样的归一化，
	// 才能在进入调度前复用校验和历史配对，普通消息仍沿用原始字节。
	if input.IsObject() {
		body = replaceOpenAIRawInput(body, input, []string{input.Raw})
		input = jsonview.ParseRaw(body).Get("input")
	}
	if normalize {
		var problem HTTPToolInputProblem
		body, _, problem = normalizeHTTPToolItems(body, input)
		if problem != "" {
			return body, nil, problem
		}
		input = jsonview.ParseRaw(body).Get("input")
	}
	ids, problem := checkHTTPToolPairs(input, false)
	if problem == httpToolBadPair {
		if compact, positions := deduplicateToolHistory(body, input, nil); positions != nil {
			body = compact
			ids, problem = checkHTTPToolPairs(jsonview.ParseRaw(body).Get("input"), false)
		}
	}
	return body, ids, problem
}
