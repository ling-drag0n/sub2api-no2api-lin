package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/logger"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type openAIResponsesRoute struct {
	body                     []byte
	canonicalImageIntentBody []byte
	integrityOriginalBody    []byte
	view                     openAIRequestView
	clientModel              string
	stream                   bool
	promptCacheKey           string
	startTime                time.Time
	distillation             bool
	responsesLite            bool
	compact                  bool
	passthrough              bool
	wsDecision               domain.OpenAIWSProtocolDecision
}

type openAIResponsesProtocol struct {
	codexCLI             bool
	compatMessagesBridge bool
	imageToolPolicy      string
}

func (s *OpenAIGatewayService) prepareOpenAIResponsesRoute(ctx context.Context, c *gin.Context, account *domain.Account, body []byte) (context.Context, openAIResponsesRoute, error) {
	rememberOpenAIResponsesClientInstructions(c, body)
	distillation := !account.IsOpenAISIWC() && s.IsDistillationGroupRequest(c, account)
	if distillation {
		body = stripDistillationCacheFields(body)
	}
	integrityOriginalBody := s.captureOpenAIRequestIntegritySnapshot(ctx, account, body)
	body = s.normalizeOpenAIRequestTimezone(ctx, c, account, body, "http")
	ctx = s.withOpenAIStreamRuntimeSettingsForRequest(ctx, c)
	beginAccountUpstreamResponseModelObservation(c, account)
	beginOpenAITimingObservation(c)
	ClearActualOpenAIUpstreamEndpoint(c)
	if domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(account) || shouldForwardDeepSeekCompatViaChatCompletions(c, account, body) {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	clearGrokResponsesClientToolMapping(c)
	clearOpenAIResponsesNamespaceNames(c)
	startTime := time.Now()
	var err error
	var fullInput, replaySafe bool
	if c != nil && account != nil && account.IsOpenAI() {
		fullInput, replaySafe = openaiws.ClassifyOpenAIWSHTTPBody(body)
		c.Set(openAIOriginalRequestReplaySafeKey, !activeHTTPToolTurn(c).Restored() && replaySafe)
		c.Set(openAIOriginalRequestStreamKey, gjson.GetBytes(body, "stream").Bool())
		c.Set(openAIOriginalRequestStreamPresentKey, gjson.GetBytes(body, "stream").Exists())
	}
	if err := s.openAIAccountRuntimeBlockedFailover(account); err != nil {
		return ctx, openAIResponsesRoute{}, err
	}

	compactPath := gatewayprotocol.InternalIsOpenAIResponsesCompactPath(c)
	clientTransport := GetOpenAIClientTransport(c)
	codexContinuationEnabled := !account.IsOpenAISIWC() && account.IsCodexPrewarmContinuationEnabled()
	if _, configured := account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey]; configured && clientTransport == OpenAIClientTransportHTTP {
		// An explicit HTTP transport selection owns HTTP routing. Legacy
		// accounts without it retain the prewarm bundle's existing behavior.
		codexContinuationEnabled = false
	}
	wsDecision := s.getOpenAIWSProtocolResolver().Resolve(account)
	if !codexContinuationEnabled || account.ResolveOpenAIHTTPWSSessionMode() == domain.OpenAIHTTPWSSessionModeFullSession {
		wsDecision = resolveOpenAIWSDecisionForHTTPAcceleration(
			c,
			account,
			body,
			compactPath,
			clientTransport,
			wsDecision,
			s.openAIHTTPWSSSEAccelerationConfig(),
		)
	}
	// 仅合格的全会话请求共享缓存模板；传输临时降级不改变前缀和身份。
	siwcFullSession := account.IsOpenAISIWC() && isOpenAIHTTPWSSessionDecision(wsDecision)
	if wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 && s.isOpenAIWSFallbackCooling(account.ID) {
		wsDecision = openaiws.OpenAIWSHTTPDecision("ws_fallback_cooling")
	}
	var siwcConversation, cacheSession string
	previous := openAIRequestBodyFieldView(c, body, "previous_response_id")
	siwcHTTP := account.IsOpenAISIWC() && !compactPath && clientTransport != OpenAIClientTransportWS
	if siwcHTTP && previous.Str == "" {
		siwcConversation, cacheSession = siwcResponsesAffinity(c, body, siwcFullSession)
	}
	if isOpenAIHTTPWSClientBridgeDecision(wsDecision) {
		wsDecision = s.routeHTTPWSSession(ctx, c, account, body, fullInput, startTime, wsDecision, siwcConversation)
	}
	if clientTransport == OpenAIClientTransportHTTP && previous.String() != "" && !isOpenAIHTTPWSSessionDecision(wsDecision) {
		_, locallyIssued := s.getOpenAIWSStateStore().GetResponseConn(previous.String())
		_, explicitHTTPMode := account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey]
		if account.ResolveOpenAIHTTPWSSessionMode() == domain.OpenAIHTTPWSSessionModeFullSession || (explicitHTTPMode && locallyIssued) {
			return ctx, openAIResponsesRoute{}, s.writeOpenAIHTTPWSSessionUnavailable(c, account)
		}
	}

	// SIWC has a different request contract. Prepare it before any Codex-only
	// bootstrap, restriction, metadata, namespace or fingerprint rewrite.
	if account.IsOpenAISIWC() {
		continuation := !compactPath && wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 &&
			openAIResponseIDPattern.MatchString(previous.Str)
		transport := siwcTransportHTTP
		if compactPath {
			transport = siwcTransportCompact
		} else if wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 {
			transport = siwcTransportWebSocket
		}
		options := siwcRequestOptionsForAccount(account)
		options.prefixGeneratedTools = siwcFullSession
		plan, planErr := prepareSIWCRequestPlanWithOptions(body, transport, continuation, nil, options)
		if planErr != nil {
			writeSIWCPlanError(c, planErr)
			return ctx, openAIResponsesRoute{}, planErr
		}
		stageSIWCRequestPlan(c, account, plan, cacheSession)
		body = plan.body
	} else {
		if normalizedBody, _, changed := NormalizeCodexCallOutputBootstrapForRequest(c, body); changed {
			body = normalizedBody
		}
		body, _, err = sanitizeOpenAIResponsesToolSchemasForPlatform(body, account.Platform)
		if err != nil {
			return ctx, openAIResponsesRoute{}, err
		}
	}
	// 固定渠道映射后的请求级 canonical body；账号 normalize/strip 不得改写跨 failover hint。
	canonicalImageIntentBody := body

	if !account.IsOpenAISIWC() {
		restrictionResult := s.detectCodexClientRestriction(c, account, body)
		apiKeyID := gatewayprotocol.GetAPIKeyIDFromContext(c)
		logCodexCLIOnlyDetection(ctx, c, account, apiKeyID, restrictionResult, body)
		if restrictionResult.Enabled && !restrictionResult.Matched {
			ops.MarkOpsClientBusinessLimited(c, domain.OpsClientBusinessLimitedReasonLocalPolicyDenied)
			c.JSON(http.StatusForbidden, gin.H{
				"error": gin.H{
					"type":    "forbidden_error",
					"message": CodexClientRestrictionMessage(restrictionResult),
				},
			})
			return ctx, openAIResponsesRoute{}, errors.New("codex_cli_only restriction: only codex official clients are allowed")
		}

		normalizedBody, normalized, err := normalizeOpenAICodexCompactReasoningEffortForAccount(c, account, body)
		if err != nil {
			return ctx, openAIResponsesRoute{}, err
		}
		if normalized {
			body = normalizedBody
		}
	}
	responsesLite := account.IsOpenAI() && !account.IsOpenAISIWC() && isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader))
	if responsesLite {
		body, err = normalizeOpenAIForwardLiteRequest(c, account, body)
		if err != nil {
			return ctx, openAIResponsesRoute{}, err
		}
	}
	// The explicit continuation bundle owns the upstream transport. Keep the
	// stored passthrough setting intact so disabling the bundle restores it.
	passthroughEnabled := account.IsOpenAIPassthroughEnabled() && !codexContinuationEnabled
	if !account.IsOpenAISIWC() && shouldFlattenOpenAIResponsesNamespaces(account, wsDecision.Transport, passthroughEnabled, compactPath) {
		body, err = flattenOpenAIResponsesNamespaces(c, body)
		if err != nil {
			ops.InternalSetOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": err.Error(), "param": "tools",
			}})
			return ctx, openAIResponsesRoute{}, err
		}
	}
	if !account.IsOpenAISIWC() && shouldStripOpenAIResponsesInputNamespaces(account, wsDecision.Transport, passthroughEnabled) {
		keepToolCallNamespaces := shouldKeepOpenAIResponsesToolCallNamespaces(account, wsDecision.Transport, passthroughEnabled, compactPath, c, body)
		keepExternalMessageNamespaces := shouldKeepOpenAIResponsesExternalMessageNamespaces(
			account, wsDecision.Transport, passthroughEnabled, compactPath,
		)
		body, err = stripOpenAIResponsesInputNamespacesWithOptions(body, openAIResponsesInputNamespaceStripOptions{
			keepToolCallNamespaces:        keepToolCallNamespaces,
			keepExternalMessageNamespaces: keepExternalMessageNamespaces,
		})
		if err != nil {
			ops.InternalSetOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": err.Error(), "param": "input",
			}})
			return ctx, openAIResponsesRoute{}, err
		}
	}
	// Standard OAuth requests are sanitized during their existing decoded input
	// pass below. API-key and passthrough requests need the raw adapter here.
	if account.IsOpenAI() && !account.IsOpenAISIWC() && (!account.IsOpenAIOAuth() || passthroughEnabled) {
		body, _, err = sanitizeOpenAIResponsesInputIDs(body, account.IsOpenAIOAuth())
		if err != nil {
			return ctx, openAIResponsesRoute{}, err
		}
	}

	rememberOpenCodeAccountSession(c, account, body)
	requestView := NewOpenAIRequestView(body)
	reqModel, reqStream, promptCacheKey := requestView.Model, requestView.Stream, requestView.PromptCacheKey
	// Claude Code-compatible clients can carry a stable metadata session while
	// omitting the Responses prompt_cache_key. For OAuth accounts, materialize
	// one namespaced key before the identity/turn-state snapshot is staged. This
	// keeps account selection, Codex session headers, and upstream cache routing
	// on the same conversation signal without forcing keys on arbitrary API-key
	// gateways.
	cacheKeyModel := account.GetMappedModel(reqModel)
	if cacheKeyModel == "" {
		cacheKeyModel = reqModel
	}
	if !requestView.hasPromptCacheKey && account.IsOpenAIOAuth() && !account.IsOpenAISIWC() && !compactPath && ShouldAutoInjectPromptCacheKeyForCompat(cacheKeyModel) {
		if derivedKey := deriveClaudeCodeOpenAIPromptCacheKey(body); derivedKey != "" {
			if updatedBody, setErr := sjson.SetBytes(body, "prompt_cache_key", derivedKey); setErr == nil {
				body = updatedBody
				requestView = NewOpenAIRequestView(updatedBody)
				promptCacheKey = derivedKey
			}
		}
	}
	if !account.IsOpenAISIWC() {
		stageOpenAICompatTurnStateKey(c, account, body)
	}

	return ctx, openAIResponsesRoute{
		body:                     body,
		canonicalImageIntentBody: canonicalImageIntentBody,
		integrityOriginalBody:    integrityOriginalBody,
		view:                     requestView,
		clientModel:              reqModel,
		stream:                   reqStream,
		promptCacheKey:           promptCacheKey,
		startTime:                startTime,
		distillation:             distillation,
		responsesLite:            responsesLite,
		compact:                  compactPath,
		passthrough:              passthroughEnabled,
		wsDecision:               wsDecision,
	}, nil
}

