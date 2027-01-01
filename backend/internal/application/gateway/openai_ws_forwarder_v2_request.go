package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/gin-gonic/gin"
)

// openAIWSForwardAttempt owns routing and the outbound payload for one pool lease.
type openAIWSForwardAttempt struct {
	service            *OpenAIGatewayService
	ctx                context.Context
	c                  *gin.Context
	account            *domain.Account
	decision           domain.OpenAIWSProtocolDecision
	stream             bool
	isCodexCLI         bool
	originalModel      string
	mappedModel        string
	startTime          time.Time
	fingerprintIDs     *codexFingerprintIDs
	allowAuthRecovery  bool
	visibleOutputTTFT  bool
	firstOutputTimeout time.Duration
	reasoningEffort    string

	url                string
	host               string
	path               string
	headers            http.Header
	sessionResolution  openaiws.OpenAIWSSessionHeaderResolution
	turnState          string
	stateStore         ports.OpenAIWSStateStore
	groupID            int64
	sessionHash        string
	preferredConnID    string
	forcePreferredConn bool
	forceNewConn       bool
	storeDisabled      bool
	connID             string

	payload                map[string]any
	payloadJSON            []byte
	previousResponseID     string
	previousResponseIDKind string
	promptCacheKey         string
	prewarmContinuation    bool
	httpWSSession          bool
	httpWSParentVerified   bool
	attempt                int
	httpWSSessionScope     string
	httpWSSessionPlan      *HTTPWSSessionTurnPlan
	requestWriteStarted    bool
	debug                  bool
}

func (a *openAIWSForwardAttempt) usesCodexRequestProjection() bool {
	return a != nil && a.account != nil && a.account.IsOpenAIOAuth() && !a.account.IsOpenAISIWC()
}

func (a *openAIWSForwardAttempt) resolvePayloadJSON() []byte {
	if a.payloadJSON == nil {
		a.payloadJSON = openaiws.PayloadAsJSONBytes(a.payload)
	}
	return a.payloadJSON
}

func (a *openAIWSForwardAttempt) resolvePayloadBytes() int { return len(a.resolvePayloadJSON()) }

