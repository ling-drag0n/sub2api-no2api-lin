package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/upstreamerror"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (r *openAIWSResponseRelay) acceptEvent(message []byte) (terminal bool, err error) {
	original := message
	if normalized, changed := normalizeCompletedImageGenerationStatus(message); changed {
		message = normalized
	}

	eventType, eventResponseID, response := openaiws.ParseOpenAIWSEventEnvelope(message)
	if r.httpWSSession && r.httpWSSessionPlan.CheckpointReusable {
		r.httpWSSessionOutput.Observe(original, eventType)
	}
	isTerminalEvent := openaiws.IsOpenAIWSTerminalEvent(eventType)
	preamble := eventType == "codex.response.metadata" || eventType == "codex.rate_limits"
	onlyPreambleBefore := r.upstreamPreambleOnly
	r.upstreamPreambleOnly = r.upstreamPreambleOnly && preamble
	if preamble && r.httpWSSession {
		// 控制帧中的用量或输出只用于阻止重放，不作为新的结算来源。
		r.upstreamProgress = r.upstreamProgress || openAIResponseFailureReportsUsage(message) || openAIJSONFailureHasSemanticOutput(message)
	}
	control := preamble || eventType == "ping" || eventType == "pong" || openaiws.IsOpenAIWSRateLimitsPreamble(eventType)
	if !control && gatewayprotocol.ObserveOpenAIWSUsage(message, eventType, isTerminalEvent, r.usage, r.imageCounter) {
		r.upstreamProgress = true
	}
	failureEvent := eventType == "error" || eventType == "response.failed" || eventType == ""
	if failureEvent {
		if rejection := parseSIWCRejection(r.c, r.account, http.StatusOK, message); rejection != nil {
			if rejection.sharingLimit() {
				r.service.observeSIWCUsageLimit(r.c, r.account, rejection)
			}
			r.upstreamProgress = r.upstreamProgress || openAIJSONFailureHasSemanticOutput(message)
			if r.responseID == "" {
				r.responseID = eventResponseID
			}
			r.upstreamTerminalEvent = gatewayprotocol.FirstNonEmptyString(eventType, "error")
			return false, rejection
		}
	}
	if failureEvent && r.canReplay() && openAIHTTPToolResultRetry(r.c, r.account, message) {
		r.lease.MarkBroken()
		return false, r.service.toolResultFailover(r.ctx, r.c, r.account, r.lease.HandshakeHeaders(), message, r.mappedModel)
	}
	if eventType == "" {
		if !openAIResponsesCapacityFailure(message) {
			return false, nil
		}
		eventType = "error"
	}
	r.service.observeCodexEncryptedContentPayload(r.ctx, r.c, r.account, r.mappedModel, message, "ws")
	MarkOpenAIVerificationRecommendation(r.c, message, http.StatusOK)
	if eventType == "codex.response.metadata" {
		metadataHeaders := make(http.Header)
		r.responseTurnState = captureOpenAICodexTurnStateMetadata(metadataHeaders, message)
	}
	r.modelObserver.ObserveOpenAI(message, eventType)
	r.timing.Observe(message, eventType)
	r.eventCount++
	if r.firstEventType == "" {
		r.firstEventType = eventType
	}
	r.lastEventType = eventType

	if r.responseID == "" && eventResponseID != "" {
		r.responseID = eventResponseID
	}

	isTokenEvent := openaiws.IsOpenAIWSTokenEvent(eventType)
	startsStreamOutput := isTokenEvent || isLegacyOpenAIWSTokenEvent(eventType)
	checkDelivery := !r.streamOutputStarted && (startsStreamOutput || openAIStreamEventIsReplaySafeStructureTrimmed(eventType))
	if !r.firstOutputComplete || checkDelivery || r.httpWSSession && !r.streamOutputStarted {
		semantic := !control && openAIStreamDataStartsClientOutput(gatewayprotocol.RequestJSONReadOnlyString(message), eventType)
		r.upstreamProgress = r.upstreamProgress || semantic
		r.firstOutputComplete = r.firstOutputComplete || isTerminalEvent || semantic
		// Empty deltas can precede an overload. A complete tool call, on
		// the other hand, can be delivered without any token delta.
		if checkDelivery || r.httpWSSession {
			startsStreamOutput = semantic
		}
	}
	isTTFTEvent := isOpenAIWSTTFTEvent(eventType, r.visibleOutputTTFT)
	if isTokenEvent {
		r.tokenEventCount++
	}
	if startsStreamOutput {
		r.streamOutputStarted = true
	}
	if isTerminalEvent {
		r.pendingHTTPWSSessionError = nil
		if r.account.IsOpenAIOAuth() {
			if gjson.GetBytes(message, "error").Type == gjson.Null && response.Get("incomplete_details").Type == gjson.Null {
				r.completedResponseID = openAIWSCompletedParentID(eventType, response)
			}
			if r.completedResponseID != "" {
				r.responseID = r.completedResponseID
			}
		}
		r.terminalEventCount++
	}
	isLocalFirstEventTTFT := isOpenAILocalFirstEventType(eventType)
	if isTTFTEvent && (r.firstTokenMs == nil || isLocalFirstEventTTFT) {
		ms := int(time.Since(r.startTime).Milliseconds())
		if isLocalFirstEventTTFT {
			if r.localFirstEventTTFTMs == nil {
				r.localFirstEventTTFTMs = &ms
			}
		} else if r.firstTokenMs == nil {
			r.firstTokenMs = &ms
		}
	}
	if r.debug && openaiws.ShouldLogOpenAIWSEvent(r.eventCount, eventType) {
		openaiws.LogOpenAIWSModeDebug(
			"event_received account_id=%d conn_id=%s idx=%d type=%s bytes=%d token=%v terminal=%v buffered_pending=%d",
			r.account.ID,
			r.connID,
			r.eventCount,
			openaiws.TruncateOpenAIWSLogValue(eventType, openaiws.OpenAIWSLogValueMaxLen),
			len(message),
			isTokenEvent,
			isTerminalEvent,
			len(r.bufferedStreamEvents),
		)
	}

	if !r.clientDisconnected {
		if r.needModelReplace && len(r.mappedModelBytes) > 0 && openaiws.OpenAIWSEventMayContainModel(eventType) && bytes.Contains(message, r.mappedModelBytes) {
			message = openaiws.ReplaceOpenAIWSMessageModel(message, r.mappedModel, r.originalModel)
		}
		if openaiws.OpenAIWSEventMayContainToolCalls(eventType) && openaiws.OpenAIWSMessageLikelyContainsToolCalls(message) {
			if corrected, changed := r.service.toolCorrector.CorrectToolCallsInSSEBytes(message); changed {
				message = corrected
			}
		}
	}
	if (eventType == "error" || eventType == "response.failed") && isOpenAIWorkspaceIPEvent(r.account, message) {
		if !r.wroteDownstream && !r.streamOutputStarted {
			r.lease.MarkBroken()
			return false, newOpenAIWorkspaceIPFailure(nil)
		}
		message = openAIWorkspaceIPClientEvent(message)
	}
	if err := r.nonStreamResponse.Observe(message, eventType); err != nil {
		r.lease.MarkBroken()
		ops.InternalSetOpsUpstreamError(r.c, http.StatusBadGateway, "upstream response too large", "")
		ops.MarkResponseCommitted(r.c)
		gatewayprotocol.OpenAITooLargeError(r.c)
		return false, err
	}
	if pending, err := r.recoverHTTPWSSessionRejection(message, eventType); pending || err != nil {
		return false, err
	}

	if eventType == "response.incomplete" || gatewayprotocol.IsOpenAIRefusalStreamEvent(eventType, message) {
		gatewayprotocol.MarkOpenAIUpstreamSafetyEvent(r.c, 200, message, "")
	}
	if eventType == "error" || eventType == "response.failed" {
		// 沿用本轮已核验的计量，避免从策略错误的请求回显中再次取数。
		if mark := openAICyberPolicyEvent(r.c, message, http.StatusOK); mark != nil {
			recordOpenAICyberPolicyUsage(r.c, *mark, r.usage)
		}
		if r.httpWSSession && r.stream && explicitHTTPWSQuotaRejection(message) {
			return false, r.handleHTTPWSQuotaRejection(message, eventType, onlyPreambleBefore)
		}
	}

	if eventType == "error" {
		return false, r.handleErrorEvent(message)
	}
	if err := r.checkTerminalFailure(message, eventType); err != nil {
		return false, err
	}
	if r.httpWSSession && r.completedResponseID != "" && !r.clientDisconnected {
		// 客户端看到终态即可发下一轮。先发布账号/连接定位，checkpoint
		// 仍在当前 lease 释放前提交；下一轮取得同一租约后再校验它。
		r.bindResponseAffinity()
	}
	if r.stream {
		r.sendStreamEvent(message, eventType, startsStreamOutput, isTerminalEvent)
	}
	if isTerminalEvent {
		r.upstreamTerminalEvent = r.service.handleOpenAIWSTerminalTransientFailure(r.ctx, r.account, r.mappedModel, r.lease.HandshakeHeaders(), message)
	}
	return isTerminalEvent, nil
}

