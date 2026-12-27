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
		Reason:    "http_sse_acceleration_" + normalizeHTTPAccelerationReason(decision.Reason),
	}
}

func httpStreamWSAccelerationEligible(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	compact bool,
	wsCfg config.GatewayOpenAIWSConfig,
) bool {
	if account == nil || !account.IsOpenAIWSSSEAccelerationEnabled() || account.IsOpenAIWSForceHTTPEnabled() || account.IsOpenAIPassthroughEnabled() {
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
	return openaiws.OpenAIWSHTTPReplaySafeBody(body)
}

func isOpenAIHTTPWSSSEAccelerationDecision(decision domain.OpenAIWSProtocolDecision) bool {
	return strings.HasPrefix(strings.TrimSpace(decision.Reason), "http_sse_acceleration_")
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

func normalizeHTTPAccelerationReason(reason string) string {
	reason = strings.TrimSpace(strings.ToLower(reason))
	if reason == "" {
		return "ws_v2"
	}
	var b strings.Builder
	for _, r := range reason {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}