func (a *openAIWSForwardAttempt) prepare(reqBody map[string]any, token string, attempt int, lastFailureReason string) error {
	wsURL, err := a.service.buildOpenAIResponsesWSURLWithContext(a.ctx, a.account, token)
	if err != nil {
		return openaiws.WrapOpenAIWSFallback("build_ws_url", err)
	}
	wsHost := "-"
	wsPath := "-"
	if parsed, parseErr := url.Parse(wsURL); parseErr == nil && parsed != nil {
		if h := strings.TrimSpace(parsed.Host); h != "" {
			wsHost = openaiws.NormalizeOpenAIWSLogValue(h)
		}
		if p := strings.TrimSpace(parsed.Path); p != "" {
			wsPath = openaiws.NormalizeOpenAIWSLogValue(p)
		}
	}
	openaiws.LogOpenAIWSModeDebug(
		"dial_target account_id=%d account_type=%s ws_host=%s ws_path=%s",
		a.account.ID,
		a.account.Type,
		wsHost,
		wsPath,
	)

	payload := a.service.buildOpenAIWSCreatePayload(reqBody, a.account)
	if a.account.Platform == domain.PlatformOpenAI {
		sanitizeOpenAIResponsesAccessProgramsMap(payload)
	}
	if a.service.IsDistillationGroupRequest(a.c, a.account) {
		var cleaned map[string]any
		if err := json.Unmarshal(stripDistillationCacheFields(openaiws.PayloadAsJSONBytes(payload)), &cleaned); err == nil {
			payload = cleaned
		}
	}
	reasoningEffort := ""
	if effort := extractOpenAIWSReasoningEffort(a.account, reqBody, a.mappedModel, a.originalModel); effort != nil {
		reasoningEffort = strings.TrimSpace(*effort)
	}
	firstOutputTimeout := time.Duration(0)
	if a.account.Platform == domain.PlatformOpenAI {
		firstOutputTimeout = a.service.openAIFirstOutputTimeoutWithContext(a.ctx, reasoningEffort)
	}
	payloadStrategy, removedKeys := "full", []string(nil)
	// A resend after a closed prewarm continuation or an acceleration handshake
	// refresh is the first full request upstream sees. Keep fields such as include.
	if !isOpenAIHTTPWSClientBridgeDecision(a.decision) && !openaiws.OpenAIWSCodexPrewarmContinuationAbandoned(a.ctx) {
		payloadStrategy, removedKeys = openaiws.ApplyOpenAIWSRetryPayloadStrategy(payload, attempt)
	}
	previousResponseID := openaiws.OpenAIWSPayloadString(payload, "previous_response_id")
	previousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
	promptCacheKey := openaiws.OpenAIWSPayloadString(payload, "prompt_cache_key")
	usesCodexProjection := a.usesCodexRequestProjection()
	_, hasTools := payload["tools"]
	debugEnabled := openaiws.IsOpenAIWSModeDebugEnabled()

	a.payload = payload
	streamValue := "-"
	if raw, ok := payload["stream"]; ok {
		streamValue = openaiws.NormalizeOpenAIWSLogValue(strings.TrimSpace(fmt.Sprintf("%v", raw)))
	}
	turnState := ""
	turnMetadata := ""
	if a.c != nil && a.c.Request != nil {
		turnState = strings.TrimSpace(a.c.GetHeader(openaiws.OpenAIWSTurnStateHeader))
		turnMetadata = strings.TrimSpace(a.c.GetHeader(openaiws.OpenAIWSTurnMetadataHeader))
	}
	httpWSSession := isOpenAIHTTPWSSessionDecision(a.decision)
	if usesCodexProjection && !a.fingerprintIDs.ownsSession() {
		turnMetadata = projectOpenAIWSClientMetadata(a.c, a.account, payload, turnMetadata, promptCacheKey)
	} else if !a.account.IsOpenAISIWC() {
		turnMetadata = rewriteCodexTurnMetadataValue(turnMetadata, a.fingerprintIDs)
		openaiws.SetOpenAIWSTurnMetadata(payload, turnMetadata)
	}
	projectLite := isOpenAIHTTPWSClientBridgeDecision(a.decision) && !a.account.IsOpenAISIWC()
	if projectLite {
		projectHTTPWSSessionLite(payload, isOpenAIResponsesLiteHeader(a.c.GetHeader(gatewayprotocol.ResponsesLiteHeader)))
	}
	payloadEventType := openaiws.OpenAIWSPayloadString(payload, "type")
	if payloadEventType == "" {
		payloadEventType = "response.create"
	}
	if a.service.shouldEmitOpenAIWSPayloadSchema(attempt) {
		openaiws.LogOpenAIWSModeInfo(
			"[debug] payload_schema account_id=%d attempt=%d event=%s payload_keys=%s payload_bytes=%d payload_key_sizes=%s input_summary=%s stream=%s payload_strategy=%s removed_keys=%s has_previous_response_id=%v has_prompt_cache_key=%v has_tools=%v",
			a.account.ID,
			attempt,
			payloadEventType,
			openaiws.NormalizeOpenAIWSLogValue(strings.Join(openaiws.SortedKeys(payload), ",")),
			a.resolvePayloadBytes(),
			openaiws.NormalizeOpenAIWSLogValue(openaiws.SummarizeOpenAIWSPayloadKeySizes(payload, openaiws.OpenAIWSPayloadKeySizeTopN)),
			openaiws.NormalizeOpenAIWSLogValue(openaiws.SummarizeOpenAIWSInput(payload["input"])),
			streamValue,
			openaiws.NormalizeOpenAIWSLogValue(payloadStrategy),
			openaiws.NormalizeOpenAIWSLogValue(strings.Join(removedKeys, ",")),
			previousResponseID != "",
			promptCacheKey != "",
			hasTools,
		)
	}

	stateStore := a.service.getOpenAIWSStateStore()
	groupID := openaiws.GetOpenAIGroupIDFromContext(a.c)
	var sessionHash, httpWSSessionScope string
	if httpWSSession {
		route := currentHTTPWSSession(a.c)
		sessionHash, httpWSSessionScope = route.identity, route.scope
		if sessionHash == "" {
			// 匿名完整请求不共享增量，但显式 ID 仍需校验调用方和账号。
			httpWSSessionScope = openAIHTTPWSSessionScope(a.c, a.account, "")
		}
	} else if !a.account.IsOpenAISIWC() || !isOpenAIHTTPWSSSEAccelerationDecision(a.decision) {
		sessionHash, _ = openaiws.OpenAIWSSessionHashesFromID(gatewayprotocol.FirstNonEmptyString(
			explicitOpenAIRequestSessionID(a.c, nil), promptCacheKey))
	}
	if !httpWSSession && turnState == "" && stateStore != nil && sessionHash != "" {
		savedTurnState, ok, stateErr := stateStore.GetSessionTurnState(a.ctx, groupID, sessionHash)
		openaiws.LogOpenAIWSSessionTurnStateWarn("get", groupID, sessionHash, stateErr)
		if stateErr == nil && ok {
			turnState = savedTurnState
		}
	}
	replayModel := openaiws.OpenAIWSPayloadString(payload, "model")
	stageOpenAICodexTurnStateModel(a.c, replayModel)
	turnState = a.service.resolveCodexTurnStateReplay(a.c, a.account, replayModel, turnState)
	preferredConnID := ""
	if stateStore != nil && previousResponseID != "" {
		if connID, ok := stateStore.GetResponseConn(previousResponseID); ok {
			preferredConnID = connID
		}
	}
	forcePreferredConn := codexContinuationRequiresExactConnection(a.c)
	if forcePreferredConn {
		preferredConnID = a.service.codexContinuationPreferredConnection(a.c, stateStore, previousResponseID)
		if preferredConnID == "" {
			return newCodexContinuationTerminalError(
				"Codex incremental continuation requires its original upstream WebSocket connection",
				nil,
			)
		}
	}
	storeDisabled := a.service.isOpenAIWSStoreDisabledInRequest(reqBody, a.account)
	if !forcePreferredConn && stateStore != nil && (storeDisabled || httpWSSession) && previousResponseID == "" && sessionHash != "" {
		connKey := sessionHash
		if httpWSSession {
			connKey = httpWSSessionScope
		}
		if connID, ok := stateStore.GetSessionConn(groupID, connKey); ok {
			preferredConnID = connID
		}
	}
	if httpWSSession && previousResponseID != "" {
		if grant, ok := a.ctx.Value(httpWSParentGrant{}).(httpWSParentGrant); ok {
			if grant.responseID != previousResponseID || grant.owner != httpWSResponseOwner(gatewayprotocol.GetAPIKeyFromContext(a.c), a.account) {
				return openaiws.WrapOpenAIWSFallback("http_ws_continuation_unavailable", errors.New("HTTP WebSocket continuation owner changed"))
			}
			// SIWC 不存储远端历史。归属匹配也必须回到原连接的最新交付点。
			a.httpWSParentVerified = !forcePreferredConn && !a.account.IsOpenAISIWC()
		}
		if preferredConnID == "" && !a.httpWSParentVerified {
			return openaiws.WrapOpenAIWSFallback("http_ws_continuation_unavailable", errors.New("HTTP WebSocket continuation is no longer available; resend the complete input history"))
		}
		forcePreferredConn = preferredConnID != ""
	}
	storeDisabledConnMode := a.service.openAIWSStoreDisabledConnMode()
	forceNewConnByPolicy := openaiws.ShouldForceNewConnOnStoreDisabled(storeDisabledConnMode, lastFailureReason)
	forceNewConn := forceNewConnByPolicy && storeDisabled && previousResponseID == "" && sessionHash != "" && preferredConnID == ""
	if httpWSSession && preferredConnID == "" {
		// A new HTTP session must not borrow a socket whose checkpoint belongs
		// to another session. Once the first turn succeeds, session affinity
		// reuses the bound socket for subsequent turns.
		forceNewConn = true
	}
	if httpWSSession && previousResponseID == "" && (attempt > 1 || currentHTTPWSSession(a.c).recovering) {
		preferredConnID, forceNewConn = "", true
	}
	// All payload mutations above are complete. Share one immutable snapshot
	// throughout header projection instead of encoding the full input per reader.
	// 使用本次实际 WS 出口和已有的 JSON 快照。只有移除了断点才重建独立的
	// 发送副本，确保预热和正式帧都已兼容，且不修改换号/重连共用的嵌套数据。
	headerPayload, err := normalizeCodexPromptCache(a.resolvePayloadJSON(), a.account, wsURL)
	if err != nil {
		return fmt.Errorf("normalize ws prompt cache: %w", err)
	}
	if len(headerPayload) != len(a.payloadJSON) {
		var normalized map[string]any
		if err := decodeOpenAIJSONUseNumber(headerPayload, &normalized); err != nil {
			return fmt.Errorf("decode normalized ws request: %w", err)
		}
		a.payload, a.payloadJSON = normalized, headerPayload
	}
	syncOpenAIResponsesInstructionsEcho(a.c, headerPayload)
	if !a.account.IsOpenAISIWC() {
		stageCodexOutboundSessionBody(a.c, headerPayload)
	}
	wsHeaders, sessionResolution, buildHdrErr := a.service.buildOpenAIWSHeaders(
		a.ctx,
		a.c,
		a.account,
		token,
		a.decision,
		a.isCodexCLI,
		turnState,
		turnMetadata,
		promptCacheKey,
		openaiws.OpenAIWSPayloadString(payload, "model"),
		openaiws.OpenAIWSPayloadString(payload, "service_tier"),
	)
	if buildHdrErr != nil {
		return fmt.Errorf("build ws headers: %w", buildHdrErr)
	}
	if usesCodexProjection && a.service.CodexSimulationRequestEnabled(a.c) {
		wsHeaders.Del(CodexProjectIDHeader)
	}
	if !a.account.IsOpenAISIWC() {
		stageCodexFingerprintIDs(a.c, a.fingerprintIDs)
		applyCodexOutboundSessionHeaders(a.c, a.account, headerPayload, promptCacheKey, wsHeaders, a.fingerprintIDs)
		applyCodexFingerprintWSHeaders(wsHeaders, a.fingerprintIDs)
	}
	if httpWSSession || projectLite {
		wsHeaders.Del(gatewayprotocol.ResponsesLiteHeader)
	}
	applyOpenAIResponsesLiteWebSocketHeader(wsHeaders, headerPayload)
	applyOpenAICodexSemanticRequestHeaders(wsHeaders, a.c, a.account, headerPayload)
	openaiws.LogOpenAIWSModeDebug(
		"acquire_start account_id=%d account_type=%s transport=%s preferred_conn_id=%s has_previous_response_id=%v session_hash=%s has_turn_state=%v turn_state_len=%d has_turn_metadata=%v turn_metadata_len=%d store_disabled=%v store_disabled_conn_mode=%s retry_last_reason=%s force_new_conn=%v header_user_agent=%s header_openai_beta=%s header_originator=%s header_accept_language=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_prompt_cache_key=%v has_chatgpt_account_id=%v has_authorization=%v has_session_id=%v has_conversation_id=%v proxy_enabled=%v",
		a.account.ID,
		a.account.Type,
		openaiws.NormalizeOpenAIWSLogValue(string(a.decision.Transport)),
		openaiws.TruncateOpenAIWSLogValue(preferredConnID, openaiws.OpenAIWSIDValueMaxLen),
		previousResponseID != "",
		openaiws.TruncateOpenAIWSLogValue(sessionHash, 12),
		turnState != "",
		len(turnState),
		turnMetadata != "",
		len(turnMetadata),
		storeDisabled,
		openaiws.NormalizeOpenAIWSLogValue(storeDisabledConnMode),
		openaiws.TruncateOpenAIWSLogValue(lastFailureReason, openaiws.OpenAIWSLogValueMaxLen),
		forceNewConn,
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "user-agent"),
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "openai-beta"),
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "originator"),
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "accept-language"),
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "session_id"),
		openaiws.OpenAIWSHeaderValueForLog(wsHeaders, "conversation_id"),
		openaiws.NormalizeOpenAIWSLogValue(sessionResolution.SessionSource),
		openaiws.NormalizeOpenAIWSLogValue(sessionResolution.ConversationSource),
		promptCacheKey != "",
		openaiws.HasOpenAIWSHeader(wsHeaders, "chatgpt-account-id"),
		openaiws.HasOpenAIWSHeader(wsHeaders, "authorization"),
		openaiws.HasOpenAIWSHeader(wsHeaders, "session_id"),
		openaiws.HasOpenAIWSHeader(wsHeaders, "conversation_id"),
		a.account.ProxyID != nil && a.account.Proxy != nil,
	)

	a.url, a.host, a.path = wsURL, wsHost, wsPath
	a.headers, a.sessionResolution = wsHeaders, sessionResolution
	a.turnState, a.stateStore = turnState, stateStore
	a.groupID, a.sessionHash = groupID, sessionHash
	a.preferredConnID, a.forcePreferredConn, a.forceNewConn = preferredConnID, forcePreferredConn, forceNewConn
	a.storeDisabled = storeDisabled
	a.httpWSSession = httpWSSession
	a.attempt = attempt
	a.httpWSSessionScope = httpWSSessionScope
	a.previousResponseID, a.previousResponseIDKind, a.promptCacheKey = previousResponseID, previousResponseIDKind, promptCacheKey
	a.reasoningEffort, a.firstOutputTimeout = reasoningEffort, firstOutputTimeout
	a.debug = debugEnabled
	return nil
}

