package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 错误只携带固定分类和本地计算的下标，避免回显历史、工具参数和 ID。
type siwcInputError struct {
	param, code, hint string
}

func (e *siwcInputError) Error() string { return e.param + ": " + e.hint }

func (e *siwcInputError) writeHTTP(c *gin.Context) {
	ops.MarkClientRequestError(c)
	// SSE 已经写出响应头时，保留请求级 400，避免业务错误码被归为 api_error。
	if gatewaySSEStarted(c) {
		ops.MarkOpsStreamErrorValue(c, ops.OpsStreamError{
			ErrType: "invalid_request_error", Code: e.code, Message: e.Error(),
			IntendedStatus: http.StatusBadRequest, RequestScoped: true,
		})
	}
	writeSIWCError(c, http.StatusBadRequest, e.code, e.Error(), e.param)
}

func prepareSIWCWSInput(account *domain.Account, body []byte, mayInferPrevious bool, history ...*siwcWSSearchState) ([]byte, error) {
	if !account.IsOpenAISIWC() {
		return body, nil
	}
	// 后续帧可以只包含上一轮的回执。绑定和补全由连接或 HTTP bridge 在发送前完成。
	previous := jsonview.ParseRaw(body).Get("previous_response_id")
	continuation := openAIResponseIDPattern.MatchString(previous.Str) || (mayInferPrevious && previous.String() == "")
	var plan *siwcRequestPlan
	var err error
	options := siwcRequestOptionsForAccount(account)
	if len(history) > 0 && history[0] != nil {
		plan, err = history[0].prepare(body, mayInferPrevious, options)
	} else {
		plan, err = prepareSIWCRequestPlanWithOptions(body, siwcTransportWebSocket, continuation, nil, options)
	}
	if err != nil {
		return body, openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, err.Error(), err)
	}
	return plan.body, nil
}

// 沿用 HTTP 的工具族和压缩 ID 冲突判定。按 DeanZFC 的原始 call_id 配对，
// false 表示待回执，true 表示已消费。并行调用可以分批返回。
func checkSIWCToolItem(owners httpToolIDOwners, consumed map[string]bool, item gjson.Result, kind string, index int, continuation bool) *siwcInputError {
	output := gatewayprotocol.IsCodexToolCallOutputItemType(kind)
	if !output && !gatewayprotocol.IsCodexToolCallContextItemType(kind) {
		return nil
	}
	if (kind == "tool_search_call" || kind == "tool_search_output") && item.Get("execution").Str == "server" {
		return nil
	}
	id := item.Get("call_id")
	fail := func(field, hint string) *siwcInputError {
		return &siwcInputError{fmt.Sprintf("input[%d].%s", index, field), "invalid_tool_pair", hint}
	}
	if output {
		value := item.Get("output")
		valid := value.Type == gjson.String || value.IsArray() || value.IsObject()
		if kind == "tool_search_output" {
			if tools := item.Get("tools"); !tools.IsArray() && (tools.Exists() || !valid) {
				return fail("tools", "provide a tool search result")
			}
		} else if !valid {
			return fail("output", "provide the tool result")
		}
		if (id.Type == gjson.String || id.Type == gjson.Null) && !item.Get("tool_call_id").Exists() &&
			gatewayprotocol.IsStandaloneNamedFunctionCallOutput(kind, id.Str, item.Get("name").Str) {
			return nil
		}
	}
	if id.Str == "" || strings.TrimSpace(id.Str) != id.Str || item.Get("tool_call_id").Exists() {
		return fail("call_id", "provide the original non-empty call_id")
	}
	if kind == "function_call" {
		if strings.TrimSpace(item.Get("name").Str) == "" {
			return fail("name", "provide the function name")
		}
		if args := item.Get("arguments"); args.Type != gjson.String && !args.IsObject() && item.Get("encrypted_function_args").Str == "" {
			return fail("arguments", "provide the function arguments")
		}
	}
	done, seen := consumed[id.Str]
	switch {
	case !owners.claimItem(item, kind):
		return fail("call_id", "conflicting tool calls or mismatched result type")
	case seen && !output:
		return fail("call_id", "repeated tool call, use a distinct call_id for each invocation and include its matching result")
	case seen && done:
		return fail("call_id", "repeated tool result, send only the original result for this call_id")
	case output && !seen && !continuation:
		return fail("call_id", "include the matching earlier tool call")
	}
	consumed[id.Str] = output
	return nil
}

