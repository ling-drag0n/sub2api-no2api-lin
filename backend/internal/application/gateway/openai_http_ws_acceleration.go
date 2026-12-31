package gateway

import (
	"bytes"
	"errors"
	"net/http"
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
	switch account.ResolveOpenAIHTTPWSSessionMode() {
	case domain.OpenAIHTTPWSSessionModeFullSession:
		if httpWSSessionEligible(c, account, body, compact, wsCfg) {
			return domain.OpenAIWSProtocolDecision{
				Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
				Reason:    openAIHTTPWSSessionReason,
			}
		}
	case domain.OpenAIHTTPWSSessionModeFirstTurn:
		// 普通 OAuth 复用账号 WSv2 决策；SIWC 有独立的传输约定。
		if !account.IsOpenAISIWC() && (decision.Transport != domain.OpenAIUpstreamTransportResponsesWebsocketV2 ||
			!isNativeResponsesHTTP(c) || c.Request.Method != http.MethodPost) {
			break
		}
		if httpStreamWSAccelerationEligible(c, account, body, compact, wsCfg) {
			return domain.OpenAIWSProtocolDecision{
				Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
				Reason:    openAIHTTPWSSSEAccelerationReason,
			}
		}
	}
	return resolveOpenAIWSDecisionByClientTransport(decision, clientTransport)
}

func httpWSRequestEligible(c *gin.Context, account *domain.Account, body []byte, compact bool, wsCfg config.GatewayOpenAIWSConfig) bool {
	if account == nil || account.Concurrency <= 0 || account.IsOpenAIWSForceHTTPEnabled() || account.IsOpenAIPassthroughEnabled() {
		return false
	}
	if wsCfg.ForceHTTP || !wsCfg.Enabled || !wsCfg.OAuthEnabled || !wsCfg.ResponsesWebsocketsV2 || compact {
		return false
	}
	return !isOpenAICompatMessagesBridgeBodyForRequest(c, body) &&
		!domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(account) &&
		!shouldForwardDeepSeekCompatViaChatCompletions(c, account, body)
}

func httpWSSessionEligible(c *gin.Context, account *domain.Account, body []byte, compact bool, wsCfg config.GatewayOpenAIWSConfig) bool {
	if !httpWSRequestEligible(c, account, body, compact, wsCfg) || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) || !gjson.ValidBytes(body) {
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
	if !httpWSRequestEligible(c, account, body, compact, wsCfg) || gjson.GetBytes(body, "stream").Type != gjson.True {
		return false
	}
	// 普通 OAuth 首次提交不套用 Full 会话和写后重放的限制。
	if !account.IsOpenAISIWC() {
		return strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) == ""
	}
	// SIWC 首轮模式不维护跨轮工具历史，工具请求仍走 HTTP。
	if (c != nil && isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader))) ||
		gjson.GetBytes(body, "previous_response_id").Exists() {
		return false
	}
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

// 普通 OAuth 首轮加速按 dialKey 独立退避，不读写原生 WS 的账号级冷却。
func usesOpenAIWSAccountCooldown(account *domain.Account, decision domain.OpenAIWSProtocolDecision) bool {
	return !isOpenAIHTTPWSSSEAccelerationDecision(decision) || account.IsOpenAISIWC()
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
	case 0, 400, 404, 405, 426, 502, 503, 504:
		return true
	default:
		return false
	}
}