func (s *OpenAIGatewayService) forwardOpenAIResponsesAlternative(ctx context.Context, c *gin.Context, account *domain.Account, route *openAIResponsesRoute) (*domain.OpenAIForwardResult, error, bool) {
	body, originalModel, reqStream, startTime := route.body, route.clientModel, route.stream, route.startTime
	compactPath := route.compact
	// The account switch selects Excel/Basispoints for ordinary Responses
	// requests. Unsupported hosted tools fail explicitly in the bridge rather
	// than silently switching this account back to the native endpoint.
	if !compactPath && account.IsExcelBPSEnabled() {
		return handledOpenAIResponsesAlternative(s.forwardExcelBPS(ctx, c, account, body, startTime))
	}
	if !compactPath {
		if imageModel, forced := account.ForcedOpenAIResponsesImageModel(originalModel); forced {
			if account.IsOpenAISIWC() {
				writeSIWCError(c, http.StatusBadRequest, "unsupported_endpoint", "SIWC accounts cannot use the Images API fallback.", "model")
				return nil, errors.New("SIWC Images API fallback is unsupported"), true
			}
			logger.LegacyPrintf(
				"service.openai_gateway",
				"[OpenAI] Forced image-only Responses request onto Images API account_id=%d request_model=%s upstream_model=%s",
				account.ID,
				originalModel,
				imageModel,
			)
			return handledOpenAIResponsesAlternative(s.ForwardOpenAIResponsesViaImagesAPI(ctx, c, account, body, originalModel, imageModel, startTime))
		}
	}

	if account.Platform == domain.PlatformGrok {
		return handledOpenAIResponsesAlternative(s.forwardGrokResponses(ctx, c, account, body, originalModel, reqStream, startTime))
	}
	if account.RoutesProtocolByModel() {
		mapped := domain.NormalizeOpenAIModelForUpstream(account, domain.ResolveOpenAIForwardModel(account, originalModel, ""))
		if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(mapped) {
			return nil, writeOpenCodeUnsupportedModelError(c, false, mapped), true
		}
		switch OpenCodeGoNativeProtocol(account, mapped) {
		case domain.APIProtocolAnthropic:
			return handledOpenAIResponsesAlternative(s.forwardResponsesViaNativeAnthropic(ctx, c, account, body, ""))
		case domain.APIProtocolResponses:
			// Continue through the native Responses path below.
		default:
			return handledOpenAIResponsesAlternative(s.forwardResponsesViaRawChatCompletions(ctx, c, account, body, startTime))
		}
	}
	if account.IsAnthropicProtocol() {
		return handledOpenAIResponsesAlternative(s.forwardResponsesViaNativeAnthropic(ctx, c, account, body, ""))
	}

	if domain.ShouldForwardOpenAIResponsesViaRawChatCompletions(account) || shouldForwardDeepSeekCompatViaChatCompletions(c, account, body) {
		return handledOpenAIResponsesAlternative(s.forwardResponsesViaRawChatCompletions(ctx, c, account, body, startTime))
	}

	return nil, nil, false
}

