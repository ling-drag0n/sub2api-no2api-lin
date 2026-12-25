package gateway

import (
	"context"
	"crypto/sha256"
	"net/http"
	"strings"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const httpToolTurnKey = "openai_http_tool_turn"

// HTTPToolTurn 是一条 HTTP 请求的临时状态，不用于 WebSocket、失败重放或计费。
type HTTPToolTurn struct {
	keyID    int64
	revision uint64
	results  []string
	history  *httpToolHistory
	scope    httpToolScope
	started  bool
	slot     *httpToolSlot
	previous *httpToolSnapshot
	input    gjson.Result
	frames   httpToolSSEItems
	response string
	output   string
}

// PrepareHTTPToolInput 仅在开关命中时分析。nil turn 表示继续走原版校验和转发。
// shadow 不访问历史，不把请求内容、调用 ID 或身份带入观察日志。
func (s *OpenAIGatewayService) PrepareHTTPToolInput(c *gin.Context, key *domain.APIKey, userID int64, body []byte) ([]byte, *HTTPToolTurn, HTTPToolInputProblem) {
	if s == nil || s.settingService == nil || key == nil {
		return body, nil, ""
	}
	mode, revision := s.settingService.HTTPToolCompatForKey(key.ID)
	if mode != appsettings.HTTPToolCompatOn && mode != appsettings.HTTPToolCompatShadow {
		return body, nil, ""
	}
	prepared, ids, problem := prepareInlineHTTPToolInput(body)
	if mode == appsettings.HTTPToolCompatShadow {
		logHTTPToolShadow(logger.L(), len(ids), !sameOpenAIRequestBody(prepared, body), problem)
		return body, nil, ""
	}
	if problem != "" && problem != httpToolNoHistory && problem != httpToolUnknownRef {
		return body, nil, problem
	}
	root := jsonview.ParseRaw(prepared)
	scope, scoped := httpToolSessionScope(c, key, userID, root, revision)
	if !scoped && len(ids) == 0 {
		return body, nil, problem
	}
	turn := &HTTPToolTurn{keyID: key.ID, revision: revision, results: ids, scope: scope}
	if scoped {
		turn.history = &s.httpToolHistory
	}
	mayStore := scoped && canStoreHTTPToolHistory(root)
	if problem != "" {
		if !mayStore {
			return body, nil, problem
		}
		turn.previous = s.httpToolHistory.lookup(scope)
		if turn.previous == nil {
			return body, nil, problem
		}
		restored, restoredIDs := turn.previous.restore(prepared)
		if len(restoredIDs) == 0 {
			return body, nil, problem
		}
		turn.results = restoredIDs
		prepared = restored
		root = jsonview.ParseRaw(prepared)
	}
	if mayStore {
		if input := root.Get("input"); len(input.Raw) <= httpToolHistoryBytes {
			turn.input = input
		}
	}
	return prepared, turn, ""
}

// 日志入口只接受计数、布尔值和校验分类，不接收正文、身份或调用 ID。
func logHTTPToolShadow(log *zap.Logger, results int, normalized bool, problem HTTPToolInputProblem) {
	outcome := string(problem)
	if outcome == "" {
		if results == 0 {
			return
		}
		outcome = "paired"
		if normalized {
			outcome = "normalized"
		}
	}
	log.Info("openai.http_tool_compat.shadow", zap.String("outcome", outcome))
}

func (t *HTTPToolTurn) Restored() bool {
	return t != nil && t.previous != nil
}

// 一个请求只占一次位置。后续换号沿用原位置，不能覆盖已经开始的新一轮。
func (t *HTTPToolTurn) begin() bool {
	if t.started || t.history == nil {
		return true
	}
	t.started = true
	if !t.input.Exists() && !t.Restored() {
		t.history.invalidate(t.scope)
		return true
	}
	var ok bool
	t.slot, ok = t.history.begin(t.scope, t.previous)
	return ok
}

// Close 在请求结束时清理失败、取消或未产生可用历史的占位。
func (t *HTTPToolTurn) Close() {
	if t.slot != nil {
		t.slot.issued = nil
		t.history.finish(t.scope, t.slot, nil)
		t.slot = nil
	}
}

func (t *HTTPToolTurn) current(s *OpenAIGatewayService) bool {
	mode, revision := s.settingService.HTTPToolCompatForKey(t.keyID)
	return mode == appsettings.HTTPToolCompatOn && revision == t.revision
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

// 同一个账号也可以在两轮之间切换上游协议。仅原生 HTTP Responses 可以
// 保存与接收上下文，避免把前一轮输入传给另一个适配器。
func httpToolPrincipal(c *gin.Context, a *domain.Account, body []byte) ([sha256.Size]byte, bool) {
	if a == nil || a.ID <= 0 || !a.IsOpenAI() || a.IsOpenAISIWC() || a.IsCodexPrewarmContinuationEnabled() ||
		a.IsExcelBPSEnabled() || domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(a) ||
		shouldForwardDeepSeekCompatViaChatCompletions(c, a, body) {
		return [sha256.Size]byte{}, false
	}
	model := openAIRequestBodyFieldView(c, body, "model").Str
	if _, forced := a.ForcedOpenAIResponsesImageModel(model); forced || model == "" {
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
	var principal [sha256.Size]byte
	known := false
	if (turn.input.Exists() || turn.Restored()) && turn.current(s) {
		principal, known = httpToolPrincipal(c, account, body)
	}
	if turn.Restored() && (!known || turn.previous.accountID != account.ID || turn.previous.principal != principal) {
		return nil, newCodexContinuationTerminalError("Tool call owner changed. Resend the original input and previous response.output items.", nil)
	}
	if !turn.begin() {
		return nil, newCodexContinuationTerminalError("Tool call history expired or already consumed. Check the previous request before resending.", nil)
	}
	record := known && turn.slot != nil && turn.input.Exists()
	if !record && len(turn.results) == 0 {
		return s.Forward(ctx, c, account, body)
	}
	if len(turn.results) != 0 {
		ctx = context.WithValue(ctx, httpToolWireKey{}, &httpToolWireGuard{ids: turn.results, restored: turn.Restored()})
	}
	turn.frames, turn.response, turn.output = httpToolSSEItems{}, "", ""
	if turn.slot != nil {
		turn.slot.issued = nil
	}
	c.Set(httpToolTurnKey, turn)
	defer c.Set(httpToolTurnKey, nil)
	result, err := s.Forward(ctx, c, account, body)
	if !record || !turn.current(s) {
		return result, err
	}
	var snapshot *httpToolSnapshot
	if err == nil && result != nil && !result.ClientDisconnect && !result.OpenAIWSMode && ctx.Err() == nil &&
		c.Request.Context().Err() == nil && !c.IsAborted() && len(c.Errors) == 0 && c.Writer.Status() == http.StatusOK && GetOpsCyberPolicy(c) == nil &&
		!turn.frames.invalid && turn.response != "" && turn.response == result.ResponseID {
		snapshot = buildHTTPToolSnapshot(turn.input, turn.output)
		if snapshot != nil {
			snapshot.accountID, snapshot.principal = account.ID, principal
		}
	}
	// 已写出调用后即使断流也可能收到回执。只登记 ID 摘要，绝不发布半截正文。
	if snapshot != nil || (len(turn.slot.issued) != 0 && c.Writer.Written()) {
		turn.history.finish(turn.scope, turn.slot, snapshot)
		turn.slot = nil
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
		turn.frames = httpToolSSEItems{invalid: true}
		turn.output = ""
	}
}

// 读取最终发给客户端的快照，不从 delta 猜参数、不保存上游错误或半截数据。
// 仅在显式存储的请求中解析一次，普通 SSE token 不进入这里。
func captureHTTPToolResponse(c *gin.Context, body []byte, stream, reconstructed bool) {
	observeSIWCSuccessfulTerminal(c, body, stream)
	turn := activeHTTPToolTurn(c)
	if turn == nil || turn.slot == nil || !turn.input.Exists() || turn.frames.invalid {
		return
	}
	root := jsonview.ParseRaw(body)
	if stream {
		if !turn.frames.terminal {
			return
		}
		root = root.Get("response")
	}
	output := root.Get("output")
	if reconstructed || (stream && (!output.Exists() || (output.IsArray() && output.Get("#").Int() == 0))) {
		output = turn.frames.complete(root.Get("id").Str, output)
	}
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