func (r *openAIWSResponseRelay) handleErrorEvent(message []byte) error {
	errCodeRaw, errTypeRaw, errMsgRaw := openaiws.ParseOpenAIWSErrorEventFields(message)
	if r.allowAuthRecovery && r.canReplay() && r.service.openAITokenProvider != nil &&
		isOpenAIWSTokenAuthRecoveryCandidate(message, r.account) {
		if refreshed, refreshErr := r.service.refreshOpenAIAfter401(r.ctx, r.c, r.account, "ws_event"); refreshed {
			r.lease.MarkBroken()
			return &openaiws.OpenAIWSAuthRecoveredError{}
		} else if refreshErr != nil {
			r.lease.MarkBroken()
			return refreshErr
		}
	}
	errMsg := strings.TrimSpace(errMsgRaw)
	if errMsg == "" {
		errMsg = "Upstream websocket error"
	}
	fallbackReason, canFallback := openaiws.ClassifyOpenAIWSErrorEventFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
	statusCode := openaiws.OpenAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
	// Keep deterministic request/input errors on the request that caused them.
	// The HTTP/SSE path already uses the shared terminal classifier; WS must do
	// the same or Ops will misattribute a provider 400 as a provider 502. The
	// two recovery-shaped errors stay on the reconnect path below because they
	// have an explicit, replay-safe recovery contract.
	recoverableEncryption := fallbackReason == "invalid_encrypted_content" && !isEncryptedFunctionOutputError(errMsg)
	if !recoverableEncryption && fallbackReason != "previous_response_not_found" &&
		isOpenAIStreamDeterministicClientError(message, errMsg) {
		code, _, clientMessage := r.service.markClientTerminal(r.c, r.account, message, errMsg)
		if _, marked := ops.GetOpsStreamError(r.c); !marked {
			ops.MarkOpsStreamErrorValue(r.c, ops.OpsStreamError{
				ErrType:        gatewayprotocol.OpenAIUpstreamClientErrorFallbackType,
				Code:           code,
				Message:        clientMessage,
				IntendedStatus: http.StatusBadRequest,
				RequestScoped:  true,
				NonStream:      !r.stream,
			})
		}
		r.lease.MarkBroken()
		if r.stream && !r.clientDisconnected {
			ops.MarkResponseCommitted(r.c)
			r.flushBufferedStreamEvents("client_error_event", false)
			r.emitStreamMessage(message, true)
		} else if !r.stream {
			_ = r.service.writeTerminalClientError(nil, r.c, r.account, message, clientMessage)
		}
		return fmt.Errorf("openai ws client request error: %s", clientMessage)
	}
	if !r.account.IsOpenAISIWC() && r.account.IsCodexPrewarmContinuationEnabled() && !r.wroteDownstream && fallbackReason != "upgrade_required" && fallbackReason != "ws_unsupported" &&
		fallbackReason != "ws_connection_limit_reached" && fallbackReason != "previous_response_not_found" &&
		fallbackReason != "invalid_encrypted_content" {
		if failoverErr := r.service.handleOpenAIWSPreOutputFailure(
			r.ctx,
			r.account,
			r.mappedModel,
			statusCode,
			r.lease.HandshakeHeaders(),
			message,
			errMsg,
		); failoverErr != nil {
			r.lease.MarkBroken()
			return failoverErr
		}
	}
	r.service.handleOpenAIWSErrorEventTransientFailure(r.ctx, r.account, r.mappedModel, r.lease.HandshakeHeaders(), message)
	r.service.persistOpenAIWSRateLimitSignal(r.ctx, r.account, r.lease.HandshakeHeaders(), message, errCodeRaw, errTypeRaw, errMsgRaw)
	errCode, errType, errMessage := openaiws.SummarizeOpenAIWSErrorEventFieldsFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
	openaiws.LogOpenAIWSModeInfo(
		"error_event account_id=%d conn_id=%s idx=%d fallback_reason=%s can_fallback=%v err_code=%s err_type=%s err_message=%s",
		r.account.ID,
		r.connID,
		r.eventCount,
		openaiws.TruncateOpenAIWSLogValue(fallbackReason, openaiws.OpenAIWSLogValueMaxLen),
		canFallback,
		errCode,
		errType,
		errMessage,
	)
	if fallbackReason == "previous_response_not_found" {
		openaiws.LogOpenAIWSModeInfo(
			"previous_response_not_found_diag account_id=%d account_type=%s conn_id=%s previous_response_id=%s previous_response_id_kind=%s response_id=%s event_idx=%d req_stream=%v store_disabled=%v conn_reused=%v session_hash=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v err_code=%s err_type=%s err_message=%s",
			r.account.ID,
			r.account.Type,
			r.connID,
			openaiws.TruncateOpenAIWSLogValue(r.previousResponseID, openaiws.OpenAIWSIDValueMaxLen),
			openaiws.NormalizeOpenAIWSLogValue(r.previousResponseIDKind),
			openaiws.TruncateOpenAIWSLogValue(r.responseID, openaiws.OpenAIWSIDValueMaxLen),
			r.eventCount,
			r.stream,
			r.storeDisabled,
			r.lease.Reused(),
			openaiws.TruncateOpenAIWSLogValue(r.sessionHash, 12),
			openaiws.OpenAIWSHeaderValueForLog(r.headers, "session_id"),
			openaiws.OpenAIWSHeaderValueForLog(r.headers, "conversation_id"),
			openaiws.NormalizeOpenAIWSLogValue(r.sessionResolution.SessionSource),
			openaiws.NormalizeOpenAIWSLogValue(r.sessionResolution.ConversationSource),
			r.turnState != "",
			len(r.turnState),
			r.promptCacheKey != "",
			errCode,
			errType,
			errMessage,
		)
	}
	// error 事件后连接不再可复用，避免回池后污染下一请求。
	r.lease.MarkBroken()
	overload := openaiws.IsOpenAIWSOverloadError(errCodeRaw, errTypeRaw, errMsgRaw) || openaiws.IsOpenAIWSOverloadPayload(message)
	if !r.wroteDownstream && overload {
		return openaiws.NewOpenAIWSOverloadFailoverError(
			r.lease.HandshakeHeaders(), message, errMsg,
		)
	}
	if r.account.BypassesLocalOpenAI429SchedulingBlocks() && !r.wroteDownstream &&
		openaiws.IsOpenAIWSRateLimitError(errCodeRaw, errTypeRaw, errMsgRaw) {
		return &domain.UpstreamFailoverError{
			StatusCode:      http.StatusTooManyRequests,
			ResponseBody:    append([]byte(nil), message...),
			ResponseHeaders: openaiws.CloneHeader(r.lease.HandshakeHeaders()),
		}
	}
	if !r.wroteDownstream && canFallback {
		return openaiws.WrapOpenAIWSFallback(fallbackReason, errors.New(errMsg))
	}
	statusCode = openaiws.OpenAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
	if overload {
		statusCode = http.StatusServiceUnavailable
	}
	ops.InternalSetOpsUpstreamError(r.c, statusCode, errMsg, "")
	if r.stream && !r.clientDisconnected {
		r.flushBufferedStreamEvents("error_event", false)
		ops.MarkResponseCommitted(r.c)
		if overload {
			// The downstream already received output. End the SSE stream once,
			// without a raw WS error followed by the handler's generic fallback.
			writeOpenAICompactSSEFailureMessage(r.c, statusCode, openAICapacityShedRetryableClientCode, openAIReplayUnsafeTransientFailureMessage)
		} else {
			r.emitStreamMessage(message, true)
		}
	}
	if !r.stream {
		ops.MarkResponseCommitted(r.c)
		r.c.JSON(statusCode, gin.H{
			"error": gin.H{
				"type":    "upstream_error",
				"message": errMsg,
			},
		})
	}
	return fmt.Errorf("openai ws error event: %s", errMsg)
}

