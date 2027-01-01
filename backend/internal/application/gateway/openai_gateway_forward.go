package gateway

import (
	"context"
	"errors"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openaivideo"
	"github.com/gin-gonic/gin"
)

// Forward forwards request to OpenAI API
func (s *OpenAIGatewayService) Forward(ctx context.Context, c *gin.Context, account *domain.Account, body []byte) (result *domain.OpenAIForwardResult, err error) {
	defer func() { finishSIWCCapabilityAttempt(c, account, result, err) }()
	ctx, observation := beginHTTPCacheTurn(ctx, c, account, body)
	var fallback string
	defer func() {
		observation.finish(result)
		if fallback != "" && result != nil && result.CacheObservation != nil {
			result.CacheObservation.WSFallback = fallback
		}
	}()
	if s.invalidEncryptedLineage.Load() != nil {
		body = s.stripKnownInvalidEncrypted(c, account, body, openaiws.InvalidEncryptedScope{})
	}
	if openaivideo.File(ctx) != nil {
		return s.forwardOpenAICodexVideoRead(ctx, c, account, body)
	}
	if err := ensureOllamaPricing(ctx, c, account, body, s.resolver, s.billingService); err != nil {
		return nil, err
	}

	ctx, route, err := s.prepareOpenAIResponsesRoute(ctx, c, account, body)
	if err != nil {
		return nil, err
	}
	if retry, _ := filteredAttempt(ctx); retry {
		_, forced := account.ForcedOpenAIResponsesImageModel(route.clientModel)
		if forced || route.passthrough || route.compact || route.wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 || s.OpenAIRequestFilteredHost(account) == "" || shouldForwardDeepSeekCompatViaChatCompletions(c, account, route.body) {
			return nil, requestFilteredFailure()
		}
	}
	if result, err, handled := s.forwardOpenAIResponsesAlternative(ctx, c, account, &route); handled {
		return result, err
	}
	if officialResponsesKey(account) {
		if normalized, changed, normalizeErr := stripOpenAIOAuthReasoningContent(route.body); normalizeErr != nil {
			return nil, normalizeErr
		} else if changed {
			route.body = normalized
			route.view = NewOpenAIRequestView(normalized)
		}
	}
	protocol, err := s.configureOpenAIResponsesProtocol(c, account, &route)
	if err != nil {
		return nil, err
	}
	if c != nil && account != nil && account.IsOpenAI() {
		defer c.Set(openAIToolResultRetryKey, nil)
	}
	if account != nil && account.IsOpenAIOAuth() && !account.IsCredentialShadow() && account.Extra[domain.ModelRateLimitsKey] != nil {
		// 发出请求前复制该模型的冷却版本；结束时再读取共享 Extra 会误清并发写入的新版本。
		observed, _ := account.ModelRateLimitSnapshot(account.GetMappedModel(route.clientModel))
		defer func() {
			if err == nil {
				s.recoverCodexModelFallback(ctx, account.ID, observed, result)
			}
		}()
	}
	if route.passthrough {
		return s.forwardOpenAIResponsesPassthrough(ctx, c, account, &route, protocol)
	}
	payload, err := s.prepareOpenAIResponsesPayload(ctx, c, account, &route, protocol)
	if err != nil {
		return nil, err
	}
	// 改写后的工具历史也必须自洽；借用连接前复核实际出站请求。
	if isOpenAIHTTPWSSSEAccelerationDecision(route.wsDecision) &&
		(!httpStreamWSAccelerationEligible(c, account, payload.body, route.compact, s.openAIHTTPWSSSEAccelerationConfig()) ||
			(!account.IsOpenAISIWC() && !openaiws.OpenAIWSHTTPFullInputBody(payload.body))) {
		route.wsDecision = openaiws.OpenAIWSHTTPDecision("http_sse_acceleration_payload_ineligible")
	} else if isOpenAIHTTPWSSessionDecision(route.wsDecision) &&
		!httpWSSessionEligible(c, account, payload.body, route.compact, s.openAIHTTPWSSSEAccelerationConfig()) {
		route.wsDecision = openaiws.OpenAIWSHTTPDecision("http_ws_full_session_payload_ineligible")
	}
	// Only the prepared payload and its replay body are needed during transport.
	route.body = nil
	route.view = openAIRequestView{}
	route.canonicalImageIntentBody = nil
	route.integrityOriginalBody = nil

	defer s.StartOpenAIResponsePreparationKeepalive(ctx, c, account, route.stream)()
	token, _, err := s.openAIInferenceCredential(ctx, account)
	if err != nil {
		return nil, err
	}
	if route.wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 && !isOpenAIHTTPWSSessionDecision(route.wsDecision) {
		if reason := s.openAIWSHTTPBypassReason(ctx, c, account, payload.body, payload.canonicalTransportBody); reason != "" {
			s.markOpenAIWSHTTPRecovery(c, account, payload.body, reason)
			fallback = cacheHTTPFallback(reason)
			route.wsDecision = openaiws.OpenAIWSHTTPDecision(reason)
		}
	}
	if route.wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 {
		setOpenAIHTTPToolResultRetry(c, account, payload.body)
		result, err, retryHTTP := s.forwardOpenAIResponsesWS(ctx, c, account, &route, protocol, &payload, &token)
		if !retryHTTP {
			return result, err
		}
		fallback = cacheHTTPFallback(c.GetString("openai_ws_transport_reason"))
		var dial *openaiws.OpenAIWSDialError
		if fallback == "other" && errors.As(err, &dial) {
			fallback = "handshake"
		}
	}
	return s.forwardOpenAIResponsesHTTP(ctx, c, account, &route, protocol, &payload, token)
}