// 在 Codex 的通用转换前处理直接授权的完整历史。保留引用目标及未知扩展，
// 只移除无需回查的回放 ID。复用原始 JSON，避免工具参数经过 float64。
func prepareSIWCInput(body []byte, continuation bool) ([]byte, *siwcInputError) {
	return prepareSIWCInputWithOptions(body, continuation, siwcRequestOptions{})
}

func prepareSIWCInputWithOptions(body []byte, continuation bool, options siwcRequestOptions) ([]byte, *siwcInputError) {
	root := jsonview.ParseRaw(body)
	input := root.Get("input")
	if hasDuplicateJSONObjectKeys(root) {
		return body, &siwcInputError{"input", "ambiguous_input", "send unique JSON fields"}
	}
	if !input.IsArray() && !input.IsObject() {
		if input.Exists() && input.Type != gjson.String && input.Type != gjson.Null {
			return body, &siwcInputError{"input", "invalid_input", "provide text, an input item or an array of items"}
		}
		return body, nil
	}
	if input.IsObject() {
		body = replaceOpenAIRawInput(body, input, []string{input.Raw})
		input = jsonview.ParseRaw(body).Get("input")
	}
	// 复用 Chat 别名展开及逐项重键检查，在通用转换前检查实际的配对。
	normalized, positions, issue := normalizeHTTPToolItems(body, input)
	if issue != "" {
		return body, &siwcInputError{"input", string(issue), "send complete tool calls with unambiguous fields"}
	}
	prepared, problem := prepareNormalizedSIWCInput(normalized, continuation, options, positions)
	if problem != nil && problem.code == "invalid_tool_pair" {
		if compact, kept := deduplicateToolHistory(normalized, jsonview.ParseRaw(normalized).Get("input"), positions); kept != nil {
			return prepareNormalizedSIWCInput(compact, continuation, options, kept)
		}
	}
	return prepared, problem
}

