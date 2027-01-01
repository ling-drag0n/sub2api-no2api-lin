package gateway

import (
	"encoding/json"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Gin 上下文随客户端连接而非上游账号存活。重调度时只交接标识，不持有请求或历史。
const openAIWSBridgeIdentityKey = "openai_ws_bridge_identity"

func usesOpenAIWSBridgeHistory(account *domain.Account) bool {
	return account.IsOpenAIApiKey() || (account.IsOpenAIOAuth() && !account.IsOpenAISIWC() && !account.IsExcelBPSEnabled() &&
		!account.IsOpenAIPassthroughEnabled() && !account.IsOpenAIAgentIdentity() && !account.IsOpenAIPersonalAccessToken() && !account.IsShadow())
}

type openAIWSBridgeIdentity struct {
	thread, session, lane, window string
}

func openAIWSBridgeFrameIdentity(c *gin.Context, raw []byte) openAIWSBridgeIdentity {
	session, thread, lane := codexClientConversation(c, gjson.GetBytes(raw, "client_metadata"), "")
	window, _, _ := strings.Cut(codexInboundHeaderValue(c, "x-codex-window-id"), ":")
	return openAIWSBridgeIdentity{thread: gatewayprotocol.FirstNonEmptyString(thread, window), session: session, lane: lane}
}

func (id openAIWSBridgeIdentity) conflicts(next openAIWSBridgeIdentity) bool {
	return (id.thread != "" && next.thread != "" && next.thread != id.thread) ||
		(id.session != "" && next.session != "" && next.session != id.session) || id.lane != next.lane
}

// 使用客户端原始标识，在补预热默认值、拼接历史或换号之前统一决定是否断开旧链。
func (id *openAIWSBridgeIdentity) advance(next openAIWSBridgeIdentity, raw []byte) ([]byte, bool, error) {
	frame, boundary, err := openaiws.NormalizeOpenAIWSContextWindowBoundary(raw, next.window, id.window)
	if err != nil {
		return nil, false, err
	}
	if boundary.Changed || id.conflicts(next) {
		// 换窗口时客户端可能仍携带旧锚点，已由上面的边界处理移除。
		// 只换线程则不接受依赖原线程的增量，要求发送独立完整输入。
		coverage := gatewayprotocol.AnalyzeToolCallOutputContextCoverageBytes(frame)
		if strings.TrimSpace(gjson.GetBytes(frame, "previous_response_id").String()) != "" ||
			(coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs) {
			return nil, false, openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation,
				"continuation does not belong to this HTTP session; resend full input without previous_response_id", nil)
		}
		*id = next
		return frame, true, nil
	}
	// 同一连接允许省略标识，也允许后续帧首次声明标识。
	next.thread = gatewayprotocol.FirstNonEmptyString(next.thread, id.thread)
	next.session = gatewayprotocol.FirstNonEmptyString(next.session, id.session)
	next.window = gatewayprotocol.FirstNonEmptyString(next.window, id.window)
	*id = next
	return frame, false, nil
}

func bridgeReplayItemsBytes(items []json.RawMessage) int {
	size := len(items) * bridgeReplayItemOverhead
	for _, item := range items {
		size += len(item)
	}
	return size
}

func bridgeReplayInputFits(input gjson.Result, limit int) bool {
	if !input.IsArray() {
		return !input.Exists() || len(input.Raw)+bridgeReplayItemOverhead <= limit
	}
	remaining := limit - len(input.Raw)
	input.ForEach(func(_, _ gjson.Result) bool {
		remaining -= bridgeReplayItemOverhead
		return remaining >= 0
	})
	return remaining >= 0
}

// 仅交还尚未发送的独立请求或可还原为完整历史的增量。nil 表示交由原连接处理。
func portableBridgeFrame(raw []byte, model, lastID string, history []json.RawMessage, tools json.RawMessage, lost bool) ([]byte, error) {
	frame := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(raw))
	if kind := frame.Get("type").String(); kind != "" && kind != "response.create" {
		return nil, nil
	}
	if !gjson.ValidBytes(raw) || !frame.IsObject() || !openaiws.WSJSONUnambiguous(frame) {
		return nil, nil
	}
	if m := strings.TrimSpace(frame.Get("model").String()); m != "" {
		model = m
	}
	parent := strings.TrimSpace(frame.Get("previous_response_id").String())
	if parent != "" && frame.Get("store").Type == gjson.True {
		return nil, nil
	}
	coverage := gatewayprotocol.AnalyzeToolCallOutputContextCoverageBytes(raw)
	replay := parent != "" || coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs
	if replay && (lost || len(history) == 0 || parent != "" && parent != lastID) {
		return nil, nil
	}
	// 单帧太大时不参与重调度，只有确实需要合并历史且合并超限才结束连接。
	if !bridgeReplayInputFits(frame.Get("input"), openAIWSBridgeHistoryLimit) {
		return nil, nil
	}

	if !frame.Get("tools").Exists() && len(tools) > 0 {
		var err error
		raw, err = sjson.SetRawBytes(raw, "tools", tools)
		if err != nil {
			return nil, err
		}
	}
	if !openaiws.ReplayToolsPortable(gjson.GetBytes(raw, "tools")) {
		return nil, nil
	}
	items, _, err := openaiws.OpenAIWSExtractNormalizedInputSequence(raw)
	if err != nil {
		return nil, err
	}
	if !replay {
		if !openaiws.ReplayItemsPortable(items) || frame.Get("conversation").Exists() || frame.Get("conversation_id").Exists() {
			return nil, nil
		}
		return sjson.SetBytes(raw, "model", model)
	}
	if bridgeReplayItemsBytes(history)+bridgeReplayItemsBytes(items) > openAIWSBridgeHistoryLimit {
		return nil, openAIWSBridgeHistoryCloseError()
	}
	// 换号前不得用同连接修复逻辑删除尚未返回结果的并行调用。
	full := openaiws.MergeOpenAIWSFailoverInput(history, items)
	next, safe, err := openaiws.BuildOpenAIWSCurrentTurnRetryPayload(raw, full, true, model)
	if !safe {
		return nil, err
	}
	return next, err
}
