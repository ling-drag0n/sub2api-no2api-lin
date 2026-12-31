package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type siwcRequestTransport uint8

const (
	siwcTransportHTTP siwcRequestTransport = iota
	siwcTransportWebSocket
	siwcTransportHTTPBridge
	siwcTransportCompact
)

type siwcRequestPlan struct {
	body    []byte
	mapping apicompat.ResponsesClientToolMapping
	stats   siwcRequestStats
}

const siwcAgentPlaintextCompatExtraKey = "openai_siwc_agent_plaintext_compat"

type siwcRequestOptions struct {
	agentPlaintextCompat bool
	prefixGeneratedTools bool
}

func siwcRequestOptionsForAccount(account *domain.Account) siwcRequestOptions {
	return siwcRequestOptions{agentPlaintextCompat: account != nil && account.IsOpenAISIWC() && account.GetExtraBool(siwcAgentPlaintextCompatExtraKey)}
}

// 对应 Dean prepareSIWCRequest：同一次解码用于诊断和搜索转换，再交原始
// JSON 输入适配器处理引用与工具配对。无需搜索转换时保留原件字节。
func prepareSIWCRequestPlan(body []byte, transport siwcRequestTransport, continuation bool, prior siwcSearchCalls) (*siwcRequestPlan, error) {
	return prepareSIWCRequestPlanWithOptions(body, transport, continuation, prior, siwcRequestOptions{})
}

func prepareSIWCRequestPlanWithOptions(body []byte, transport siwcRequestTransport, continuation bool, prior siwcSearchCalls, options siwcRequestOptions) (*siwcRequestPlan, error) {
	invalid := func(param, code, hint string) (*siwcRequestPlan, error) {
		return nil, &siwcInputError{param, code, hint}
	}
	if !json.Valid(body) {
		return invalid("input", "invalid_request", "provide a Responses request object")
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return invalid("input", "invalid_request", "provide a Responses request object")
	}
	if hasDuplicateSIWCJSONFields(root) {
		return invalid("input", "ambiguous_input", "send unique JSON fields")
	}
	var request map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&request) != nil {
		return invalid("input", "invalid_request", "provide a Responses request object")
	}
	singleInput := false
	if item, ok := request["input"].(map[string]any); ok {
		request["input"] = []any{item}
		singleInput = true
	}
	plan := &siwcRequestPlan{stats: inspectSIWCRequest(body, request)}
	for _, field := range []string{"conversation", "prompt"} {
		if request[field] != nil {
			return invalid(field, "unsupported_request", "resend the complete input without a server-side reference")
		}
	}
	if request["background"] == true {
		return invalid("background", "unsupported_request", "use foreground generation")
	}
	websocket := transport == siwcTransportWebSocket
	declared, _ := request["tools"].([]any)
	clientSearch, err := lowerSIWCClientSearch(request, prior)
	if err != nil {
		return nil, err
	}
	// 搜索只会追加本轮新发现的工具。仅声明 tool_search 不会改变静态前缀。
	resolved, _ := request["tools"].([]any)
	toolChange, err := normalizeSIWCTools(request)
	if err != nil {
		return nil, err
	}
	options.prefixGeneratedTools = toolChange == siwcToolsAppended && !continuation && len(resolved) == len(declared)
	if clientSearch || toolChange != siwcToolsUnchanged || singleInput {
		body, err = json.Marshal(request)
		if err != nil {
			return invalid("tools", "invalid_tools", "provide encodable client search tools")
		}
	}
	plan.mapping.ToolSearch = clientSearch
	prepared, problem := prepareSIWCInputWithOptions(body, websocket && continuation, options)
	if problem != nil {
		return nil, problem
	}
	if previous := gjson.GetBytes(body, "previous_response_id"); previous.Exists() && previous.Type != gjson.Null && previous.Raw != `""` {
		// bridge 的外层会话已经合并本地完整历史；上面的 false 预检确保
		// 没有依赖远端原件的孤立回执，随后由 HTTP 编码器移除锚点。
		if transport != siwcTransportHTTPBridge && (!websocket || !continuation || previous.Type != gjson.String || !openAIResponseIDPattern.MatchString(previous.Str)) {
			return invalid("previous_response_id", "unresolved_reference", "continue on the original WebSocket or resend full input without previous_response_id")
		}
	}
	// 用原始 ID 完成配对和冲突校验后，HTTP 与 Chat 共用同一套出站 ID 规则。
	if !websocket {
		prepared, _, err = sanitizeOpenAIResponsesInputIDs(prepared, true)
		if err != nil {
			return nil, err
		}
	}
	plan.body, err = normalizeOpenAISIWCFields(prepared, transport == siwcTransportCompact, websocket)
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// 在 map 解码和搜索改写前，检查本地实际解释的协议外壳，避免不同 JSON
// 解析器对重键取首值/末值不一致。不遍历 schema、参数和结果对象等调用方数据，
// 也不以诊断节点数充当长对话限制；语法和嵌套上限交由前面的 json.Valid。
func hasDuplicateSIWCJSONFields(root gjson.Result) bool {
	if hasDuplicateJSONObjectKeys(root) || hasDuplicateJSONObjectKeys(root.Get("reasoning")) ||
		hasDuplicateJSONObjectKeys(root.Get("tool_choice")) || hasDuplicateSIWCToolFields(root.Get("tools")) ||
		hasDuplicateSIWCObjectFields(root.Get("tool_choice.tools")) {
		return true
	}
	input := root.Get("input")
	if input.IsObject() {
		return hasDuplicateSIWCInputFields(input)
	}
	ambiguous := false
	input.ForEach(func(_, item gjson.Result) bool {
		ambiguous = hasDuplicateSIWCInputFields(item)
		return !ambiguous
	})
	return ambiguous
}

