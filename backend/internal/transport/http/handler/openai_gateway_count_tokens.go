package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/errorpolicy"
	gatewaycore "github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	middleware2 "github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// ResponsesInputTokens handles native OpenAI POST
// /v1/responses/input_tokens requests without routing them through the normal
// Responses generation and usage-recording pipeline.
func (h *OpenAIGatewayHandler) ResponsesInputTokens(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(c, "handler.openai_gateway.responses_input_tokens",
		zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID), zap.Any("group_id", apiKey.GroupID))
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}
	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		if handleRequestBodyReadError(c, err) {
			return
		}
		status, message := requestBodyReadFailure(requestLogger(c, "handler.request_body"), c.Request, err)
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || strings.TrimSpace(modelResult.String()) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := strings.TrimSpace(modelResult.String())
	ensureCompositeTargetPlatform(c, apiKey, reqModel)
	if !compositeTargetPlatformAllowed(c, apiKey, reqModel,
		domain.PlatformOpenAI, domain.PlatformGrok,
		domain.PlatformKimi, domain.PlatformZhipu, domain.PlatformDeepseek, domain.PlatformMiniMax,
		domain.PlatformOpenCodeGo, domain.PlatformCommandCode, domain.PlatformCline, domain.PlatformOllamaCloud,
	) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by this OpenAI-compatible endpoint for composite groups")
		return
	}

	setOpsRequestContext(c, reqModel, false)
	setOpsEndpointContext(c, "", int16(domain.RequestTypeFromLegacy(false, false)))
	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, domain.ContentModerationProtocolOpenAIResponses, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}
	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	billingCtx := withDeferredGroupRPM(c, apiKey)
	if err := h.billingCacheService.CheckBillingEligibility(billingCtx, apiKey.User, apiKey, apiKey.Group, subscription, gatewaycore.QuotaPlatform(billingCtx, apiKey)); err != nil {
		reqLog.Info("openai_input_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	resolveMapping := h.groupChannelMappings(reqModel)
	routingModel := reqModel
	mappedBody := newOpenAIModelMappedBodyCache(body, h.gatewayService.ReplaceModelInBody)
	c.Request = c.Request.WithContext(appscheduler.WithOpenAIProfitControlSuppressed(c.Request.Context()))
	requestPlatform := openAICompatibleRequestPlatform(c.Request.Context(), apiKey)
	sessionHash := h.gatewayService.GenerateSessionHash(c, body)
	var failedAccountIDs map[int64]struct{}
	var lastFailoverErr *domain.UpstreamFailoverError
	switchCount := 0
	var dispatch openAIAccountDispatch
	for {
		routingStart := time.Now()
		selection, _, selectErr := gatewaycore.SelectOpenAIAccountByGroup(c.Request.Context(), apiKey.GroupID,
			func(attempt context.Context, id *int64, _ *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
				mapping := resolveMapping(attempt, id)
				routingModel = reqModel
				if mapping.Mapped {
					routingModel = mapping.MappedModel
				}
				return h.gatewayService.SelectAccountWithSchedulerForCapability(attempt, id, "", sessionHash,
					routingModel, failedAccountIDs, openaiws.OpenAIUpstreamTransportAny,
					domain.OpenAIEndpointCapabilityChatCompletions, false, false, false, requestPlatform)
			})
		ops.SetOpsLatencyMs(c, ops.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		if selectErr != nil || selection == nil || selection.Account == nil {
			if lastFailoverErr != nil {
				h.handleFailoverExhausted(c, lastFailoverErr, false)
				return
			}
			if selectErr != nil {
				reqLog.Warn("openai_input_tokens.account_select_failed", zap.Error(openAICompatibleSelectionErrorForLog(selectErr, requestPlatform)))
			}
			errorpolicy.BindErrorPassthroughService(c, h.errorPassthroughService)
			cls := classifySelectionError(c, c.Request.Context(), h.gatewayService, apiKey, routingModel, reqModel, openAICompatibleRequestPlatform(c.Request.Context(), apiKey), selectErr)
			cls = customizeCompositeNoAccountResponse(c, apiKey, selectErr, cls)
			if !cls.ModelNotFound {
				if selectErr != nil {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, selectErr)
				} else {
					markOpsRoutingCapacityLimited(c)
				}
			}
			h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}

		account := selection.Account
		setOpsSelectedAccount(c, account.ID, account.Platform)
		selectedRPMCtx := domain.WithSelectedAPIKeyGroup(c.Request.Context(), apiKey.GroupID)
		c.Request = c.Request.WithContext(selectedRPMCtx)
		if err := checkSelectedGroupRPM(selectedRPMCtx, h.billingCacheService, apiKey); err != nil {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
			return
		}
		attemptCtx := compositePoolAttemptContext(selectedRPMCtx, account)
		mapping := resolveMapping(attemptCtx, apiKey.GroupID)
		attemptBody := mappedBody(mapping.Mapped, mapping.MappedModel)
		if compositePoolAttemptPolicyApplies(c, apiKey) {
			mapping := h.gatewayService.CompositePoolAttemptChannelMapping(attemptCtx, apiKey.GroupID, reqModel)
			attemptBody = openAIModelMappedBody(body, mapping.Mapped, mapping.MappedModel, h.gatewayService.ReplaceModelInBody)
		}

		forwardErr := func() error {
			if selection.Acquired && selection.ReleaseFunc != nil {
				defer selection.ReleaseFunc()
			}
			dispatch.record(c, h.gatewayService, account.ID)
			return h.gatewayService.ForwardResponsesInputTokens(attemptCtx, c, account, attemptBody)
		}()
		if forwardErr == nil || h.handleOpenAIDispatchStop(c, forwardErr, false, false) {
			return
		}

		var failoverErr *domain.UpstreamFailoverError
		if !errors.As(forwardErr, &failoverErr) || (failoverErr.ShouldRetryNextAccount() && !failoverErr.IsOpenAIOAuthGatewayRateLimit()) {
			reqLog.Error("openai_input_tokens.forward_failed", zap.Int64("account_id", account.ID), zap.Error(forwardErr))
			return
		}
		if !failoverErr.ShouldRetryNextAccount() {
			h.handleFailoverExhausted(c, failoverErr, false)
			return
		}
		addFailedAccountID(&failedAccountIDs, account.ID)
		lastFailoverErr = failoverErr
		if switchCount >= h.maxAccountSwitches {
			h.handleFailoverExhausted(c, failoverErr, false)
			return
		}
		switchCount++
		reqLog.Warn("openai_input_tokens.account_rate_limit_switching",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
	}
}

// GrokCountTokens handles Anthropic-compatible count_tokens requests locally.
// The route middleware already authenticates the API key and resolves the
// group; this handler intentionally does not select an account or check billing.
func (h *OpenAIGatewayHandler) GrokCountTokens(c *gin.Context) {
	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			h.anthropicErrorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		if handleRequestBodyReadError(c, err) {
			return
		}
		status, message := requestBodyReadFailure(requestLogger(c, "handler.request_body"), c.Request, err)
		h.anthropicErrorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}
	h.concurrencyHelper.SetPriorityAdmissionPendingBytes(c, int64(len(body)))
	priorityAdmissionEnabled := priorityAdmissionActiveForRequest(c, h.concurrencyHelper)
	reqLog := requestLogger(c, "handler.openai_gateway.grok_count_tokens")

	bodyRef := gatewayprotocol.NewRequestBodyRef(body)
	parsedReq, err := gatewayprotocol.ParseGatewayRequest(bodyRef, domain.PlatformAnthropic)
	if err != nil {
		logRequestBodyParseFailure(reqLog, body, err)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	if parsedReq.Model == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if priorityAdmissionEnabled {
		subject, ok := middleware2.GetAuthSubjectFromContext(c)
		if !ok {
			h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
			return
		}
		streamStarted := false
		userRelease, acquireErr := h.concurrencyHelper.AcquireUserSlotWithWait(c, subject.UserID, subject.Concurrency, false, &streamStarted)
		if acquireErr != nil {
			if shouldLogConcurrencyAcquireError(acquireErr) {
				reqLog.Warn("grok_count_tokens.user_slot_acquire_failed", zap.Error(acquireErr))
			}
			status, errType, code, message := concurrencyErrorResponseWithCode(acquireErr, "user")
			h.anthropicErrorResponseWithCode(c, status, errType, code, message)
			return
		}
		userRelease = wrapReleaseOnDone(c.Request.Context(), userRelease)
		if userRelease != nil {
			defer userRelease()
		}
	}

	estimated, err := gatewaycore.EstimateGrokCountTokens(parsedReq.Body.Bytes())
	if err != nil {
		reqLog.Warn("grok_count_tokens.local_estimate_failed", zap.Error(err))
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	setOpsRequestContext(c, parsedReq.Model, false)
	setOpsEndpointContext(c, "", int16(domain.RequestTypeFromLegacy(false, false)))
	c.JSON(http.StatusOK, gin.H{"input_tokens": estimated})
}

// CountTokens handles Anthropic-compatible POST /v1/messages/count_tokens for OpenAI groups.
// It validates billing and routes to an OpenAI token-count bridge without
// recording usage. User/account admission is applied only when enabled.
func (h *OpenAIGatewayHandler) CountTokens(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.count_tokens",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	if !middleware2.FilterAPIKeyRoutingGroups(c, apiKey, func(group *domain.Group) bool {
		return group == nil || group.AllowMessagesDispatch
	}) {
		h.anthropicErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group does not allow /v1/messages dispatch")
		return
	}

	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	body, err := readLenientJSONRequestBodyWithPrealloc(c.Request, h.cfg)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			h.anthropicErrorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		if handleRequestBodyReadError(c, err) {
			return
		}
		status, message := requestBodyReadFailure(requestLogger(c, "handler.request_body"), c.Request, err)
		h.anthropicErrorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}
	h.concurrencyHelper.SetPriorityAdmissionPendingBytes(c, int64(len(body)))
	priorityAdmissionEnabled := priorityAdmissionActiveForRequest(c, h.concurrencyHelper)

	bodyRef := gatewayprotocol.NewRequestBodyRef(body)
	parsedReq, err := gatewayprotocol.ParseGatewayRequest(bodyRef, domain.PlatformAnthropic)
	if err != nil {
		logRequestBodyParseFailure(reqLog, body, err)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	body = parsedReq.Body.Bytes()
	if parsedReq.Model == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	reqModel := parsedReq.Model
	ensureCompositeTargetPlatform(c, apiKey, reqModel)
	if !compositeTargetPlatformAllowed(c, apiKey, reqModel,
		domain.PlatformOpenAI,
		domain.PlatformKimi, domain.PlatformZhipu, domain.PlatformDeepseek, domain.PlatformMiniMax,
		domain.PlatformOpenCodeGo, domain.PlatformCommandCode, domain.PlatformCline, domain.PlatformOllamaCloud,
	) {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by this OpenAI-compatible endpoint for composite groups")
		return
	}
	routingModel := domain.NormalizeOpenAICompatRequestedModel(reqModel)
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", parsedReq.Stream))

	setOpsRequestContext(c, reqModel, false)
	setOpsEndpointContext(c, "", int16(domain.RequestTypeFromLegacy(false, false)))
	var streamStarted bool
	if priorityAdmissionEnabled {
		userRelease, acquireErr := h.concurrencyHelper.AcquireUserSlotWithWait(c, subject.UserID, subject.Concurrency, false, &streamStarted)
		if acquireErr != nil {
			if shouldLogConcurrencyAcquireError(acquireErr) {
				reqLog.Warn("openai_count_tokens.user_slot_acquire_failed", zap.Error(acquireErr))
			}
			status, errType, code, message := concurrencyErrorResponseWithCode(acquireErr, "user")
			h.anthropicErrorResponseWithCode(c, status, errType, code, message)
			return
		}
		userRelease = wrapReleaseOnDone(c.Request.Context(), userRelease)
		if userRelease != nil {
			defer userRelease()
		}
	}

	resolveMapping := h.groupChannelMappings(reqModel)
	mappedBodyForMessages := newOpenAIModelMappedBodyCache(body, h.gatewayService.ReplaceModelInBody)

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	billingCtx := withDeferredGroupRPM(c, apiKey)
	if err := h.billingCacheService.CheckBillingEligibility(billingCtx, apiKey.User, apiKey, apiKey.Group, subscription, gatewaycore.QuotaPlatform(billingCtx, apiKey)); err != nil {
		reqLog.Info("openai_count_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.anthropicErrorResponse(c, status, code, message)
		return
	}

	sessionHash := h.gatewayService.GenerateSessionHashForRequest(c, apiKey.GroupID, body)
	defer h.gatewayService.ReleaseOpenAIContentSessionRequest(c.Request.Context(), apiKey.GroupID, sessionHash)
	currentRoutingModel := routingModel
	var defaultMappedModel string
	requestPlatform := openAICompatibleRequestPlatform(c.Request.Context(), apiKey)
	var failedAccountIDs map[int64]struct{}
	var lastFailoverErr *domain.UpstreamFailoverError
	switchCount := 0
	var dispatch openAIAccountDispatch

	for {
		requestStart := time.Now()
		selection, _, selectErr := gatewaycore.SelectOpenAIAccountByGroup(c.Request.Context(), apiKey.GroupID,
			func(attempt context.Context, id *int64, group *domain.Group) (*appscheduler.AccountSelectionResult, domain.OpenAIAccountScheduleDecision, error) {
				candidate := *apiKey
				if group != nil {
					candidate.Group, candidate.GroupID = group, id
				}
				defaultMappedModel = resolveOpenAIMessagesDispatchMappedModelForContext(c, &candidate, reqModel)
				currentRoutingModel = routingModel
				if defaultMappedModel != "" {
					currentRoutingModel = defaultMappedModel
				} else if mapping := resolveMapping(attempt, id); mapping.Mapped {
					currentRoutingModel = domain.NormalizeOpenAICompatRequestedModel(mapping.MappedModel)
				}
				return h.gatewayService.SelectAccountWithSchedulerForCapability(attempt, id, "", sessionHash,
					currentRoutingModel, failedAccountIDs, openaiws.OpenAIUpstreamTransportAny,
					domain.OpenAIEndpointCapabilityChatCompletions, false, false, false, requestPlatform)
			})
		ops.SetOpsLatencyMs(c, ops.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())
		if selectErr != nil || selection == nil || selection.Account == nil {
			if priorityAdmissionEnabled && errors.Is(selectErr, appscheduler.ErrPriorityAdmissionUnavailable) {
				reqLog.Warn("openai_count_tokens.priority_admission_unavailable", zap.Error(selectErr))
				status, errType, code, message := concurrencyErrorResponseWithCode(selectErr, "account")
				h.anthropicErrorResponseWithCode(c, status, errType, code, message)
				return
			}
			if lastFailoverErr != nil {
				h.handleAnthropicFailoverExhausted(c, lastFailoverErr, false)
				return
			}
			if selectErr != nil {
				reqLog.Warn("openai_count_tokens.account_select_failed", zap.Error(openAICompatibleSelectionErrorForLog(selectErr, requestPlatform)))
			}
			errorpolicy.BindErrorPassthroughService(c, h.errorPassthroughService)
			cls := classifySelectionError(c, c.Request.Context(), h.gatewayService, apiKey, currentRoutingModel, reqModel, openAICompatibleRequestPlatform(c.Request.Context(), apiKey), selectErr)
			cls = customizeCompositeNoAccountResponse(c, apiKey, selectErr, cls)
			if !cls.ModelNotFound {
				if selectErr != nil {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, selectErr)
				} else {
					markOpsRoutingCapacityLimited(c)
				}
			}
			h.anthropicErrorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}

		account := selection.Account
		setOpsSelectedAccount(c, account.ID, account.Platform)
		attemptCtx := compositePoolAttemptContext(domain.WithSelectedAPIKeyGroup(c.Request.Context(), apiKey.GroupID), account)
		mapping := resolveMapping(attemptCtx, apiKey.GroupID)
		attemptBody := mappedBodyForMessages(mapping.Mapped, mapping.MappedModel)
		if compositePoolAttemptPolicyApplies(c, apiKey) {
			mapping := h.gatewayService.CompositePoolAttemptChannelMapping(attemptCtx, apiKey.GroupID, reqModel)
			attemptBody = openAIModelMappedBody(body, mapping.Mapped, mapping.MappedModel, h.gatewayService.ReplaceModelInBody)
		}

		var accountRelease func()
		if priorityAdmissionEnabled {
			waitedForAccount := !selection.Acquired
			accountRelease, err = acquireAccountSelectionSlot(c, h.concurrencyHelper, selection, false, &streamStarted, reqLog, h.gatewayService, apiKey.GroupID, sessionHash)
			if err != nil {
				if errors.Is(err, gatewaycore.ErrAccountSchedulingChanged) {
					addFailedAccountID(&failedAccountIDs, account.ID)
					continue
				}
				if shouldLogConcurrencyAcquireError(err) {
					reqLog.Warn("openai_count_tokens.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				}
				status, errType, code, message := concurrencyErrorResponseWithCode(err, "account")
				h.anthropicErrorResponseWithCode(c, status, errType, code, message)
				return
			}
			if waitedForAccount {
				if bindErr := h.gatewayService.BindStickySession(c.Request.Context(), apiKey.GroupID, sessionHash, account.ID); bindErr != nil {
					reqLog.Warn("openai_count_tokens.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(bindErr))
				}
			}
		} else if selection.Acquired {
			accountRelease = selection.ReleaseFunc
		}
		selectedRPMCtx := domain.WithSelectedAPIKeyGroup(c.Request.Context(), apiKey.GroupID)
		c.Request = c.Request.WithContext(selectedRPMCtx)
		if err := checkSelectedGroupRPM(selectedRPMCtx, h.billingCacheService, apiKey); err != nil {
			if accountRelease != nil {
				accountRelease()
			}
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.anthropicErrorResponse(c, status, code, message)
			return
		}
		forwardErr := func() error {
			if accountRelease != nil {
				defer accountRelease()
			}
			dispatch.record(c, h.gatewayService, account.ID)
			return h.gatewayService.ForwardCountTokensAsAnthropic(attemptCtx, c, account, attemptBody, defaultMappedModel)
		}()
		if forwardErr == nil || h.handleOpenAIDispatchStop(c, forwardErr, false, true) {
			return
		}

		var failoverErr *domain.UpstreamFailoverError
		if !errors.As(forwardErr, &failoverErr) {
			reqLog.Error("openai_count_tokens.forward_failed", zap.Int64("account_id", account.ID), zap.Error(forwardErr))
			return
		}
		if failoverErr.ShouldReportAccountScheduleFailure() {
			h.gatewayService.ReportOpenAIAccountScheduleResult(account.ID, account.GetMappedModel(currentRoutingModel), false, nil)
		}
		if !failoverErr.ShouldRetryNextAccount() {
			h.handleAnthropicFailoverExhausted(c, failoverErr, false)
			return
		}
		addFailedAccountID(&failedAccountIDs, account.ID)
		lastFailoverErr = failoverErr
		if switchCount >= h.maxAccountSwitches {
			h.handleAnthropicFailoverExhausted(c, failoverErr, false)
			return
		}
		switchCount++
		reqLog.Warn("openai_count_tokens.upstream_failover_switching",
			zap.Int64("account_id", account.ID),
			zap.Int("upstream_status", failoverErr.StatusCode),
			zap.Int("switch_count", switchCount),
		)
	}
}