func (a *openAIWSForwardAttempt) acquire(acquireCtx context.Context, agentTaskRecoveryTried *bool) (*openaiws.OpenAIWSConnLease, error) {
	service := a.service
	request := openaiws.OpenAIWSAcquireRequest{
		Account:            a.account,
		WSURL:              a.url,
		Headers:            a.headers,
		TLSProfile:         service.resolveTLSProfile(a.account),
		ProofFactory:       service.newOpenAIWSProofFactory(a.account, a.url, a.fingerprintIDs, a.headers),
		HandshakeObserver:  service.observeOpenAIWSHandshake,
		PreferredConnID:    a.preferredConnID,
		ForceNewConn:       a.forceNewConn,
		ForcePreferredConn: a.forcePreferredConn,
		EgressRoute:        a.account.EgressRoute(),
		ProxyURL: func() string {
			if a.account.ProxyID != nil && a.account.Proxy != nil {
				return a.account.Proxy.URL()
			}
			return ""
		}(),
	}
	var edgeKey string
	if a.account.IsOpenAISIWC() && isOpenAIHTTPWSClientBridgeDecision(a.decision) {
		request.SIWCBridgeMode = a.decision.Reason
		if a.sessionHash != "" {
			request.SIWCBridgeScope = a.httpWSSessionScope
		}
	}
	if a.httpWSSession {
		route := currentHTTPWSSession(a.c)
		// SIWC 的握手兼容键已隔离对话，软绑定丢失时沿用连接池的空闲置换。
		if request.SIWCBridgeMode == "" {
			if route.fullInput && a.previousResponseID == "" && !request.ForcePreferredConn {
				request.IndependentSession = route.scope
			} else if request.PreferredConnID != "" {
				request.ForcePreferredConn = true
			}
		}
		edgeKey = route.edgeKey
		if edgeKey != "" {
			request.HeadersFactory = func(_ context.Context, h http.Header) (http.Header, error) {
				if reason, _ := service.httpWSSessions.lookup(edgeKey, time.Now()); reason != "" {
					return nil, errHTTPWSEdgeCooling
				}
				return h, nil
			}
		}
	}
	lease, err := service.getOpenAIWSConnPool().Acquire(acquireCtx, request)
	if a.httpWSParentVerified && errors.Is(err, openaiws.ErrOpenAIWSPreferredConnUnavailable) {
		// 原连接丢失时只尝试全新连接，保留客户端指定的 parent，不借用其他会话。
		request.PreferredConnID, request.ForcePreferredConn, request.ForceNewConn = "", false, true
		lease, err = service.getOpenAIWSConnPool().Acquire(acquireCtx, request)
	}
	if err != nil {
		if errors.Is(err, errHTTPWSEdgeCooling) {
			return nil, openaiws.WrapOpenAIWSFallback("edge_backoff", err)
		}
		if request.ForcePreferredConn && (!a.httpWSSession || errors.Is(err, openaiws.ErrOpenAIWSPreferredConnUnavailable)) {
			if a.ctx != nil && a.ctx.Err() != nil {
				return nil, a.ctx.Err()
			}
			if a.httpWSSession {
				return nil, openaiws.WrapOpenAIWSFallback("http_ws_continuation_unavailable", err)
			}
			return nil, newCodexContinuationTerminalError(
				"Codex incremental continuation could not reacquire its original upstream WebSocket connection",
				err,
			)
		}
		var agentDialErr *openaiws.OpenAIWSDialError
		if service.isAgentIdentityAccount(a.ctx, a.account) && errors.As(err, &agentDialErr) && isAgentIdentityTaskInvalidWSDialError(agentDialErr) && agentTaskRecoveryTried != nil && !*agentTaskRecoveryTried {
			*agentTaskRecoveryTried = true
			if recoveryErr := service.recoverAgentIdentityTask(a.ctx, a.account, a.account.GetCredential("task_id")); recoveryErr != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", recoveryErr)
			}
			return nil, &agentIdentityTaskRecoveredError{}
		}
		var dialErr *openaiws.OpenAIWSDialError
		if request.SIWCBridgeMode != "" && errors.As(err, &dialErr) {
			// 已明确的资格、能力和额度拒绝不是传输故障，不能降级后再发一次。
			if rejection := service.observeSIWCRejection(a.c, a.account, dialErr.StatusCode, dialErr.ResponseBody); rejection != nil {
				return nil, rejection
			}
		}
		service.handleOpenAIWSDialTransientFailure(a.ctx, a.account, a.mappedModel, err)
		dialStatus, dialClass, dialCloseStatus, dialCloseReason, dialRespServer, dialRespVia, dialRespCFRay, dialRespReqID := openaiws.SummarizeOpenAIWSDialError(err)
		openaiws.LogOpenAIWSModeInfo(
			"acquire_fail account_id=%d account_type=%s transport=%s reason=%s dial_status=%d dial_class=%s dial_close_status=%s dial_close_reason=%s dial_resp_server=%s dial_resp_via=%s dial_resp_cf_ray=%s dial_resp_x_request_id=%s cause=%s preferred_conn_id=%s force_new_conn=%v ws_host=%s ws_path=%s proxy_enabled=%v",
			a.account.ID,
			a.account.Type,
			openaiws.NormalizeOpenAIWSLogValue(string(a.decision.Transport)),
			openaiws.NormalizeOpenAIWSLogValue(openaiws.ClassifyOpenAIWSAcquireError(err)),
			dialStatus,
			dialClass,
			dialCloseStatus,
			openaiws.TruncateOpenAIWSLogValue(dialCloseReason, openaiws.OpenAIWSHeaderValueMaxLen),
			dialRespServer,
			dialRespVia,
			dialRespCFRay,
			dialRespReqID,
			openaiws.TruncateOpenAIWSLogValue(err.Error(), openaiws.OpenAIWSLogValueMaxLen),
			openaiws.TruncateOpenAIWSLogValue(a.preferredConnID, openaiws.OpenAIWSIDValueMaxLen),
			a.forceNewConn,
			a.host,
			a.path,
			a.account.ProxyID != nil && a.account.Proxy != nil,
		)
		if a.httpWSSession && errors.As(err, &dialErr) {
			service.httpWSSessions.observeDial(edgeKey, dialErr, time.Now())
			if dialErr.StatusCode == http.StatusForbidden {
				return nil, openaiws.WrapOpenAIWSFallback(httpWSHandshakeReason(dialErr), err)
			}
		}
		if errors.As(err, &dialErr) && dialErr != nil && dialErr.StatusCode == http.StatusTooManyRequests &&
			(!a.httpWSSession || !gatewayprotocol.IsOpenAIUsageLimitReachedError(dialErr.ResponseBody)) {
			service.persistOpenAIWSRateLimitSignal(a.ctx, a.account, dialErr.ResponseHeaders, dialErr.ResponseBody, "rate_limit_exceeded", "rate_limit_error", strings.TrimSpace(err.Error()))
		}
		// HTTP→WS 的握手回退由入口统一判断，旧预热流程不能提前丢掉拨号错误。
		if !isOpenAIHTTPWSClientBridgeDecision(a.decision) && a.account.IsCodexPrewarmContinuationEnabled() && dialErr != nil && openaiws.ShouldFailoverOpenAIWSPreOutputFailure(dialErr.StatusCode, dialErr.ResponseBody) {
			return nil, openaiws.NewOpenAIWSPreOutputFailoverError(
				dialErr.StatusCode,
				dialErr.ResponseHeaders,
				dialErr.ResponseBody,
				dialErr.Error(),
			)
		}
		return nil, openaiws.WrapOpenAIWSFallback(openaiws.ClassifyOpenAIWSAcquireError(err), err)
	}

	if edgeKey != "" && !lease.Reused() {
		service.httpWSSessions.observeDial(edgeKey, nil, time.Now())
	}
	return lease, nil
}

