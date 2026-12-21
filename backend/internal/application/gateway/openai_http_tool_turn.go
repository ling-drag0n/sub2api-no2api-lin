package gateway

import (
	"context"
	"crypto/sha256"
	"net/http"
	"strings"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const httpToolTurnKey = "openai_http_tool_turn"

// HTTPToolTurn 是一条 HTTP 请求的临时状态，不用于 WebSocket、失败重放或计费。
type HTTPToolTurn struct {
	scope    httpToolScope
	previous *httpToolSnapshot
	input    gjson.Result
	response string
	output   string
}

// PrepareHTTPToolInput 在内容审核、预算估算和账号选择前完成归一化。
// 无显式存储请求时，只有当前 input 中完整可证明的调用可以配对。
func (s *OpenAIGatewayService) PrepareHTTPToolInput(c *gin.Context, key *domain.APIKey, userID int64, body []byte, allowHistory bool) ([]byte, *HTTPToolTurn, HTTPToolInputProblem) {
	var problem HTTPToolInputProblem
	if OpenAIRequestBodyMayHaveInputItemType(c, body, "function_call_output") {
		body, problem = prepareInlineHTTPToolInput(body)
	}
	if !allowHistory || (problem != "" && problem != httpToolNoHistory && problem != httpToolUnknownRef) ||
		openAIRequestBodyFieldView(c, body, "store").Type != gjson.True {
		return body, nil, problem
	}
	scope, ok := httpToolHistoryScope(c, key, userID, jsonview.ParseRaw(body))
	if !ok {
		return body, nil, problem
	}
	turn := &HTTPToolTurn{scope: scope}
	if problem != "" {
		turn.previous = s.httpToolHistory.lookup(scope)
		if turn.previous == nil {
			return body, nil, problem
		}
		restored, ok := turn.previous.restore(body)
		if !ok {
			return body, nil, problem
		}
		body = restored
	}
	turn.input = openAIRequestBodyFieldView(c, body, "input")
	return body, turn, ""
}

func (t *HTTPToolTurn) Restored() bool {
	return t != nil && t.previous != nil
}

// 不能只依赖粘性调度。先限制本地账号，再在获取槽位后用完整账号复核归属。
func (t *HTTPToolTurn) WithAffinity(ctx context.Context) context.Context {
	if !t.Restored() {
		return ctx
	}
	id := t.previous.accountID
	pinned := withCodexContinuationSchedulingAffinity(ctx, func(a *domain.Account) bool {
		return a != nil && a.ID == id && codexContinuationSchedulingMatches(ctx, a)
	})
	return appscheduler.WithSchedulerCandidatePriorityIDs(pinned, []int64{id})
}

func httpToolPrincipal(a *domain.Account, model string) ([sha256.Size]byte, bool) {
	if a == nil || a.ID <= 0 || !a.IsOpenAI() {
		return [sha256.Size]byte{}, false
	}
	model += "\x00" + a.GetMappedModel(model)
	switch {
	case a.IsOpenAIOAuth() && strings.TrimSpace(a.GetChatGPTAccountID()) != "":
		return sha256.Sum256([]byte("oauth\x00" + a.GetChatGPTAccountID() + "\x00" + a.GetChatGPTUserID() + "\x00" + a.CodexVirtualClientKey() + "\x00" + model)), true
	case a.IsOpenAIApiKey() && strings.TrimSpace(a.GetOpenAIApiKey()) != "":
		return sha256.Sum256([]byte("apikey\x00" + a.GetOpenAIBaseURL() + "\x00" + a.GetOpenAIApiKey() + "\x00" + model)), true
	default:
		return [sha256.Size]byte{}, false
	}
}

// 只在原生 HTTP Responses 入口使用。认领失败时没有上游 I/O，且沿用原有的
// 槽位释放、流式错误格式及结算路径。一个失败或取消的 attempt 不发布任何历史。
func (s *OpenAIGatewayService) ForwardHTTPToolTurn(ctx context.Context, c *gin.Context, account *domain.Account, body []byte, turn *HTTPToolTurn) (*domain.OpenAIForwardResult, error) {
	if turn == nil {
		return s.Forward(ctx, c, account, body)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	principal, known := httpToolPrincipal(account, openAIRequestBodyFieldView(c, body, "model").Str)
	if turn.Restored() && (!known || turn.previous.accountID != account.ID || turn.previous.principal != principal) {
		return nil, newCodexContinuationTerminalError("Tool call owner changed. Resend the original input and previous response.output items.", nil)
	}
	slot, accepted := s.httpToolHistory.begin(turn.scope, turn.previous)
	if !accepted {
		return nil, newCodexContinuationTerminalError("Tool call history expired or already consumed. Check the previous request before resending.", nil)
	}
	var snapshot *httpToolSnapshot
	defer func() { s.httpToolHistory.finish(turn.scope, slot, snapshot) }()
	if !known || slot == nil || len(turn.input.Raw) > httpToolHistoryBytes {
		return s.Forward(ctx, c, account, body)
	}
	turn.response, turn.output = "", ""
	c.Set(httpToolTurnKey, turn)
	defer c.Set(httpToolTurnKey, nil)
	result, err := s.Forward(ctx, c, account, body)
	if err == nil && result != nil && !result.ClientDisconnect && !result.OpenAIWSMode && ctx.Err() == nil &&
		c.Request.Context().Err() == nil && !c.IsAborted() && c.Writer.Status() == http.StatusOK && GetOpsCyberPolicy(c) == nil &&
		turn.response != "" && turn.response == result.ResponseID {
		snapshot = buildHTTPToolSnapshot(turn.input, turn.output)
		if snapshot != nil {
			snapshot.accountID, snapshot.principal = account.ID, principal
		}
	}
	return result, err
}

func activeHTTPToolTurn(c *gin.Context) *HTTPToolTurn {
	if c == nil {
		return nil
	}
	value, _ := c.Get(httpToolTurnKey)
	turn, _ := value.(*HTTPToolTurn)
	return turn
}

func discardHTTPToolResponse(c *gin.Context) {
	if turn := activeHTTPToolTurn(c); turn != nil {
		turn.output = ""
	}
}

// 读取最终发给客户端的快照，不从 delta 猜参数、不保存上游错误或半截数据。
// 仅在显式存储的请求中解析一次，普通 SSE token 不进入这里。
func captureHTTPToolResponse(c *gin.Context, body []byte, stream bool) {
	turn := activeHTTPToolTurn(c)
	if turn == nil {
		return
	}
	root := jsonview.ParseRaw(body)
	if stream {
		if kind := root.Get("type").Str; (kind != "response.completed" && kind != "response.done") || hasDuplicateJSONObjectKeys(root) {
			turn.output = ""
			return
		}
		root = root.Get("response")
	}
	output := root.Get("output")
	if turn.response != "" || root.Get("status").Str != "completed" || root.Get("error").Type != gjson.Null ||
		root.Get("incomplete_details").Type != gjson.Null || strings.TrimSpace(root.Get("id").Str) == "" ||
		!output.IsArray() || len(output.Raw)+len(turn.input.Raw) > httpToolHistoryBytes ||
		!output.Get(`#(type=="function_call")`).Exists() || hasDuplicateJSONObjectKeys(root) || !gjson.ValidBytes(body) {
		turn.output = ""
		return
	}
	turn.response = strings.Clone(root.Get("id").Str)
	turn.output = strings.Clone(output.Raw)
}