func handledOpenAIResponsesAlternative(result *domain.OpenAIForwardResult, err error) (*domain.OpenAIForwardResult, error, bool) {
	return result, err, true
}

func (s *OpenAIGatewayService) configureOpenAIResponsesProtocol(c *gin.Context, account *domain.Account, route *openAIResponsesRoute) (openAIResponsesProtocol, error) {
	body, reqModel, reqStream, wsDecision := route.body, route.clientModel, route.stream, route.wsDecision
	compatMessagesBridge := isOpenAICompatMessagesBridgeBodyForRequest(c, body)
	setOpenAICompatMessagesBridgeContext(c, compatMessagesBridge)

	isCodexCLI := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) || (s.cfg != nil && s.cfg.Gateway.ForceCodexCLI)
	codexImageGenerationExplicitToolPolicy := domain.CodexImageGenerationExplicitToolPolicyAllow
	if isCodexCLI {
		codexImageGenerationExplicitToolPolicy = account.CodexImageGenerationExplicitToolPolicy()
	}
	if c != nil {
		c.Set("openai_ws_transport_decision", string(wsDecision.Transport))
		c.Set("openai_ws_transport_reason", wsDecision.Reason)
	}
	if wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocketV2 {
		openaiws.LogOpenAIWSModeDebug(
			"selected account_id=%d account_type=%s transport=%s reason=%s model=%s stream=%v",
			account.ID,
			account.Type,
			openaiws.NormalizeOpenAIWSLogValue(string(wsDecision.Transport)),
			openaiws.NormalizeOpenAIWSLogValue(wsDecision.Reason),
			reqModel,
			reqStream,
		)
	}
	// 当前仅支持 WSv2；WSv1 命中时直接返回错误，避免出现“配置可开但行为不确定”。
	if wsDecision.Transport == domain.OpenAIUpstreamTransportResponsesWebsocket {
		if c != nil {
			ops.MarkOpsClientBusinessLimited(c, domain.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": "OpenAI WSv1 is temporarily unsupported. Please enable responses_websockets_v2.",
				},
			})
		}
		return openAIResponsesProtocol{}, errors.New("openai ws v1 is temporarily unsupported; use ws v2")
	}

	return openAIResponsesProtocol{codexCLI: isCodexCLI, compatMessagesBridge: compatMessagesBridge, imageToolPolicy: codexImageGenerationExplicitToolPolicy}, nil
}

