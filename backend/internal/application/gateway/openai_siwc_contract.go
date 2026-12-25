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

// 对应 Dean prepareSIWCRequest：同一次解码用于诊断和搜索转换，再交原始
// JSON 输入适配器处理引用与工具配对。无需搜索转换时保留原件字节。
func prepareSIWCRequestPlan(body []byte, transport siwcRequestTransport, continuation bool, prior siwcSearchCalls) (*siwcRequestPlan, error) {
	invalid := func(param, code, hint string) (*siwcRequestPlan, error) {
		return nil, &siwcInputError{param, code, hint}
	}
	if !json.Valid(body) || !gjson.ParseBytes(body).IsObject() {
		return invalid("input", "invalid_request", "provide a Responses request object")
	}
	if hasDuplicateSIWCJSONFields(gjson.ParseBytes(body)) {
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
	clientSearch, err := lowerSIWCClientSearch(request, prior)
	if err != nil {
		return nil, err
	}
	toolsChanged, err := normalizeSIWCTools(request)
	if err != nil {
		return nil, err
	}
	if clientSearch || toolsChanged || singleInput {
		body, err = json.Marshal(request)
		if err != nil {
			return invalid("tools", "invalid_tools", "provide encodable client search tools")
		}
	}
	plan.mapping.ToolSearch = clientSearch
	prepared, problem := prepareSIWCInput(body, websocket && continuation)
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
	plan.body, err = normalizeOpenAISIWCFields(prepared, transport == siwcTransportCompact, websocket)
	if err != nil {
		return nil, err
	}
	return plan, nil
}

func hasDuplicateSIWCJSONFields(value gjson.Result) bool {
	return hasDuplicateSIWCJSONFieldsBounded(value, 0, new(int))
}

const (
	// Duplicate-key detection is a structural preflight, not a schema walker.
	// Keep a hard budget so deeply nested caller-provided JSON cannot consume
	// unbounded stack/CPU before the normal request-size limits run.
	siwcDuplicateJSONMaxDepth = 128
	siwcDuplicateJSONMaxNodes = 32768
)

func hasDuplicateSIWCJSONFieldsBounded(value gjson.Result, depth int, nodes *int) bool {
	*nodes++
	if *nodes > siwcDuplicateJSONMaxNodes {
		return true
	}
	if !value.IsObject() && !value.IsArray() {
		return false
	}
	if depth > siwcDuplicateJSONMaxDepth {
		return true
	}
	if value.IsObject() && hasDuplicateJSONObjectKeys(value) {
		return true
	}
	ambiguous := false
	value.ForEach(func(_, child gjson.Result) bool {
		ambiguous = hasDuplicateSIWCJSONFieldsBounded(child, depth+1, nodes)
		return !ambiguous
	})
	return ambiguous
}

const siwcHTTPPlanKey = "openai_siwc_http_plan"
const siwcAgentHistoryKey = "openai_siwc_agent_history"

type siwcHTTPPlan struct {
	accountID int64
	mapping   apicompat.ResponsesClientToolMapping
}

type siwcHTTPMappingContextKey struct{}

func prepareSIWCHTTPRequest(c *gin.Context, account *domain.Account, body []byte, transport siwcRequestTransport) ([]byte, error) {
	if account == nil || !account.IsOpenAISIWC() {
		return body, nil
	}
	plan, err := prepareSIWCRequestPlan(body, transport, false, nil)
	if err != nil {
		return body, err
	}
	stageSIWCRequestPlan(c, account, plan)
	return plan.body, nil
}

func stageSIWCRequestPlan(c *gin.Context, account *domain.Account, plan *siwcRequestPlan) {
	if c != nil {
		c.Set(siwcHTTPPlanKey, siwcHTTPPlan{account.ID, plan.mapping})
		if plan.stats.HasAgentMessage {
			c.Set(siwcAgentHistoryKey, true)
		}
	}
	if !plan.stats.Complete || plan.stats.TotalBytes >= 1<<20 {
		logger.L().Info("openai.siwc.request_shape", zap.Int64("account_id", account.ID),
			zap.Int("sent_bytes", len(plan.body)), zap.Any("shape", plan.stats))
	}
}

func siwcHTTPMapping(c *gin.Context, account *domain.Account) apicompat.ResponsesClientToolMapping {
	if c != nil && account != nil && account.IsOpenAISIWC() {
		value, _ := c.Get(siwcHTTPPlanKey)
		if current, ok := value.(siwcHTTPPlan); ok && current.accountID == account.ID {
			return current.mapping
		}
	}
	return apicompat.ResponsesClientToolMapping{}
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
