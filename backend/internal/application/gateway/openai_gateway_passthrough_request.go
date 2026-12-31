package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/accounttransport"
	clientidentity "github.com/DR-lin-eng/sub2api-no2api/internal/application/clientidentity"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (s *OpenAIGatewayService) buildUpstreamRequestOpenAIPassthrough(
	ctx context.Context,
	c *gin.Context,
	account *domain.Account,
	body []byte,
	token string,
) (*http.Request, error) {
	return s.buildUpstreamRequestOpenAIPassthroughWithFingerprint(ctx, c, account, body, token, nil)
}

func openAIPassthroughTurnStateKey(c *gin.Context, account *domain.Account, body []byte) string {
	key, _, _ := openAIPassthroughSession(c, account, body, false)
	return key
}

// 会话 ID 可以作为本地状态索引，但不能再作为 prompt_cache_key 派生一遍。
func openAIPassthroughSession(c *gin.Context, account *domain.Account, body []byte, project bool) (key string, ids *codexOutboundSessionIDs, rewrite bool) {
	key = strings.TrimSpace(openAIRequestBodyFieldView(c, body, "prompt_cache_key").Str)
	if (!project && key != "") || account == nil || !account.IsOpenAIOAuth() || account.IsOpenAISIWC() {
		return key, nil, false
	}
	// WS 入口已隔离当前帧。桥接和状态索引复用同一投影，不再把出站 ID 当成客户端 ID。
	if GetOpenAIClientTransport(c) == OpenAIClientTransportWS {
		if projection := resolvedCodexMetadataProjection(c, account, body); projection != nil {
			ids = projection.sessionIDs
		}
	}
	if ids == nil {
		ids = resolveCodexOutboundSessionIDs(c, account, body, key)
		rewrite = project
	}
	return gatewayprotocol.FirstNonEmptyString(key, ids.sessionID), ids, rewrite
}