func prepareNormalizedSIWCInput(body []byte, continuation bool, options siwcRequestOptions, positions toolInputPositions) ([]byte, *siwcInputError) {
	input := jsonview.ParseRaw(body).Get("input")
	owners := make(httpToolIDOwners)
	consumed := make(map[string]bool)
	// 键存在表示已提供原件，值表示 ID 唯一且能通过后续 OAuth 清洗。
	targets := make(map[string]bool)
	referenced := make(map[string]int)
	normalizedItems := make([]string, 0)
	prefixEnd := 0
	var problem *siwcInputError
	needsRewrite := false
	input.ForEach(func(index, item gjson.Result) bool {
		i := positions.original(int(index.Int()))
		if !item.IsObject() {
			problem = &siwcInputError{fmt.Sprintf("input[%d]", i), "ambiguous_input", "provide an item with unique fields"}
			return false
		}
		typ, itemID := item.Get("type"), item.Get("id")
		if typ.Exists() && (typ.Type != gjson.String || typ.Str == "" || strings.TrimSpace(typ.Str) != typ.Str) {
			problem = &siwcInputError{fmt.Sprintf("input[%d].type", i), "invalid_input", "provide a non-empty item type"}
			return false
		}
		kind, id := typ.Str, itemID.Str
		if kind != "" && !siwcInputItemTypeAllowed(kind) {
			code, hint := "unsupported_input", "this input item type is not supported by SIWC"
			if kind == "encrypted_content" || item.Get("encrypted_content").Exists() || item.Get("encrypted_function_args").Exists() {
				code, hint = "opaque_history", "resend the original text or start a new thread with a text summary"
			}
			problem = &siwcInputError{fmt.Sprintf("input[%d].type", i), code, hint}
			return false
		}
		raw, issue := normalizeSIWCInputItemWithOptions(item, kind, i, options)
		if issue != nil {
			problem = issue
			return false
		}
		// 先识别工具回放，再检查引用目标，避免同一原件的副本被判成第二个目标。
		if problem = checkSIWCToolItem(owners, consumed, item, kind, i, continuation); problem != nil {
			return false
		}
		if options.prefixGeneratedTools && len(normalizedItems) == prefixEnd {
			// configuration_update 会提升到顶层，不打断连续指令。
			role := item.Get("role").Str
			if kind == "configuration_update" || ((kind == "" || kind == "message") && (role == "system" || role == "developer")) {
				prefixEnd++
			}
		}
		normalizedItems = append(normalizedItems, raw)
		needsRewrite = needsRewrite || raw != item.Raw || itemID.Exists() || (kind == "function_call" && item.Get("arguments").IsObject())
		if kind == "item_reference" || (kind == "" && id != "" && !item.Get("role").Exists()) {
			valid, local := targets[id]
			// Tool references may legitimately exceed the upstream item-ID
			// limit. The shared sanitizer compacts call_/toolu_/srvtoolu_/fc_
			// references and their paired call IDs deterministically later in
			// the request pipeline. Unknown or object IDs remain rejected.
			if !httpToolFieldsOnly(item, "type", "id") || id == "" || strings.TrimSpace(id) != id ||
				(len(id) > openAIResponsesIDMaxLength && !isLikelyOpenAIResponsesToolCallReferenceID(id)) ||
				(!valid && (local || !continuation)) {
				problem = &siwcInputError{fmt.Sprintf("input[%d].id", i), "unresolved_reference", "resend the original item or continue on its WebSocket"}
				return false
			}
			if _, seen := referenced[id]; !seen {
				referenced[id] = i
			}
		} else if id != "" {
			if referenceIndex, seen := referenced[id]; seen {
				if kind == "agent_message" {
					problem = &siwcInputError{fmt.Sprintf("input[%d].id", referenceIndex), "unresolved_reference", "resend the original item or continue on its WebSocket"}
					return false
				}
				problem = &siwcInputError{fmt.Sprintf("input[%d].id", i), "ambiguous_input", "duplicate target of an item reference"}
				return false
			}
			_, duplicate := targets[id]
			targetResolvable := !shouldStripOpenAIResponsesInputItemID(kind, id, true, true) || isLikelyOpenAIResponsesToolCallReferenceID(id)
			targets[id] = !duplicate && kind != "configuration_update" && kind != "agent_message" && targetResolvable
		}
		return true
	})
	if problem != nil {
		return body, problem
	}

	changed := false
	rewriteItem := func(index, item gjson.Result) bool {
		i := int(index.Int())
		kind := item.Get("type").Str
		raw := normalizedItems[i]
		var err error
		switch kind {
		case "":
			// 统一简写引用，确保通用转换能够识别续链并保留前序原件的 ID。
			if item.Get("id").Str != "" && !item.Get("role").Exists() {
				raw, err = sjson.Set(raw, "type", "item_reference")
			}
		case "function_call":
			if args := item.Get("arguments"); args.IsObject() {
				raw, err = sjson.Set(raw, "arguments", args.Raw)
			}
		}
		_, keepID := referenced[item.Get("id").Str]
		if id := item.Get("id"); err == nil && id.Exists() && !keepID && siwcDropsReplayID(kind, item.Get("role").Exists()) {
			raw, err = sjson.Delete(raw, "id")
		}
		if err != nil {
			problem = &siwcInputError{fmt.Sprintf("input[%d]", positions.original(i)), "invalid_input", "invalid replay item"}
			return false
		}
		changed = changed || raw != item.Raw
		normalizedItems[i] = raw
		return true
	}
	if needsRewrite {
		input.ForEach(rewriteItem)
	}
	// 先按原下标校验，再把合成声明放在开头的指令与对话历史之间。
	if options.prefixGeneratedTools && problem == nil && prefixEnd < len(normalizedItems)-1 {
		last := normalizedItems[len(normalizedItems)-1]
		copy(normalizedItems[prefixEnd+1:], normalizedItems[prefixEnd:])
		normalizedItems[prefixEnd] = last
		changed = true
	}
	if problem != nil || !changed {
		return body, problem
	}
	return replaceOpenAIRawInput(body, input, normalizedItems), nil
}

func siwcDropsReplayID(kind string, hasRole bool) bool {
	return kind == "message" || (kind == "" && hasRole) || kind == "reasoning" || isCodexToolCallItemType(kind)
}

