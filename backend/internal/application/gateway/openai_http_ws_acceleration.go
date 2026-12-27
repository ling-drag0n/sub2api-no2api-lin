package gateway

import (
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

func (s *OpenAIGatewayService) openAIHTTPWSSSEAccelerationConfig() config.GatewayOpenAIWSConfig {
	if s == nil || s.cfg == nil {
		return config.GatewayOpenAIWSConfig{}
	}
	return s.cfg.Gateway.OpenAIWS
}

// resolveOpenAIWSDecisionForHTTPAcceleration keeps the client-facing protocol
// unchanged while allowing a narrowly defined first HTTP streaming turn to use
// the existing Responses WSv2 relay. HTTP acceleration is a separate axis from
// account WS mode: the global WS capability and this account opt-in are the
// only WS capability gates here. Requests outside the replay-safe boundary
// remain on the original HTTP/SSE path.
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
	if !httpStreamWSAccelerationEligible(c, account, body, compact, wsCfg) {
		return resolveOpenAIWSDecisionByClientTransport(decision, clientTransport)
	}
	return domain.OpenAIWSProtocolDecision{
		Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2,
		Reason:    openAIHTTPWSSSEAccelerationReason,
	}
}

func httpStreamWSAccelerationEligible(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	compact bool,
	wsCfg config.GatewayOpenAIWSConfig,
) bool {
	if account == nil || account.Concurrency <= 0 || !account.IsOpenAIWSSSEAccelerationEnabled() || account.IsOpenAIWSForceHTTPEnabled() || account.IsOpenAIPassthroughEnabled() {
		return false
	}
	if wsCfg.ForceHTTP || !wsCfg.Enabled || !wsCfg.OAuthEnabled || !wsCfg.ResponsesWebsocketsV2 {
		return false
	}
	if compact {
		return false
	}
	if c != nil && isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader)) {
		return false
	}
	if isOpenAICompatMessagesBridgeBodyForRequest(c, body) ||
		domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(account) ||
		shouldForwardDeepSeekCompatViaChatCompletions(c, account, body) {
		return false
	}
	if !gjson.ValidBytes(body) || gjson.GetBytes(body, "stream").Type != gjson.True {
		return false
	}
	// The first turn must not carry a server-side continuation anchor. The
	// subsequent request can use HTTP/SSE and replay its complete input instead.
	if gjson.GetBytes(body, "previous_response_id").Exists() {
		return false
	}
	// HTTP tool history is owned by the HTTP/SSE path. The WS relay cannot
	// publish a complete tool snapshot for a later function_call_output turn,
	// so keep tool-bearing requests on the original HTTP path.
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
