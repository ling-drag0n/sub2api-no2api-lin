package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func (s *OpenAIGatewayService) openAIWSHTTPBridgeKeepaliveInterval(imageIntent bool) time.Duration {
	if s == nil || s.cfg == nil {
		return 0
	}
	seconds := s.cfg.Gateway.StreamKeepaliveInterval
	if imageIntent && s.cfg.Gateway.ImageStreamKeepaliveInterval > 0 {
		seconds = s.cfg.Gateway.ImageStreamKeepaliveInterval
	}
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func (u *openAIWSIngressSession) relayHTTP(firstPayload openAIWSClientPayload, clientFrame []byte) error {
	bridgeThreshold, bridgeThresholdSource := u.service.openAIWSHTTPBridgeThreshold(u.account)
	openaiws.LogOpenAIWSModeInfo(
		"ingress_ws_http_bridge_start account_id=%d account_type=%s payload_bytes=%d threshold_bytes=%d threshold_source=%s has_session_hash=%v store_disabled=%v",
		u.account.ID,
		u.account.Type,
		firstPayload.payloadBytes,
		bridgeThreshold,
		bridgeThresholdSource,
		u.sessionHash != "",
		u.storeDisabled,
	)
	currentBridgePayload := firstPayload
	// Keep the first turn as the stable conversation seed. The mapped model
	// is resolved again for each turn below so an in-connection model switch
	// cannot reuse another model's upstream cache identity.
	var grokCacheSeedPayload []byte
	var cachedModel, cachedIdentity string
	var seedReady bool
	if u.account.Platform == domain.PlatformGrok {
		grokCacheSeedPayload = firstPayload.payloadRaw
	}
	var historyBudget openAIWSBridgeHistoryBudget
	defer historyBudget.reset()
	historyUnavailable := false
	failoverHistoryUnavailable := false
	var bridgeReplayInput []json.RawMessage
	bridgeReplayInputExists := false
	bridgeLastResponseID := ""
	lastResponseStored := false
	var replayBase string // 本地增量之前已由原账号存储的父响应。
	var owner string
	if u.account.IsOpenAIApiKey() {
		owner = httpWSResponseOwner(gatewayprotocol.GetAPIKeyFromContext(u.c), u.account)
	}
	var bridgeAccountFailoverInput []json.RawMessage
	bridgeAccountFailoverInputExists := false
	var bridgeTools json.RawMessage
	canDispatch := u.account.IsOpenAIApiKey() && u.hooks != nil && u.hooks.DispatchBridgeTurn != nil
	checkIdentity := usesOpenAIWSBridgeHistory(u.account)
	frameIdentity := func(raw []byte) openAIWSBridgeIdentity {
		var id openAIWSBridgeIdentity
		if checkIdentity {
			id = openAIWSBridgeFrameIdentity(u.c, raw)
		}
		id.window = openaiws.OpenAIWSPayloadCodexWindowID(raw)
		return id
	}
	previous, _ := u.c.Get(openAIWSBridgeIdentityKey)
	identity, resumed := previous.(openAIWSBridgeIdentity)
	if !resumed {
		identity = frameIdentity(clientFrame)
		if identity.window == "" {
			identity.window = gatewayprotocol.FirstNonEmptyString(u.activeWindowID, gjson.Get(u.activeTurnMetadata, "window_id").Str)
		}
	}
	var warmup openAIWSHTTPWarmup
	for turn := 1; ; turn++ {
		if turn > 1 {
			next, err := u.readClientMessage()
			if err != nil {
				if openaiws.IsOpenAIWSClientDisconnectError(err) {
					closeStatus, closeReason := openaiws.SummarizeOpenAIWSReadCloseError(err)
					openaiws.LogOpenAIWSModeInfo(
						"ingress_ws_http_bridge_client_closed account_id=%d close_status=%s close_reason=%s",
						u.account.ID,
						closeStatus,
						openaiws.TruncateOpenAIWSLogValue(closeReason, openaiws.OpenAIWSHeaderValueMaxLen),
					)
					return nil
				}
				return fmt.Errorf("read client websocket request: %w", err)
			}
			frame, reset, err := identity.advance(frameIdentity(next), next)
			if err != nil {
				return err
			}
			if reset {
				warmup = openAIWSHTTPWarmup{}
				// 桥接串行处理各轮。换窗后不能用旧的 lastID 推断搜索结果归属。
				u.siwcSearch = siwcWSSearchState{}
				bridgeReplayInput, bridgeAccountFailoverInput, bridgeTools = nil, nil, nil
				bridgeReplayInputExists, bridgeAccountFailoverInputExists = false, false
				historyUnavailable, failoverHistoryUnavailable = false, false
				bridgeLastResponseID, lastResponseStored, replayBase = "", false, ""
				historyBudget.reset()
				u.turnState, u.activeTurnMetadata, u.activeWindowID = "", "", ""
				u.c.Request.Header.Del(openaiws.OpenAIWSTurnStateHeader)
			}
			clientFrame, err = warmup.nextFrame(frame, openaiws.ResolveOpenAIWSClientReadLimitBytes(u.service.cfg))
			if err != nil {
				return err
			}
			// 尚未获取本轮槽位。后续预热帧留在原连接校验，避免重调度后被当成首次预热。
			if canDispatch && gjson.GetBytes(clientFrame, "generate").Type != gjson.False {
				frame, err := portableBridgeFrame(clientFrame, u.originalModel, bridgeLastResponseID, bridgeAccountFailoverInput,
					bridgeTools, lastResponseStored || historyUnavailable || failoverHistoryUnavailable)
				if err != nil {
					return err
				}
				if frame != nil {
					u.c.Request.Header.Del(openaiws.OpenAIWSTurnStateHeader)
					u.c.Set(openAIWSBridgeIdentityKey, identity)
					CaptureOpenAIWSCacheInput(u.c, next, u.activeTurnMetadata)
					u.hooks.DispatchBridgeTurn(frame, turn-1)
					return nil
				}
			}
			currentBridgePayload, err = u.parseClientFrame(turn, clientFrame, next)
			if err != nil {
				return err
			}
			if u.hooks != nil && u.hooks.BeforeRequest != nil {
				if err := u.hooks.BeforeRequest(turn, currentBridgePayload.payloadRaw, currentBridgePayload.originalModel); err != nil {
					return err
				}
			}
		}
		if u.hooks != nil && u.hooks.BeforeTurn != nil {
			if err := u.hooks.BeforeTurn(turn); err != nil {
				return err
			}
		}
		if u.account.IsOpenAIApiKey() {
			if handled, err := warmup.accept(clientFrame, currentBridgePayload.originalModel, turn, u.writeClientMessage); handled {
				// 本地预热只释放本轮资源，不计费、不写回放历史或上游归属。
				if u.hooks != nil && u.hooks.AfterTurn != nil {
					u.hooks.AfterTurn(turn, nil, err)
				}
				if err != nil {
					return err
				}
				continue
			}
		}
		if u.turnState != "" && u.c != nil && u.c.Request != nil {
			u.c.Request.Header.Set(openaiws.OpenAIWSTurnStateHeader, u.turnState)
		}
		if u.account.IsOpenAIOAuth() && !u.account.IsOpenAISIWC() {
			if err := currentBridgePayload.normalizeStringInput(u.account); err != nil {
				return err
			}
		}
		bridgePayloadRaw := currentBridgePayload.payloadRaw
		bridgePayloadBytes := currentBridgePayload.payloadBytes
		// 存储型 API Key 续接只发本轮增量。重连核对用户、分组与账号；
		// 同一连接只接受上一轮成功交付的 ID，不重复拼接已存储的历史。
		parent := currentBridgePayload.previousResponseID
		storedParent := ""
		storeResponse := owner != "" && gjson.GetBytes(bridgePayloadRaw, "store").Type == gjson.True
		if parent != "" && !u.account.IsGrok() {
			switch {
			case turn == 1 && storeResponse && u.stateStore != nil:
				saved, ok, err := u.stateStore.GetHTTPResponseOwner(u.ctx, u.groupID, parent)
				if err == nil && ok && saved == owner {
					storedParent = parent
				}
			case parent == bridgeLastResponseID && lastResponseStored:
				storedParent = parent
			}
			if storedParent == "" && (parent != bridgeLastResponseID || !bridgeReplayInputExists || len(bridgeReplayInput) == 0) {
				return openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "previous_response_id cannot be resolved on this connection; resend full input without previous_response_id", nil)
			}
		}
		toolOutputCoverage := gatewayprotocol.AnalyzeToolCallOutputContextCoverageBytes(currentBridgePayload.payloadRaw)
		needsBridgeReplay := storedParent == "" && (parent != "" ||
			(toolOutputCoverage.HasFunctionCallOutput && !toolOutputCoverage.ContextCoversAllCallIDs))
		if !needsBridgeReplay {
			bridgeReplayInput, bridgeAccountFailoverInput = nil, nil
			bridgeReplayInputExists, bridgeAccountFailoverInputExists = false, false
			// store 只决定本轮是否存储。未存储的后续轮可在原账号回放尾部，
			// 但尾部缺少上游已存的前缀，不能用于换号。
			replayBase = storedParent
			historyUnavailable = storedParent != "" && storeResponse
			failoverHistoryUnavailable = storedParent != ""
			historyBudget.reset()
		}
		if !historyUnavailable && !historyBudget.reserveInput(bridgePayloadRaw) {
			historyUnavailable = true
		}
		if needsBridgeReplay && historyUnavailable {
			return openAIWSBridgeHistoryCloseError()
		}
		var turnReplayInput, turnAccountFailoverInput []json.RawMessage
		var turnReplayInputExists, turnAccountFailoverInputExists bool
		if !historyUnavailable {
			items, exists, inputErr := openaiws.OpenAIWSExtractNormalizedInputSequence(bridgePayloadRaw)
			if inputErr != nil {
				return fmt.Errorf("build websocket http bridge replay input: %w", inputErr)
			}
			turnReplayInput, turnReplayInputExists = openaiws.MergeOpenAIWSReplayInput(
				bridgeReplayInput, bridgeReplayInputExists, items, exists, needsBridgeReplay,
			)
			if !failoverHistoryUnavailable {
				if u.account.IsOpenAI() && needsBridgeReplay {
					turnAccountFailoverInput = openaiws.MergeOpenAIWSFailoverInput(bridgeAccountFailoverInput, items)
					turnAccountFailoverInputExists = bridgeAccountFailoverInputExists || exists
				} else {
					turnAccountFailoverInput, turnAccountFailoverInputExists = openaiws.MergeOpenAIWSReplayInput(
						bridgeAccountFailoverInput, bridgeAccountFailoverInputExists, items, exists, needsBridgeReplay,
					)
				}
			}
		}
		if needsBridgeReplay && turnReplayInputExists {
			updatedPayload, setInputErr := openaiws.SetOpenAIWSPayloadInputSequence(
				currentBridgePayload.payloadRaw,
				turnReplayInput,
				true,
			)
			if setInputErr != nil {
				return fmt.Errorf("set websocket http bridge replay input: %w", setInputErr)
			}
			bridgePayloadRaw = updatedPayload
			bridgePayloadBytes = len(updatedPayload)
			openaiws.LogOpenAIWSModeInfo(
				"ingress_ws_http_bridge_replay_input account_id=%d turn=%d input_items=%d previous_response_id_present=%v has_tool_output=%v",
				u.account.ID,
				turn,
				len(turnReplayInput),
				currentBridgePayload.previousResponseID != "",
				openaiws.OpenAIWSRawPayloadHasToolCallOutput(currentBridgePayload.payloadRaw),
			)
		}
		grokCacheIdentity := ""
		if u.account.Platform == domain.PlatformGrok {
			model := openaiws.ResolveGrokWSUpstreamModel(u.account, currentBridgePayload.payloadRaw, currentBridgePayload.originalModel)
			if !seedReady || model != cachedModel {
				var err error
				cachedIdentity, err = openaiws.ResolveGrokWSCacheIdentity(
					u.c,
					u.account,
					grokCacheSeedPayload,
					currentBridgePayload.payloadRaw,
					currentBridgePayload.originalModel,
				)
				if err != nil {
					return fmt.Errorf("resolve Grok websocket cache identity: %w", err)
				}
				cachedModel, seedReady = model, true
			}
			grokCacheIdentity = cachedIdentity
		}
		stopBridgeKeepalive := openaiws.StartOpenAIWSIngressClientPing(
			u.ctx,
			u.clientConn,
			u.service.openAIWSHTTPBridgeKeepaliveInterval(currentBridgePayload.imageBillingModel != ""),
		)
		// persistent 在原账号也须保留完整时钟与推理项，不能因禁止换号而停收。
		persistent := u.account.IsOpenAIApiKey() && usesGPT63PersistentReasoning(bridgePayloadRaw, "")
		replayCollector := &openAIWSToolCallReplayCollector{
			budget: &historyBudget, disabled: historyUnavailable,
			allOnly: persistent, allTruncated: failoverHistoryUnavailable && !persistent,
		}
		turnCtx, observation := beginCacheTurn(u.ctx, currentBridgePayload.cacheClient)
		result, bridgeErr := u.service.proxyOpenAIWSHTTPBridgeTurnWithFingerprint(
			turnCtx,
			u.c,
			u.account,
			u.token,
			bridgePayloadRaw,
			bridgePayloadBytes,
			currentBridgePayload.originalModel,
			currentBridgePayload.imageBillingModel,
			currentBridgePayload.imageSizeTier,
			currentBridgePayload.imageInputSize,
			grokCacheIdentity,
			turn,
			currentBridgePayload.fingerprintIDs,
			replayCollector,
			replayBase,
			u.writeClientMessage,
		)
		observation.finish(result)
		stopBridgeKeepalive()
		if result != nil {
			result.RequestedReasoningEffort = currentBridgePayload.requestedReasoningEffort
			if result.CacheObservation != nil {
				result.CacheObservation.WSFallback = currentWSCacheFrame(u.c).fallback
			}
		}
		if u.hooks != nil && u.hooks.AfterTurn != nil {
			u.hooks.AfterTurn(turn, result, bridgeErr)
		}
		if bridgeErr != nil {
			var failoverErr *domain.UpstreamFailoverError
			if replayBase != "" && errors.As(bridgeErr, &failoverErr) {
				return openaiws.NewOpenAIWSCurrentTurnFailoverError(bridgeErr, nil)
			}
			if turn > 1 && errors.As(bridgeErr, &failoverErr) && failoverErr != nil {
				// 保留客户端的原始工具声明，不能因本轮省略 tools 而丢掉账号绑定。
				tools := gjson.GetBytes(clientFrame, "tools")
				if !tools.Exists() && len(bridgeTools) > 0 {
					tools = gjson.ParseBytes(bridgeTools)
				}
				if !openaiws.ReplayToolsPortable(tools) {
					return openaiws.NewOpenAIWSCurrentTurnFailoverError(bridgeErr, nil)
				}
				retrySource := bridgePayloadRaw
				if tools.Exists() {
					var err error
					retrySource, err = sjson.SetRawBytes(retrySource, "tools", []byte(tools.Raw))
					if err != nil {
						return fmt.Errorf("restore websocket retry tool declarations: %w", err)
					}
				}
				retryPayload, retrySafe, retryPayloadErr := openaiws.BuildOpenAIWSCurrentTurnRetryPayload(
					retrySource,
					turnAccountFailoverInput,
					turnAccountFailoverInputExists,
					currentBridgePayload.originalModel,
				)
				if retryPayloadErr != nil {
					return fmt.Errorf("build websocket current-turn failover payload: %w", retryPayloadErr)
				}
				if !retrySafe || (failoverErr.Reason == domain.OpenAICapacityShedReason && !openaiws.OpenAIWSHTTPReplaySafeBody(retryPayload)) {
					retryPayload = nil
				}
				if failoverErr.Reason == domain.OpenAICapacityShedReason && toolOutputCoverage.HasFunctionCallOutput &&
					(!openAIToolResultRetryAllowed(u.c, u.account) || !openAIToolResultTransientFailure(failoverErr.ResponseBody) ||
						!openAICompleteToolResultRequest(retryPayload)) {
					retryPayload = nil
				}
				if retryPayload != nil && checkIdentity {
					u.c.Set(openAIWSBridgeIdentityKey, identity)
				}
				return openaiws.NewOpenAIWSCurrentTurnFailoverError(bridgeErr, retryPayload)
			}
			return bridgeErr
		}
		if result == nil {
			return errors.New("websocket http bridge turn result is nil")
		}
		if tools := gjson.GetBytes(clientFrame, "tools"); tools.Exists() {
			bridgeTools = append(bridgeTools[:0], tools.Raw...)
		}
		responseID := strings.TrimSpace(result.RequestID)
		if u.account.IsOpenAI() {
			responseID = result.ResponseID
		}
		if result.SucceededForScheduling() && responseID != "" {
			u.service.completeCodexSimulationSuccess(u.ctx, u.c, u.account, responseID, "")
		}
		if replayCollector.toolOverflow || (replayCollector.allOnly && replayCollector.allTruncated) || (u.account.IsOpenAI() && responseID == "") {
			historyUnavailable = true
			bridgeReplayInput, bridgeAccountFailoverInput = nil, nil
			bridgeReplayInputExists, bridgeAccountFailoverInputExists = false, false
			historyBudget.reset()
		} else if !historyUnavailable {
			output := result.WsReplayInput
			if replayCollector.allOnly {
				output = result.WsAccountFailoverReplayInput
			}
			alternateOutput := result.WsAccountFailoverReplayInput
			if u.account.IsOpenAI() && (result.UpstreamTerminalEvent == "response.completed" || result.UpstreamTerminalEvent == "response.done") {
				var compacted bool
				// 原账号按完整输出压缩，换号副本可能已因尺寸上限被舍弃。
				completeOutput := alternateOutput
				if replayCollector.allTruncated {
					completeOutput = output
				}
				turnReplayInput, turnAccountFailoverInput, compacted = historyBudget.compact(turnReplayInput, turnAccountFailoverInput, completeOutput)
				if compacted {
					replayBase = ""
					output, alternateOutput = nil, nil
				}
			}
			bridgeReplayInput = append(turnReplayInput, output...)
			bridgeReplayInputExists = turnReplayInputExists || result.WsReplayInputExists || len(output) > 0
			failoverHistoryUnavailable = failoverHistoryUnavailable || replayCollector.allTruncated
			if failoverHistoryUnavailable {
				bridgeAccountFailoverInput, bridgeAccountFailoverInputExists = nil, false
			} else {
				bridgeAccountFailoverInput = append(turnAccountFailoverInput, alternateOutput...)
				bridgeAccountFailoverInputExists = turnAccountFailoverInputExists || len(result.WsAccountFailoverReplayInput) > 0
			}
		}
		if bridgeTurnState := strings.TrimSpace(result.ResponseHeaders.Get(openaiws.OpenAIWSTurnStateHeader)); bridgeTurnState != "" {
			// Keep this connection's state local, while account affinity remains shared.
			u.turnState = bridgeTurnState
		}
		bridgeLastResponseID = ""
		if result.UpstreamTerminalEvent == "response.completed" || result.UpstreamTerminalEvent == "response.done" {
			bridgeLastResponseID = responseID
		}
		lastResponseStored = storeResponse && bridgeLastResponseID != ""
		if bridgeLastResponseID != "" && u.stateStore != nil {
			ttl := u.service.openAIWSResponseStickyTTL()
			if lastResponseStored {
				openaiws.LogOpenAIWSBindResponseAccountWarn(u.groupID, u.account.ID, responseID, u.stateStore.BindHTTPResponseOwner(u.ctx, u.groupID, responseID, owner, ttl))
			}
			openaiws.LogOpenAIWSBindResponseAccountWarn(u.groupID, u.account.ID, responseID, u.stateStore.BindResponseAccount(u.ctx, u.groupID, responseID, u.account.ID, ttl))
		}
	}
}
