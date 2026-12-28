package gateway

import (
	"bytes"
	"errors"
	"strings"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const openAIHTTPWSSSEAccelerationReason = "http_sse_acceleration"
const openAIHTTPWSSessionReason = "http_ws_full_session"

func (s *OpenAIGatewayService) openAIHTTPWSSSEAccelerationConfig() config.GatewayOpenAIWSConfig {
	if s == nil || s.cfg == nil {
		return config.GatewayOpenAIWSConfig{}
	}
	return s.cfg.Gateway.OpenAIWS
}

// HTTP 入站只在这里选择加速模式，原生 WS 保持原路由。
// 账号与模型改写请求后，Forward 还会按所选模式复查实际出站内容。
func resolveOpenAIWSDecisionForHTTPAcceleration(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	compact bool,
	clientTransport OpenAIClientTransport,
	decision domain.OpenAIWSProtocolDecision,
	wsCfg config.GatewayOpenAIWSConfig,
) domain.OpenAIWSProtocolDecision {
	if clientTransport != OpenAIClientTransportHTTP {
		return decision
	}
	mode := account.ResolveOpenAIHTTPWSSessionMode()
	if mode == domain.OpenAIHTTPWSSessionModeFullSession {
		if !httpWSSessionEligible(c, account, body, compact, wsCfg) {
			return resolveOpenAIWSDecisionByClientTransport(decision, clientTransport)
		}
		return domain.OpenAIWSProtocolDecision{
			Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
			Reason:    openAIHTTPWSSessionReason,
		}
	}
	if mode != domain.OpenAIHTTPWSSessionModeFirstTurn || !httpStreamWSAccelerationEligible(c, account, body, compact, wsCfg) {
		return resolveOpenAIWSDecisionByClientTransport(decision, clientTransport)
	}
	return domain.OpenAIWSProtocolDecision{
		Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
		Reason:    openAIHTTPWSSSEAccelerationReason,
	}
}

func httpWSAccelerationEligible(c *gin.Context, account *domain.Account, body []byte, compact bool, wsCfg *config.GatewayOpenAIWSConfig) bool {
	if account == nil || account.Concurrency <= 0 || account.IsOpenAIWSForceHTTPEnabled() || account.IsOpenAIPassthroughEnabled() {
		return false
	}
	if wsCfg.ForceHTTP || !wsCfg.Enabled || !wsCfg.OAuthEnabled || !wsCfg.ResponsesWebsocketsV2 || compact {
		return false
	}
	if account.IsOpenAISIWC() || isOpenAICompatMessagesBridgeBodyForRequest(c, body) ||
		domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(account) ||
		shouldForwardDeepSeekCompatViaChatCompletions(c, account, body) {
		return false
	}
	return bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) && gjson.ValidBytes(body)
}

func httpWSSessionEligible(c *gin.Context, account *domain.Account, body []byte, compact bool, wsCfg config.GatewayOpenAIWSConfig) bool {
	if !httpWSAccelerationEligible(c, account, body, compact, &wsCfg) {
		return false
	}
	if stream := gjson.GetBytes(body, "stream"); stream.Exists() && stream.Type != gjson.True && stream.Type != gjson.False {
		return false
	}
	if background := gjson.GetBytes(body, "background"); background.Exists() && background.Type != gjson.False {
		return false
	}
	return !gjson.GetBytes(body, "conversation").Exists()
}

func httpStreamWSAccelerationEligible(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	compact bool,
	wsCfg config.GatewayOpenAIWSConfig,
) bool {
	if c != nil && isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader)) {
		return false
	}
	if !httpWSAccelerationEligible(c, account, body, compact, &wsCfg) || gjson.GetBytes(body, "stream").Type != gjson.True {
		return false
	}
	// The first turn must not carry a server-side continuation anchor. The
	// subsequent request can use HTTP/SSE and replay its complete input instead.
	if gjson.GetBytes(body, "previous_response_id").Exists() {
		return false
	}
	// 首轮模式不维护跨轮工具历史，工具请求留在原 HTTP 路径。
	if tools := gjson.GetBytes(body, "tools"); tools.Exists() && (!tools.IsArray() || len(tools.Array()) > 0) {
		return false
	}
	if input := gjson.GetBytes(body, "input"); input.IsArray() {
		for _, item := range input.Array() {
			typeName := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
			if typeName == "additional_tools" && item.Get("tools").IsArray() && len(item.Get("tools").Array()) > 0 {
				return false
			}
		}
	}
	return openaiws.OpenAIWSHTTPReplaySafeBody(body)
}

func isOpenAIHTTPWSSSEAccelerationDecision(decision domain.OpenAIWSProtocolDecision) bool {
	return decision.Reason == openAIHTTPWSSSEAccelerationReason
}

func isOpenAIHTTPWSSessionDecision(decision domain.OpenAIWSProtocolDecision) bool {
	return decision.Reason == openAIHTTPWSSessionReason
}

func isOpenAIHTTPWSClientBridgeDecision(decision domain.OpenAIWSProtocolDecision) bool {
	return isOpenAIHTTPWSSSEAccelerationDecision(decision) || isOpenAIHTTPWSSessionDecision(decision)
}

func (s *OpenAIGatewayService) writeOpenAIHTTPWSSessionUnavailable(c *gin.Context, account *domain.Account) error {
	err := openaiws.WrapOpenAIWSFallback("http_ws_continuation_unavailable", errors.New("HTTP WebSocket continuation is unavailable; resend the complete input history"))
	s.writeOpenAIWSFallbackErrorResponse(c, account, err)
	return err
}

// HTTP→WS acceleration may fall back only when the upstream connection never
// reached the request-writing phase. A dial error is the only error shape that
// proves this; write/read failures are ambiguous and must not replay the body.
func canFallbackOpenAIHTTPWSSSEAcceleration(err error) bool {
	var dialErr *openaiws.OpenAIWSDialError
	if err == nil || !errors.As(err, &dialErr) || dialErr == nil {
		return false
	}
	switch dialErr.StatusCode {
	case 0, 400, 404, 405, 426, 500, 502, 503, 504:
		return true
	default:
		return false
	}
}