// normalizeSIWCInputItemsForWireWithOptions is the final, context-free item contract
// check used by passthrough/replay encoders. Those paths may not have the
// earlier request plan or tool-history owner map, so they must not re-run
// continuation pairing here. They still need the same item and content
// normalization; otherwise an unsupported item can reach SIWC directly.
func normalizeSIWCInputItemsForWireWithOptions(body []byte, options siwcRequestOptions) ([]byte, *siwcInputError) {
	input := jsonview.ParseRaw(body).Get("input")
	if !input.IsArray() && !input.IsObject() {
		return body, nil
	}
	if input.IsObject() {
		body = replaceOpenAIRawInput(body, input, []string{input.Raw})
		input = jsonview.ParseRaw(body).Get("input")
	}
	items := make([]string, 0, int(input.Get("#").Int()))
	changed := false
	var problem *siwcInputError
	input.ForEach(func(_, item gjson.Result) bool {
		index := len(items)
		if !item.IsObject() {
			problem = &siwcInputError{fmt.Sprintf("input[%d]", index), "ambiguous_input", "provide an item with unique fields"}
			return false
		}
		typeField := item.Get("type")
		if typeField.Exists() && (typeField.Type != gjson.String || typeField.Str == "" || strings.TrimSpace(typeField.Str) != typeField.Str) {
			problem = &siwcInputError{fmt.Sprintf("input[%d].type", index), "invalid_input", "provide a non-empty item type"}
			return false
		}
		kind := typeField.Str
		if kind != "" && !siwcInputItemTypeAllowed(kind) {
			problem = &siwcInputError{fmt.Sprintf("input[%d].type", index), "unsupported_input", "this input item type is not supported by SIWC"}
			return false
		}
		raw, issue := normalizeSIWCInputItemWithOptions(item, kind, index, options)
		if issue != nil {
			problem = issue
			return false
		}
		changed = changed || raw != item.Raw
		items = append(items, raw)
		return true
	})
	if problem != nil || !changed {
		return body, problem
	}
	return replaceOpenAIRawInput(body, input, items), nil
}

// normalizeSIWCWSConversationItem keeps Responses WS control frames on the
// same item contract as response.create. Passthrough otherwise forwards these
// frames without touching their `item` object, which lets an unsupported item
// bypass the request-plan path entirely.
func normalizeSIWCWSConversationItem(payload []byte) ([]byte, *siwcInputError) {
	return normalizeSIWCWSConversationItemWithOptions(payload, siwcRequestOptions{})
}

func normalizeSIWCWSConversationItemWithOptions(payload []byte, options siwcRequestOptions) ([]byte, *siwcInputError) {
	if strings.TrimSpace(gjson.GetBytes(payload, "type").String()) != "conversation.item.create" {
		return payload, nil
	}
	item := gjson.GetBytes(payload, "item")
	if !item.IsObject() {
		return payload, nil
	}
	if strings.TrimSpace(item.Get("type").String()) == "configuration_update" {
		return payload, &siwcInputError{
			"item.type",
			"unsupported_input",
			"configuration_update must be included in response.create input",
		}
	}
	wrapper := []byte(`{"input":[` + item.Raw + `]}`)
	normalized, issue := normalizeSIWCInputItemsForWireWithOptions(wrapper, options)
	if issue != nil {
		return payload, issue
	}
	itemRaw := []byte(gjson.GetBytes(normalized, "input.0").Raw)
	if !gjson.GetBytes(itemRaw, "type").Exists() && gjson.GetBytes(itemRaw, "role").Exists() {
		itemRaw, _ = sjson.SetBytes(itemRaw, "type", "message")
	}
	out, err := sjson.SetRawBytes(payload, "item", itemRaw)
	if err != nil {
		return payload, &siwcInputError{"item", "invalid_input", "invalid websocket item"}
	}
	return out, nil
}

func siwcInputItemTypeAllowed(kind string) bool {
	switch kind {
	case "message", "input_text", "input_image", "input_file", "output_text",
		"reasoning", "timing", "configuration_update", "compaction_trigger", "compaction", "compaction_summary",
		"function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output",
		"tool_search_call", "tool_search_output", "item_reference", "agent_message",
		"additional_tools", "web_search_call", "programmatic_tool_call", "programmatic_tool_call_output":
		return true
	default:
		return false
	}
}