func (s *OpenAIGatewayService) forwardOpenAIResponsesPassthrough(ctx context.Context, c *gin.Context, account *domain.Account, route *openAIResponsesRoute, protocol openAIResponsesProtocol) (*domain.OpenAIForwardResult, error) {
	body, reqModel := route.body, route.clientModel
	isCodexCLI, codexImageGenerationExplicitToolPolicy := protocol.codexCLI, protocol.imageToolPolicy
	attemptImageIntentInvalidated := false
	if isCodexCLI && codexImageGenerationExplicitToolPolicy == domain.CodexImageGenerationExplicitToolPolicyStrip {
		strippedBody, changed, stripErr := stripOpenAIImageGenerationToolsFromRawPayload(body)
		if stripErr != nil {
			return nil, stripErr
		}
		if changed {
			body = strippedBody
			attemptImageIntentInvalidated = true
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Stripped /responses image_generation tool for Codex client by account policy")
		}
	}
	s.observeOpenAIRequestIntegrity(ctx, c, account, route.integrityOriginalBody, body, "http_passthrough")
	// 透传分支只需要轻量提取字段，避免热路径全量 Unmarshal。
	mappedModel := account.GetMappedModel(reqModel)
	reasoningEffort := extractOpenAIReasoningEffortFromBody(body, mappedModel)
	// 国产模型默认 effort 补充：也要用 mappedModel 判定是否是 passback-required 上游。
	reasoningEffort = gatewayprotocol.ApplyThinkingEnabledFallback(reasoningEffort, body, mappedModel)
	return s.forwardOpenAIPassthrough(
		ctx,
		c,
		account,
		body,
		route.canonicalImageIntentBody,
		reqModel,
		attemptImageIntentInvalidated,
		reasoningEffort,
		route.stream,
		route.startTime,
	)
}