func (a *openAIWSForwardAttempt) observeHandshake(lease *openaiws.OpenAIWSConnLease) {
	a.connID = strings.TrimSpace(lease.ConnID())
	openaiws.LogOpenAIWSModeDebug(
		"connected account_id=%d account_type=%s transport=%s conn_id=%s conn_reused=%v conn_pick_ms=%d queue_wait_ms=%d has_previous_response_id=%v",
		a.account.ID,
		a.account.Type,
		openaiws.NormalizeOpenAIWSLogValue(string(a.decision.Transport)),
		a.connID,
		lease.Reused(),
		lease.ConnPickDuration().Milliseconds(),
		lease.QueueWaitDuration().Milliseconds(),
		a.previousResponseID != "",
	)
	if a.previousResponseID != "" {
		openaiws.LogOpenAIWSModeInfo(
			"continuation_probe account_id=%d account_type=%s conn_id=%s previous_response_id=%s previous_response_id_kind=%s preferred_conn_id=%s conn_reused=%v store_disabled=%v session_hash=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v",
			a.account.ID,
			a.account.Type,
			openaiws.TruncateOpenAIWSLogValue(a.connID, openaiws.OpenAIWSIDValueMaxLen),
			openaiws.TruncateOpenAIWSLogValue(a.previousResponseID, openaiws.OpenAIWSIDValueMaxLen),
			openaiws.NormalizeOpenAIWSLogValue(a.previousResponseIDKind),
			openaiws.TruncateOpenAIWSLogValue(a.preferredConnID, openaiws.OpenAIWSIDValueMaxLen),
			lease.Reused(),
			a.storeDisabled,
			openaiws.TruncateOpenAIWSLogValue(a.sessionHash, 12),
			openaiws.OpenAIWSHeaderValueForLog(a.headers, "session_id"),
			openaiws.OpenAIWSHeaderValueForLog(a.headers, "conversation_id"),
			openaiws.NormalizeOpenAIWSLogValue(a.sessionResolution.SessionSource),
			openaiws.NormalizeOpenAIWSLogValue(a.sessionResolution.ConversationSource),
			a.turnState != "",
			len(a.turnState),
			a.promptCacheKey != "",
		)
	}
	if a.c != nil {
		ops.SetOpsLatencyMs(a.c, domain.OpsOpenAIWSConnPickMsKey, lease.ConnPickDuration().Milliseconds())
		ops.SetOpsLatencyMs(a.c, domain.OpsOpenAIWSQueueWaitMsKey, lease.QueueWaitDuration().Milliseconds())
		a.c.Set(domain.OpsOpenAIWSConnReusedKey, lease.Reused())
		if a.connID != "" {
			a.c.Set(domain.OpsOpenAIWSConnIDKey, a.connID)
		}
	}

	handshakeTurnState := strings.TrimSpace(lease.HandshakeHeader(openaiws.OpenAIWSTurnStateHeader))
	openaiws.LogOpenAIWSModeDebug(
		"handshake account_id=%d conn_id=%s has_turn_state=%v turn_state_len=%d",
		a.account.ID,
		a.connID,
		handshakeTurnState != "",
		len(handshakeTurnState),
	)
	observedTurnState := handshakeTurnState
	if lease.Reused() {
		observedTurnState = ""
	}
	a.service.observeOpenAICodexTurnState(a.ctx, a.c, a.account, a.mappedModel, observedTurnState)
	if handshakeTurnState != "" {
		if !a.httpWSSession && a.stateStore != nil && a.sessionHash != "" {
			stateErr := a.stateStore.BindSessionTurnState(a.ctx, a.groupID, a.sessionHash, handshakeTurnState, a.service.OpenAIWSSessionStickyTTL())
			openaiws.LogOpenAIWSSessionTurnStateWarn("set", a.groupID, a.sessionHash, stateErr)
		}
		if a.c != nil {
			a.c.Header(http.CanonicalHeaderKey(openaiws.OpenAIWSTurnStateHeader), handshakeTurnState)
		}
	}
}