func hasDuplicateSIWCInputFields(item gjson.Result) bool {
	if hasDuplicateJSONObjectKeys(item) {
		return true
	}
	switch item.Get("type").Str {
	case "", "message", "agent_message":
		if hasDuplicateSIWCObjectFields(item.Get("content")) {
			return true
		}
		ambiguous := false
		item.Get("tool_calls").ForEach(func(_, call gjson.Result) bool {
			ambiguous = hasDuplicateJSONObjectKeys(call) || hasDuplicateJSONObjectKeys(call.Get("function"))
			return !ambiguous
		})
		return ambiguous
	case "function_call":
		return hasDuplicateJSONObjectKeys(item.Get("function"))
	case "function_call_output", "custom_tool_call_output":
		// 数组是待归一的内容块；对象型 output 是不透明的工具结果。
		return hasDuplicateSIWCObjectFields(item.Get("output"))
	case "configuration_update":
		return hasDuplicateJSONObjectKeys(item.Get("reasoning"))
	case "additional_tools", "tool_search_output":
		return hasDuplicateSIWCToolFields(item.Get("tools"))
	case "tool_search_call":
		arguments := item.Get("arguments")
		if arguments.Type == gjson.String && json.Valid([]byte(arguments.Str)) {
			return hasDuplicateJSONObjectKeys(gjson.Parse(arguments.Str))
		}
		return hasDuplicateJSONObjectKeys(arguments)
	}
	return false
}

func hasDuplicateSIWCToolFields(tools gjson.Result) bool {
	ambiguous := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		ambiguous = hasDuplicateJSONObjectKeys(tool)
		switch tool.Get("type").Str {
		case "namespace":
			// normalizeSIWCTools 仅接受一层 namespace 的 function/custom 成员。
			ambiguous = ambiguous || hasDuplicateSIWCObjectFields(tool.Get("tools"))
		case "tool_search":
			// 客户端搜索会解释 parameters.type，其他工具的 schema 保持 opaque。
			ambiguous = ambiguous || hasDuplicateJSONObjectKeys(tool.Get("parameters"))
		}
		return !ambiguous
	})
	return ambiguous
}

func hasDuplicateSIWCObjectFields(list gjson.Result) bool {
	if !list.IsArray() {
		return false
	}
	ambiguous := false
	list.ForEach(func(_, object gjson.Result) bool {
		ambiguous = hasDuplicateJSONObjectKeys(object)
		return !ambiguous
	})
	return ambiguous
}

const siwcHTTPPlanKey = "openai_siwc_http_plan"
const siwcAgentHistoryKey = "openai_siwc_agent_history"

type siwcHTTPPlan struct {
	accountID    int64
	mapping      apicompat.ResponsesClientToolMapping
	cacheSession string
}

type siwcHTTPMappingContextKey struct{}

func prepareSIWCHTTPRequest(c *gin.Context, account *domain.Account, body []byte, transport siwcRequestTransport) ([]byte, error) {
	if account == nil || !account.IsOpenAISIWC() {
		return body, nil
	}
	hasAgentMessage := siwcHasAgentMessage(body)
	plan, err := prepareSIWCRequestPlanWithOptions(body, transport, false, nil, siwcRequestOptionsForAccount(account))
	if err != nil {
		return body, err
	}
	stageSIWCRequestPlan(c, account, plan, "")
	if hasAgentMessage && c != nil {
		// Diagnostics intentionally cap the item list. Agent history is a
		// semantic protection for dedup and must not disappear merely because
		// the marker is beyond that diagnostic budget.
		c.Set(siwcAgentHistoryKey, true)
	}
	return plan.body, nil
}

func stageSIWCRequestPlan(c *gin.Context, account *domain.Account, plan *siwcRequestPlan, cacheSession string) {
	if c != nil {
		c.Set(siwcHTTPPlanKey, siwcHTTPPlan{accountID: account.ID, mapping: plan.mapping, cacheSession: cacheSession})
		if plan.stats.HasAgentMessage {
			c.Set(siwcAgentHistoryKey, true)
		}
	}
	if !plan.stats.Complete || plan.stats.TotalBytes >= 1<<20 {
		logger.L().Info("openai.siwc.request_shape", zap.Int64("account_id", account.ID),
			zap.Int("sent_bytes", len(plan.body)), zap.Any("shape", plan.stats))
	}
}

func stagedSIWCHTTPPlan(c *gin.Context, account *domain.Account) siwcHTTPPlan {
	if c != nil && account != nil && account.IsOpenAISIWC() {
		value, _ := c.Get(siwcHTTPPlanKey)
		if current, ok := value.(siwcHTTPPlan); ok && current.accountID == account.ID {
			return current
		}
	}
	return siwcHTTPPlan{}
}

func siwcHTTPMapping(c *gin.Context, account *domain.Account) apicompat.ResponsesClientToolMapping {
	return stagedSIWCHTTPPlan(c, account).mapping
}

func withSIWCHTTPMapping(ctx context.Context, c *gin.Context, account *domain.Account) context.Context {
	if native, _ := ctx.Value(siwcWSDeliveryContextKey{}).(bool); native {
		return ctx
	}
	if mapping := siwcHTTPMapping(c, account); !mapping.Empty() {
		return context.WithValue(ctx, siwcHTTPMappingContextKey{}, mapping)
	}
	return ctx
}

func writeSIWCPlanError(c *gin.Context, err error) {
	if problem, ok := err.(*siwcInputError); ok {
		problem.writeHTTP(c)
		return
	}
	ops.MarkClientRequestError(c)
	writeSIWCError(c, http.StatusBadRequest, "invalid_request_error", err.Error(), "input")
}
