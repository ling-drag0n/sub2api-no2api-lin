package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
)

func (s *OpenAIGatewayService) forwardOpenAIResponsesWS(ctx context.Context, c *gin.Context, account *domain.Account, route *openAIResponsesRoute, protocol openAIResponsesProtocol, p *openAIResponsesForwardPayload, token *string) (*domain.OpenAIForwardResult, error, bool) {
	reqStream, originalModel, startTime, wsDecision := route.stream, route.clientModel, route.startTime, route.wsDecision
	upstreamModel, billingModel, fingerprintIDs := p.upstreamModel, p.billingModel, p.fingerprintIDs
	imageBillingModel, imageSizeTier, imageInputSize := p.imageBillingModel, p.imageSizeTier, p.imageInputSize
	isCodexCLI := protocol.codexCLI
	canonicalTransportBody := p.canonicalTransportBody
	// WS 分支需要结构化 payload 与重连恢复，命中后再触发 full-map decode。
	request := &p.openAIResponsesPayload
	if account.IsOpenAISIWC() {
		// 在已提交的 HTTP 请求上构造独立 WS 信封，保留原始字节供 HTTP 回退。
		body, _, err := normalizeOAuthReplay(c, p.body, account, route.compact, route.responsesLite, true)
		if err != nil {
			return nil, err, false
		}
		request = &openAIResponsesPayload{body: body, view: NewOpenAIRequestView(body)}
	}
	wsReqBody, err := request.decode(c)
	if err != nil {
		return nil, err, false
	}
	clearOpenCodeInboundBody(c)
	hasPreviousResponseID := openaiws.OpenAIWSPayloadString(wsReqBody, "previous_response_id") != ""
	openaiws.LogOpenAIWSModeDebug(
		"forward_start account_id=%d account_type=%s model=%s stream=%v has_previous_response_id=%v",
		account.ID,
		account.Type,
		upstreamModel,
		reqStream,
		hasPreviousResponseID,
	)
	httpWSClientBridge := isOpenAIHTTPWSClientBridgeDecision(wsDecision)
	fullSession := isOpenAIHTTPWSSessionDecision(wsDecision)
	maxAttempts := appsettings.OpenAIWSReconnectRetryLimit + 1
	if isOpenAIHTTPWSSSEAccelerationDecision(wsDecision) {
		maxAttempts = 2 // 首轮模式只允许一次握手刷新。
	}
	wsAttempts := 0
	var wsResult *domain.OpenAIForwardResult
	var wsErr error
	var rejection *siwcRejection
	wsLastFailureReason := ""
	agentTaskRecoveryTried := false
	wsPrevResponseRecoveryTried := false
	wsInvalidEncryptedContentRecoveryTried := false
	wsAuthRecoveryTried := false
	wsTokenReloaded := false
	recoverPrevResponseNotFound := func(attempt int) bool {
		if account.IsOpenAISIWC() || codexContinuationRecoveryForbidden(c) {
			return false
		}
		if wsPrevResponseRecoveryTried {
			return false
		}
		previousResponseID := openaiws.OpenAIWSPayloadString(wsReqBody, "previous_response_id")
		if previousResponseID == "" {
			openaiws.LogOpenAIWSModeInfo(
				"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=missing_previous_response_id previous_response_id_present=false",
				account.ID,
				attempt,
			)
			return false
		}
		if HasFunctionCallOutput(wsReqBody) {
			openaiws.LogOpenAIWSModeInfo(
				"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=has_function_call_output previous_response_id_present=true",
				account.ID,
				attempt,
			)
			return false
		}
		delete(wsReqBody, "previous_response_id")
		wsPrevResponseRecoveryTried = true
		openaiws.LogOpenAIWSModeInfo(
			"reconnect_prev_response_recovery account_id=%d attempt=%d action=drop_previous_response_id retry=1 previous_response_id=%s previous_response_id_kind=%s",
			account.ID,
			attempt,
			openaiws.TruncateOpenAIWSLogValue(previousResponseID, openaiws.OpenAIWSIDValueMaxLen),
			openaiws.NormalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
		)
		return true
	}
	recoverInvalidEncryptedContent := func(attempt int, errMessage string) bool {
		if account.IsOpenAISIWC() || codexContinuationRecoveryForbidden(c) {
			return false
		}
		if wsInvalidEncryptedContentRecoveryTried {
			return false
		}
		invalidDigests, targeted := openAIEncryptedRetryDigests(p.body, p.lineageOriginalBody, errMessage)
		if stripOpenAIInvalidEncryptedContentItems(wsReqBody, openAIEncryptedDigestSet(invalidDigests)) == 0 {
			return false
		}
		previousResponseID := openaiws.OpenAIWSPayloadString(wsReqBody, "previous_response_id")
		hasFunctionCallOutput := HasFunctionCallOutput(wsReqBody)
		if previousResponseID != "" && !hasFunctionCallOutput {
			delete(wsReqBody, "previous_response_id")
		}
		s.markInvalidEncrypted(invalidEncryptedScope(c, account, p.lineageOriginalBody), invalidDigests, targeted)
		wsInvalidEncryptedContentRecoveryTried = true
		openaiws.LogOpenAIWSModeInfo(
			"reconnect_invalid_encrypted_content_recovery account_id=%d attempt=%d action=drop_encrypted_reasoning_items retry=1 previous_response_id_present=%v previous_response_id=%s previous_response_id_kind=%s has_function_call_output=%v dropped_previous_response_id=%v",
			account.ID,
			attempt,
			previousResponseID != "",
			openaiws.TruncateOpenAIWSLogValue(previousResponseID, openaiws.OpenAIWSIDValueMaxLen),
			openaiws.NormalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
			hasFunctionCallOutput,
			previousResponseID != "" && !hasFunctionCallOutput,
		)
		return true
	}
	retryBudget := s.openAIWSRetryTotalBudget()
	retryStartedAt := time.Now()
wsRetryLoop:
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		wsAttempts = attempt
		wsResult, wsErr = s.forwardOpenAIWSV2(
			ctx,
			c,
			account,
			wsReqBody,
			*token,
			wsDecision,
			isCodexCLI,
			reqStream,
			originalModel,
			upstreamModel,
			startTime,
			attempt,
			wsLastFailureReason,
			&agentTaskRecoveryTried,
			fingerprintIDs,
			!wsAuthRecoveryTried && !httpWSClientBridge,
		)
		// 业务拒绝和已产生用量的失败都走统一计价收尾，不在重连循环内重放。
		if wsErr == nil || errors.As(wsErr, &rejection) || wsResult != nil {
			break
		}
		var fallback *openaiws.OpenAIWSFallbackError
		if errors.As(wsErr, &fallback) && fallback.ReplayUnsafe {
			s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr)
			return nil, wsErr, false
		}
		if IsOpenAIDispatchStopped(wsErr) {
			return nil, wsErr, false
		}
		if denied := openAIWSDialWorkspaceIPFailure(account, wsErr); denied != nil {
			return nil, denied, false
		}
		var wsAuthRecovered *openaiws.OpenAIWSAuthRecoveredError
		if errors.As(wsErr, &wsAuthRecovered) {
			wsAuthRecoveryTried = true
			*token, _, err = s.GetAccessToken(ctx, account)
			if err != nil {
				return nil, err, false
			}
			continue
		}
		if !wsAuthRecoveryTried && attempt < maxAttempts && s.openAITokenProvider != nil && isOpenAIWSDialAuthRecoveryCandidate(wsErr, account) {
			if fullSession && !wsTokenReloaded {
				wsTokenReloaded = true
				rotated, reloadErr := s.readOpenAIHTTPWSSessionRotatedToken(ctx, account, *token)
				if reloadErr != nil {
					return nil, reloadErr, false
				}
				if rotated != "" {
					*token = rotated
					continue
				}
			}
			wsAuthRecoveryTried = true
			if refreshedToken, refreshErr := s.tryRefreshOpenAIRequestToken(ctx, c, account, "ws_handshake"); refreshErr != nil {
				return nil, refreshErr, false
			} else if refreshedToken != "" {
				*token = refreshedToken
				continue
			}
		}
		if httpWSClientBridge {
			if !fullSession || ctx.Err() != nil || attempt == maxAttempts || openAIStreamClientOutputStarted(c, false) {
				break
			}
			reason, _ := classifyOpenAIWSReconnectReason(wsErr)
			var repair *httpWSSessionRepair
			if errors.As(wsErr, &repair) {
				p.openAIResponsesPayload = openAIResponsesPayload{body: repair.body, view: NewOpenAIRequestView(repair.body)}
				wsReqBody, err = p.decode(c)
				if err != nil {
					return nil, err, false
				}
				continue
			}
			if !wsPrevResponseRecoveryTried && reason == openAIHTTPWSSessionReplayReason {
				wsPrevResponseRecoveryTried = true
				wsLastFailureReason = openAIHTTPWSSessionReplayReason
				continue
			}
			retry, decision := false, "explicit_parent"
			if !hasPreviousResponseID {
				retry, decision = s.retryHTTPWSSessionTransport(ctx, c, p, wsErr, reason, attempt, retryStartedAt)
			}
			if reason == openAIHTTPWSDeltaDisconnect {
				if frame := currentHTTPWSSession(c).firstFrame; frame != nil && frame.Disconnect == "" {
					frame.Disconnect = decision
				}
			}
			if retry {
				wsLastFailureReason = reason
				continue
			}
			break
		}
		var wsFailoverErr *domain.UpstreamFailoverError
		if errors.As(wsErr, &wsFailoverErr) && (wsFailoverErr.SafeToFailoverAfterWrite || !wsFailoverErr.ShouldRetryNextAccount() || isOpenAIOAuthPrincipalChangedError(wsErr)) {
			return nil, wsFailoverErr, false
		}
		if c != nil && c.Writer != nil && c.Writer.Written() {
			break
		}
		var continuationTerminal *CodexContinuationTerminalError
		if errors.As(wsErr, &continuationTerminal) {
			return nil, continuationTerminal, false
		}
		var taskRecoveredErr *agentIdentityTaskRecoveredError
		if errors.As(wsErr, &taskRecoveredErr) {
			continue
		}

		reason, retryable := classifyOpenAIWSReconnectReason(wsErr)
		if reason == "invalid_encrypted_content" {
			s.markCodexContinuationExternalOnInvalidEncryptedContent(ctx, c)
		}
		if codexContinuationRecoveryForbidden(c) {
			return nil, newCodexContinuationTerminalError(
				"Codex incremental continuation lost its required upstream connection",
				wsErr,
			), false
		}
		if reason != "" {
			wsLastFailureReason = reason
		}
		if reason == openaiws.OpenAIWSPrewarmContinuationClosedReason {
			// The upstream accepted the prewarm and closed its continuation.
			// Resend the full request without prewarm on the next attempt.
			ctx = openaiws.WithOpenAIWSCodexPrewarmContinuationAbandoned(ctx)
		}
		// previous_response_not_found 说明续链锚点不可用：
		// 对非 function_call_output 场景，允许一次“去掉 previous_response_id 后重放”。
		if reason == "previous_response_not_found" && recoverPrevResponseNotFound(attempt) {
			continue
		}
		if reason == "invalid_encrypted_content" && recoverInvalidEncryptedContent(attempt, wsErr.Error()) {
			continue
		}
		if retryable && attempt < maxAttempts {
			backoff := s.openAIWSRetryBackoff(attempt)
			if retryBudget > 0 && time.Since(retryStartedAt)+backoff > retryBudget {
				s.recordOpenAIWSRetryExhausted()
				openaiws.LogOpenAIWSModeInfo(
					"reconnect_budget_exhausted account_id=%d attempts=%d max_retries=%d reason=%s elapsed_ms=%d budget_ms=%d",
					account.ID,
					attempt,
					appsettings.OpenAIWSReconnectRetryLimit,
					openaiws.NormalizeOpenAIWSLogValue(reason),
					time.Since(retryStartedAt).Milliseconds(),
					retryBudget.Milliseconds(),
				)
				break
			}
			s.recordOpenAIWSRetryAttempt(backoff)
			openaiws.LogOpenAIWSModeInfo(
				"reconnect_retry account_id=%d retry=%d max_retries=%d reason=%s backoff_ms=%d",
				account.ID,
				attempt,
				appsettings.OpenAIWSReconnectRetryLimit,
				openaiws.NormalizeOpenAIWSLogValue(reason),
				backoff.Milliseconds(),
			)
			if backoff > 0 {
				timer := time.NewTimer(backoff)
				select {
				case <-ctx.Done():
					if !timer.Stop() {
						<-timer.C
					}
					wsErr = openaiws.WrapOpenAIWSFallback("retry_backoff_canceled", ctx.Err())
					break wsRetryLoop
				case <-timer.C:
				}
			}
			continue
		}
		if retryable {
			s.recordOpenAIWSRetryExhausted()
			openaiws.LogOpenAIWSModeInfo(
				"reconnect_exhausted account_id=%d attempts=%d max_retries=%d reason=%s",
				account.ID,
				attempt,
				appsettings.OpenAIWSReconnectRetryLimit,
				openaiws.NormalizeOpenAIWSLogValue(reason),
			)
		} else if reason != "" {
			s.recordOpenAIWSNonRetryableFastFallback()
			openaiws.LogOpenAIWSModeInfo(
				"reconnect_stop account_id=%d attempt=%d reason=%s",
				account.ID,
				attempt,
				openaiws.NormalizeOpenAIWSLogValue(reason),
			)
		}
		break
	}
	if wsResult != nil {
		wsResult.UpstreamModel = upstreamModel
		if wsResult.BillingModel == "" {
			wsResult.BillingModel = billingModel
		}
		if wsResult.ImageCount > 0 && imageBillingModel != "" {
			wsResult.ImageSize = imageSizeTier
			wsResult.ImageInputSize = imageInputSize
			wsResult.BillingModel = imageBillingModel
		}
	}
	if wsErr != nil && wsResult != nil && wsResult.ClientDisconnect {
		// 客户端断开后只结算已读到的用量，不重放或再次下发错误。
		return wsResult, wsErr, false
	}
	if rejection != nil {
		// 仅客户端指定的 parent 依赖原连接；自动裁剪前的完整历史仍在调用方。
		if httpWSClientBridge && wsResult == nil && !hasPreviousResponseID {
			if failover := siwcFailover(c, rejection); failover != nil {
				learnSIWCCapabilityEvidence(c, account, rejection.evidence)
				return nil, failover, false
			}
		}
		return wsResult, rejection.writeHTTP(c, http.StatusOK), false
	}
	if wsErr == nil {
		if usesOpenAIWSAccountCooldown(account, wsDecision) {
			s.clearOpenAIWSFallbackCooling(account.ID)
		}
		firstTokenMs := int64(0)
		hasFirstTokenMs := wsResult != nil && wsResult.FirstTokenMs != nil
		if hasFirstTokenMs {
			firstTokenMs = int64(*wsResult.FirstTokenMs)
		}
		requestID := ""
		if wsResult != nil {
			requestID = strings.TrimSpace(wsResult.RequestID)
		}
		openaiws.LogOpenAIWSModeDebug(
			"forward_succeeded account_id=%d request_id=%s stream=%v has_first_token_ms=%v first_token_ms=%d ws_attempts=%d",
			account.ID,
			requestID,
			reqStream,
			hasFirstTokenMs,
			firstTokenMs,
			wsAttempts,
		)
		return wsResult, nil, false
	}
	if wsResult != nil {
		s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr)
		return wsResult, wsErr, false
	}
	// Keepalive comments may already have committed HTTP 200, but they are not
	// semantic output and must not prevent a replay-safe WS-to-HTTP fallback.
	canReplayThroughHTTP := !openAIStreamClientOutputStarted(c, false)
	if isOpenAIHTTPWSSessionDecision(wsDecision) && !s.openAIWSHTTPRoutingAllowed(ctx, c, account, p.body, canonicalTransportBody) {
		// An explicit anchor or tool-only delta cannot be moved to HTTP without
		// the full history. Keep the upstream failure on the current request.
		canReplayThroughHTTP = false
	}

	if httpWSClientBridge {
		reason, _ := classifyOpenAIWSReconnectReason(wsErr)
		var fallback bool
		if fullSession {
			fallback = ctx.Err() == nil && s.allowHTTPWSSessionFallback(c, wsErr, reason, retryStartedAt, canReplayThroughHTTP)
		} else if canReplayThroughHTTP && (errors.Is(wsErr, errHTTPWSFrameTooLarge) || canFallbackOpenAIHTTPWSSSEAcceleration(wsErr)) {
			// 首轮已验证完整输入。只在本地超限或握手失败、尚未提交业务帧时改走 HTTP。
			if stopped := checkOpenAIDispatch(ctx); stopped != nil {
				return nil, stopped, false
			}
			fallback = true
		}
		if fallback {
			session := currentHTTPWSSession(c)
			if session.dialKey != "" && canFallbackOpenAIHTTPWSSSEAcceleration(wsErr) {
				s.httpWSSessions.remember(session.dialKey, reason, retryStartedAt, time.Now(), s.openAIWSFallbackCooldown())
			}
			if reason == openAIHTTPWSSessionSizeReason {
				reason = "frame_size"
			}
			s.markOpenAIWSHTTPRecovery(c, account, p.body, "http_ws_"+reason+"_http")
			p.decoded = nil
			p.view = NewOpenAIRequestView(p.body)
			return nil, wsErr, true
		}
		if fullSession {
			if quota := s.newOpenAIWSDialUsageLimitFailover(ctx, account, upstreamModel, wsErr); quota != nil {
				if hasPreviousResponseID {
					quota.NextAccountAction = domain.NextAccountStop
				}
				return nil, quota, false
			}
		}
		// Explicit auth handshake rejections are still pre-submit and can use
		// the normal account cooling/failover contract without HTTP fallback.
		if authFailover := s.newOpenAIWSDialAuthFailover(ctx, account, upstreamModel, wsErr); authFailover != nil {
			if fullSession && hasPreviousResponseID {
				authFailover.NextAccountAction = domain.NextAccountStop
			}
			return nil, authFailover, false
		}
		// First-output timeouts can already carry the shared failover contract.
		// Preserve its diagnostics, but explicitly stop the outer handler from
		// replaying an ambiguous response.create on the same or another account.
		var failoverErr *domain.UpstreamFailoverError
		if errors.As(wsErr, &failoverErr) {
			if fullSession && failoverErr.StreamUsageLimitReached && failoverErr.NextAccountAction == domain.NextAccountRetry {
				return nil, failoverErr, false
			}
			return nil, stopOpenAIWSFailover(failoverErr), false
		}
		s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr)
		return nil, wsErr, false
	}
	if canReplayThroughHTTP && !codexContinuationRecoveryForbidden(c) && s.prepareOpenAIWSHTTPFallback(ctx, c, account, wsErr, p.body, canonicalTransportBody) {
		// Discard prewarm mutations; HTTP must replay the immutable full body.
		p.decoded = nil
		p.view = NewOpenAIRequestView(p.body)
		return nil, wsErr, true
	} else {
		if canReplayThroughHTTP {
			if _, retryable := classifyOpenAIWSReconnectReason(wsErr); retryable {
				return nil, s.newOpenAIWSReconnectFailoverError(c, account, wsErr), false
			}
		}
		if authFailover := s.newOpenAIWSDialAuthFailover(ctx, account, upstreamModel, wsErr); authFailover != nil {
			return nil, authFailover, false
		}
		s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr)
		return nil, wsErr, false
	}
}

func stopOpenAIWSFailover(failure *domain.UpstreamFailoverError) *domain.UpstreamFailoverError {
	stopped := *failure
	stopped.NextAccountAction = domain.NextAccountStop
	stopped.RetryableOnSameAccount = false
	return &stopped
}