func (s *OpenAIGatewayService) buildUpstreamRequestOpenAIPassthroughWithFingerprint(
	ctx context.Context,
	c *gin.Context,
	account *domain.Account,
	body []byte,
	token string,
	fingerprintIDs *codexFingerprintIDs,
) (*http.Request, error) {
	// Failover reuses the request context; replace any prior account's plan
	// before headers are assembled so identities cannot cross account attempts.
	if account.IsOpenAISIWC() {
		stageCodexFingerprintIDs(c, nil)
	} else {
		stageCodexFingerprintIDs(c, fingerprintIDs)
	}
	targetURL := appsettings.OpenaiPlatformAPIURL
	var workspaceRouting *openAIWorkspaceRouting
	useOfficialCodexEndpoint := false
	switch account.Type {
	case domain.AccountTypeOAuth, domain.AccountTypeSetupToken:
		if account.Type == domain.AccountTypeSetupToken && !account.IsOpenAI() {
			return nil, fmt.Errorf("unsupported setup-token inference platform")
		}
		var err error
		targetURL, useOfficialCodexEndpoint, err = s.openAIOAuthCodexTargetURLWithContext(ctx, account)
		if err != nil {
			return nil, err
		}
	case domain.AccountTypeAPIKey:
		baseURL := account.GetOpenAIBaseURL()
		if baseURL != "" {
			validatedURL, err := s.ValidateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, err
			}
			targetURL = BuildOpenAIResponsesURL(validatedURL)
		}
	}
	targetURL = AppendOpenAIResponsesRequestPathSuffix(targetURL, gatewayprotocol.OpenAIResponsesRequestPathSuffix(c))
	if account.IsOpenAIOAuth() && !account.IsOpenAISIWC() {
		var routingErr error
		workspaceRouting, routingErr = s.resolveOpenAIWorkspaceRouting(ctx, account, token)
		if routingErr != nil {
			return nil, newOpenAIWorkspaceRoutingFailoverError(routingErr)
		}
		if workspaceRouting != nil {
			var urlErr error
			targetURL, urlErr = applyOpenAIWorkspaceRoutingURL(targetURL, workspaceRouting, true)
			if urlErr != nil {
				return nil, newOpenAIWorkspaceRoutingFailoverError(urlErr)
			}
		}
	}

	projectSession := fingerprintIDs == nil || fingerprintIDs.mode == domain.CodexFingerprintOff
	turnStateKey, codexSessionIDs, rewrite := openAIPassthroughSession(c, account, body, projectSession)
	outboundBody := body
	if rewrite {
		var rewriteErr error
		outboundBody, rewriteErr = rewriteCodexOutboundSessionMetadata(body, account, codexSessionIDs, c)
		if rewriteErr != nil {
			return nil, rewriteErr
		}
	}
	s.observeCodexEncryptedContentPayload(ctx, c, account, gjson.GetBytes(outboundBody, "model").String(), outboundBody, "http_passthrough_request")

	outboundBody, err := stripMappedGPT55LiteBody(account, outboundBody)
	if err != nil {
		return nil, err
	}
	req, err := newOpenAIHTTPUpstreamRequest(ctx, c, http.MethodPost, targetURL, account, outboundBody)
	if err != nil {
		return nil, err
	}
	stream := gjson.GetBytes(outboundBody, "stream").Bool()
	requestCtx := accounttransport.WithHTTPUpstreamProfile(req.Context(), accounttransport.OpenAIHTTPUpstreamProfile(ctx, account, stream))
	requestCtx = withOpenAIWorkspaceRoutingRedirectPolicy(requestCtx, workspaceRouting)
	req = req.WithContext(requestCtx)
	req = req.WithContext(accounttransport.WithHTTPUpstreamTLSProfile(req.Context(), s.resolveTLSProfile(account)))

	// 透传客户端请求头（安全白名单）。
	allowTimeoutHeaders := s.isOpenAIPassthroughTimeoutHeadersAllowed()
	if c != nil && c.Request != nil {
		for key, values := range c.Request.Header {
			lower := strings.ToLower(strings.TrimSpace(key))
			if !isOpenAIPassthroughAllowedRequestHeader(lower, allowTimeoutHeaders) {
				continue
			}
			for _, v := range values {
				req.Header.Add(key, v)
			}
		}
	}
	if account.IsOpenAIOAuth() && !account.IsOpenAISIWC() && s.CodexSimulationRequestEnabled(c) {
		req.Header.Del(CodexProjectIDHeader)
	}
	// A pre-semantic keepalive may commit downstream HTTP headers before this
	// response's turn state is available to the client. Keep the opaque state
	// server-side as a per-account/session binding and restore it on the next
	// OAuth request instead of relying on a late HTTP header mutation.
	if account.IsOpenAIOAuth() && !account.IsOpenAISIWC() && strings.TrimSpace(req.Header.Get(gatewayprotocol.OpenAICodexTurnStateHeader)) == "" {
		savedTurnState := s.getOpenAICompatSessionTurnState(ctx, c, account, turnStateKey)
		if savedTurnState == "" {
			savedTurnState = s.getOpenAIHTTPSharedTurnState(ctx, c, account, body)
		}
		if savedTurnState != "" {
			req.Header.Set(gatewayprotocol.OpenAICodexTurnStateHeader, savedTurnState)
		}
	}
	// Failover can reuse the downstream turn-state with a different account.
	// Strip only values whose provenance is known to be cross-account.
	if !account.IsOpenAISIWC() {
		s.guardOpenAICodexTurnStateEcho(c, account, req.Header)
		stageOpenAICodexTurnStateModel(c, gjson.GetBytes(outboundBody, "model").String())
		s.applyConfiguredCodexTurnStateReplay(c, account, req.Header)
	}

	// 覆盖入站鉴权残留，并注入上游认证
	req.Header.Del("authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("x-goog-api-key")
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// OAuth 透传到 ChatGPT internal API 时补齐必要头。
	if (account.Type == domain.AccountTypeOAuth || account.UsesOpenAICodexProtocol()) && !account.IsOpenAISIWC() {
		// Current Codex OAuth HTTP no longer negotiates the legacy Responses
		// experiment. Passthrough may receive it from an older client, so remove
		// only that token while preserving any independent beta negotiation.
		stripOpenAILegacyResponsesBeta(req.Header)
		if useOfficialCodexEndpoint && isOfficialChatGPTCodexURL(targetURL) {
			req.Host = "chatgpt.com"
		}
		if err := resolveAndSetOpenAIChatGPTAccountHeaders(ctx, s.accountRepo, req.Header, account); err != nil {
			return nil, fmt.Errorf("resolve chatgpt account headers: %w", err)
		}
		apiKeyID := gatewayprotocol.GetAPIKeyIDFromContext(c)
		// 先保存客户端原始值，再做 compact 补充，避免后续统一隔离时读到已处理的值。
		clientSessionID := strings.TrimSpace(req.Header.Get("session_id"))
		clientConversationID := strings.TrimSpace(req.Header.Get("conversation_id"))
		if gatewayprotocol.InternalIsOpenAIResponsesCompactPath(c) {
			req.Header.Set("accept", "application/json")
			if req.Header.Get("version") == "" {
				req.Header.Set("version", clientidentity.CodexCanonicalClientVersion())
			}
			if clientSessionID == "" {
				clientSessionID = resolveOpenAICompactSessionID(c)
			}
		} else if req.Header.Get("accept") == "" {
			req.Header.Set("accept", "text/event-stream")
		}
		if req.Header.Get("originator") == "" {
			req.Header.Set("originator", clientidentity.ResolveCodexOutboundIdentity("").Originator)
		}
		// 用隔离后的 session 标识符覆盖客户端透传值，防止跨用户会话碰撞。
		if clientSessionID == "" {
			clientSessionID = turnStateKey
		}
		if clientConversationID == "" {
			clientConversationID = turnStateKey
		}
		if clientSessionID != "" {
			req.Header.Set("session_id", isolateOpenAISessionID(apiKeyID, clientSessionID))
		}
		if clientConversationID != "" {
			req.Header.Set("conversation_id", isolateOpenAISessionID(apiKeyID, clientConversationID))
		}
		applyResolvedCodexOutboundSessionHeaders(c, account, req.Header, fingerprintIDs, codexSessionIDs)
	} else if gatewayprotocol.InternalIsOpenAIResponsesCompactPath(c) {
		// 透传白名单会放行客户端的 Accept: text/event-stream；compact 上游是
		// unary JSON 协议，API-key 账号同样强制 Accept，避免上游按 SSE 返回
		// （#3777 期望行为 4）。
		req.Header.Set("accept", "application/json")
	}

	// SIWC owns its public API identity; Codex UA and fingerprint plans do not apply.
	if !account.IsOpenAISIWC() {
		customUA := account.GetOpenAIUserAgent()
		if customUA != "" {
			req.Header.Set("user-agent", customUA)
		}
		if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
			req.Header.Set("user-agent", clientidentity.CodexCanonicalUserAgent())
		}
	}
	if account.Type == domain.AccountTypeOAuth && !account.IsOpenAISIWC() {
		if !gatewayprotocol.InternalIsOpenAIResponsesCompactPath(c) || (fingerprintIDs != nil && fingerprintIDs.fullSimulation) {
			applyStagedCodexFingerprintHeaders(c, account, req.Header)
		}
		clientidentity.EnforceCodexIdentityHeadersWithUA(req.Header, s.codexIdentityOverrideUA(account))
	}

	if req.Header.Get("content-type") == "" {
		req.Header.Set("content-type", "application/json")
	}

	// 账号级请求头覆写（仅 openai api_key 账号启用时生效；OAuth 路径 no-op）
	account.ApplyHeaderOverridesWithContext(ctx, req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, body)
	if !account.IsOpenAISIWC() {
		applyOpenAICodexBetaFeatures(c, account, req.Header)
		applyOpenAICodexRoutingHintFromBody(ctx, account, "http_passthrough", req.Header, outboundBody, "not_applicable")
		applyCodexSimulationProfileHeaders(req.Header, fingerprintIDs)
	}
	applyOpenAICodexSemanticRequestHeaders(req.Header, c, account, outboundBody)
	applyOpenAIWorkspaceRoutingHeader(req.Header, workspaceRouting)
	normalizeOpenAICodexHTTPProtocolHeaders(req, c, account)
	stripMappedGPT55LiteHeader(req, account, outboundBody)
	s.applyOpenAILocationHeader(req.Context(), req.Header, account)
	req = req.WithContext(withOpenAIProofIdentity(req.Context(), newOpenAIProofIdentityFromHeaders(account, fingerprintIDs, req.Header)))

	return req, nil
}