// normalizeSIWCInputItemWithOptions 对应 DeanZFC normalizeSIWCInput/normalizeSIWCContent；仅改写需要归一的字段，
// 原生 reasoning、compaction 和服务端工具历史不按消息内容误判。
func normalizeSIWCInputItemWithOptions(item gjson.Result, kind string, index int, options siwcRequestOptions) (string, *siwcInputError) {
	param := fmt.Sprintf("input[%d]", index)
	raw, field, assistant := item.Raw, "", false
	switch kind {
	case "", "message":
		if kind == "" && item.Get("id").Str != "" && !item.Get("role").Exists() {
			return raw, nil
		}
		if kind == "" {
			raw, _ = sjson.Set(raw, "type", "message")
		}
		role := item.Get("role").Str
		switch role {
		case "system":
			raw, _ = sjson.Set(raw, "role", "developer")
		case "developer", "user", "assistant":
		default:
			return raw, &siwcInputError{param + ".role", "invalid_message", "provide a user, assistant or developer role"}
		}
		field, assistant = "content", role == "assistant"
	case "input_text", "input_image", "input_file", "output_text":
		if item.Get("role").Exists() || item.Get("id").Exists() || item.Get("encrypted_content").Exists() {
			return raw, &siwcInputError{param, "invalid_message", "supply a complete message for ambiguous content"}
		}
		part, issue := normalizeSIWCContentPart(item, kind == "output_text", param)
		if issue != nil {
			return raw, issue
		}
		role := "user"
		if kind == "output_text" {
			role = "assistant"
		}
		return `{"type":"message","role":"` + role + `","content":[` + part + `]}`, nil
	case "function_call_output", "custom_tool_call_output":
		// 保留本仓已支持的结构化工具结果；数组中的消息内容使用同一归一规则。
		if !item.Get("output").IsArray() {
			return raw, nil
		}
		field = "output"
	case "agent_message":
		text, parts, ok := siwcAgentMessageContentWithOptions(item, options)
		if !ok {
			return raw, &siwcInputError{param, "opaque_history", "resend the original text or start a new thread with a text summary"}
		}
		if parts != nil {
			return `{"type":"message","role":"user","content":[` + strings.Join(parts, ",") + `]}`, nil
		}
		encoded, _ := json.Marshal(text)
		return `{"type":"message","role":"user","content":` + string(encoded) + `}`, nil
	default:
		return raw, nil
	}
	value := item.Get(field)
	if value.Type == gjson.String {
		return raw, nil
	}
	if !value.IsArray() {
		return raw, &siwcInputError{param + "." + field, "invalid_content", "provide text or a content array"}
	}
	parts := make([]string, 0)
	changed := false
	var issue *siwcInputError
	value.ForEach(func(_, part gjson.Result) bool {
		partRaw, err := normalizeSIWCContentPart(part, assistant, fmt.Sprintf("%s.%s[%d]", param, field, len(parts)))
		if err != nil {
			issue = err
			return false
		}
		changed = changed || partRaw != part.Raw
		parts = append(parts, partRaw)
		return true
	})
	if issue != nil {
		return raw, issue
	}
	if changed {
		raw, _ = sjson.SetRaw(raw, field, "["+strings.Join(parts, ",")+"]")
	}
	return raw, nil
}

func normalizeSIWCContentPart(part gjson.Result, assistant bool, param string) (string, *siwcInputError) {
	if part.IsObject() {
		switch part.Get("type").Str {
		case "text", "input_text", "output_text":
			if part.Get("text").Type == gjson.String {
				raw := part.Raw
				if part.Get("type").Str == "text" {
					kind := "input_text"
					if assistant {
						kind = "output_text"
					}
					raw, _ = sjson.Set(raw, "type", kind)
				}
				return raw, nil
			}
		case "input_image", "input_file":
			return part.Raw, nil
		case "refusal":
			if assistant {
				return part.Raw, nil
			}
		case "encrypted_content":
			return part.Raw, &siwcInputError{param, "opaque_history", "resend the original text or start a new thread with a text summary"}
		}
	}
	return part.Raw, &siwcInputError{param, "invalid_content", "provide a supported text, image or file part"}
}