func (r *openAIWSResponseRelay) checkTerminalFailure(message []byte, eventType string) error {
	if eventType == "response.failed" && !r.account.IsOpenAISIWC() && r.account.IsCodexPrewarmContinuationEnabled() && !r.wroteDownstream && !r.clientDisconnected {
		errCodeRaw, errTypeRaw, _ := openaiws.ParseOpenAIWSErrorEventFields(message)
		statusCode := openaiws.OpenAIWSPayloadStatusCode(message)
		if statusCode == 0 {
			statusCode = openaiws.OpenAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
		}
		if failoverErr := r.service.handleOpenAIWSPreOutputFailure(
			r.ctx,
			r.account,
			r.mappedModel,
			statusCode,
			r.lease.HandshakeHeaders(),
			message,
			upstreamerror.InternalExtractUpstreamErrorMessage(message),
		); failoverErr != nil {
			r.lease.MarkBroken()
			return failoverErr
		}
	}

	if eventType == "response.failed" && !r.wroteDownstream && !r.clientDisconnected && IsOpenAIGenericUpstreamFailureBody(message) {
		r.service.handleOpenAIWSTerminalTransientFailure(r.ctx, r.account, r.mappedModel, r.lease.HandshakeHeaders(), message)
		r.lease.MarkBroken()
		return gatewayprotocol.NewOpenAIUpstreamFailoverError(
			http.StatusBadGateway,
			r.lease.HandshakeHeaders(),
			append([]byte(nil), message...),
			gatewayprotocol.OpenAIGenericUpstreamFailureMessage,
			false,
		)
	}

	if eventType == "response.failed" && !r.wroteDownstream && !r.clientDisconnected && openaiws.IsOpenAIWSOverloadPayload(message) {
		r.service.handleOpenAIWSTerminalTransientFailure(r.ctx, r.account, r.mappedModel, r.lease.HandshakeHeaders(), message)
		r.lease.MarkBroken()
		return openaiws.NewOpenAIWSOverloadFailoverError(
			r.lease.HandshakeHeaders(), message,
			strings.TrimSpace(gjson.GetBytes(message, "response.error.message").String()),
		)
	}

	if eventType == "response.failed" && r.account.BypassesLocalOpenAI429SchedulingBlocks() &&
		!r.wroteDownstream && !r.clientDisconnected && openaiws.OpenAIWSPayloadStatusCode(message) == http.StatusTooManyRequests {
		r.service.handleOpenAIWSTerminalTransientFailure(r.ctx, r.account, r.mappedModel, r.lease.HandshakeHeaders(), message)
		r.lease.MarkBroken()
		return &domain.UpstreamFailoverError{
			StatusCode:      http.StatusTooManyRequests,
			ResponseBody:    append([]byte(nil), message...),
			ResponseHeaders: openaiws.CloneHeader(r.lease.HandshakeHeaders()),
		}
	}

	return nil
}