func (a *openAIWSForwardAttempt) sendRequest(lease *openaiws.OpenAIWSConnLease, reqBody map[string]any) error {
	if err := checkOpenAIDispatch(a.ctx); err != nil {
		return err
	}
	if !a.httpWSSession || a.shouldPrewarmHTTPWSSession(lease) {
		if err := a.service.performOpenAIWSGeneratePrewarm(
			a.ctx,
			lease,
			a.decision,
			a.payload,
			a.previousResponseID,
			reqBody,
			a.account,
			a.stateStore,
			a.groupID,
			&openAIWSPrewarmFirstOutputGuard{
				c:               a.c,
				startedAt:       a.startTime,
				timeout:         a.firstOutputTimeout,
				originalModel:   a.originalModel,
				reasoningEffort: a.reasoningEffort,
			},
		); err != nil {
			return err
		}
	}
	// Account-level prewarm continuation mutates the business payload after the
	// warmup response ID is known. Refresh derived log/size fields before write.
	a.prewarmContinuation = a.previousResponseID == ""
	a.previousResponseID = openaiws.OpenAIWSPayloadString(a.payload, "previous_response_id")
	a.prewarmContinuation = a.prewarmContinuation && a.previousResponseID != "" && a.usesCodexRequestProjection() && (a.httpWSSession || a.account.IsCodexPrewarmContinuationEnabled())
	if a.prewarmContinuation {
		a.payloadJSON = nil
		if isOpenAIHTTPWSClientBridgeDecision(a.decision) {
			// 预热成功后业务帧新增了 parent，按实际大小复核一次。
			if err := a.service.checkHTTPWSFrameSize(lease, a.account, a.decision, a.resolvePayloadJSON()); err != nil {
				return err
			}
		}
	}

	if err := checkOpenAIDispatch(a.ctx); err != nil {
		return err
	}
	a.service.scheduleOpenAILenovoAttribution(a.account)
	if a.account.IsOpenAISIWC() {
		WithSIWCCapabilityDispatch(a.c, a.account, a.resolvePayloadJSON(), "ws")
	}
	a.requestWriteStarted = true
	if turn, _ := a.ctx.Value(cacheTurnKey{}).(*openAICacheTurn); turn != nil {
		obs := cacheBodyObservation(a.c, a.resolvePayloadJSON(), turn.client)
		obs.Session = lease.OutboundSessionDigest()
		reused := lease.Reused()
		obs.ConnectionReused = &reused
		if plan := a.httpWSSessionPlan; plan != nil {
			obs.Plan = plan.Reason
			if plan.Delta {
				obs.Mode = "delta"
			}
		}
		if a.prewarmContinuation {
			obs.Mode = "prewarm"
		}
		turn.record(&obs)
	}
	if err := lease.WriteJSONWithContextTimeout(a.ctx, a.payload, a.service.openAIWSWriteTimeout()); err != nil {
		lease.MarkBroken()
		openaiws.LogOpenAIWSModeInfo(
			"write_request_fail account_id=%d conn_id=%s cause=%s payload_bytes=%d",
			a.account.ID,
			a.connID,
			openaiws.TruncateOpenAIWSLogValue(err.Error(), openaiws.OpenAIWSLogValueMaxLen),
			a.resolvePayloadBytes(),
		)
		return openaiws.WrapOpenAIWSFallback("write_request", err)
	}
	if a.httpWSSession {
		a.recordHTTPWSFirstFrame(lease)
	}
	if a.debug {
		openaiws.LogOpenAIWSModeDebug(
			"write_request_sent account_id=%d conn_id=%s stream=%v payload_bytes=%d previous_response_id=%s",
			a.account.ID,
			a.connID,
			a.stream,
			a.resolvePayloadBytes(),
			openaiws.TruncateOpenAIWSLogValue(a.previousResponseID, openaiws.OpenAIWSIDValueMaxLen),
		)
	}

	a.payloadJSON = nil
	a.payload = nil
	return nil
}
