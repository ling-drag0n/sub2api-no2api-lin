package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	grokupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/grok"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openaitiming"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/upstreamerror"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func (s *OpenAIGatewayService) openAIWSHTTPBridgeEnabled() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled
}

func (s *OpenAIGatewayService) openAIWSHTTPBridgeThresholdBytes() int64 {
	if s == nil || s.cfg == nil {
		return openaiws.OpenAIWSHTTPBridgeThresholdBytesDefault
	}
	if s.cfg.Gateway.OpenAIWS.WSMaxRequestBytes > 0 {
		return s.cfg.Gateway.OpenAIWS.WSMaxRequestBytes
	}
	if s.cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes <= 0 {
		return openaiws.OpenAIWSHTTPBridgeThresholdBytesDefault
	}
	return s.cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes
}

// openAIWSHTTPBridgeThresholdBytesForAccount resolves the outbound request
// budget. OAuth uses the official fixed 128 MiB budget. API-key accounts may
// use the operator-configured Cloudflare-safe budget.
func (s *OpenAIGatewayService) openAIWSHTTPBridgeThresholdBytesForAccount(account *domain.Account) int64 {
	threshold, _ := s.openAIWSHTTPBridgeThreshold(account)
	return threshold
}

// openAIWSHTTPBridgeLocalThresholdBytesForAccount is the node-local budget
// before any upstream-announced handshake limit is considered.
func (s *OpenAIGatewayService) openAIWSHTTPBridgeLocalThresholdBytesForAccount(account *domain.Account) int64 {
	if account != nil && account.IsOpenAIOAuth() {
		return openaiws.OpenAIWSOAuthRequestBudgetBytes
	}
	if s == nil {
		return openaiws.OpenAIWSHTTPBridgeThresholdBytesDefault
	}
	if account != nil && account.IsOpenAIApiKey() && s.cfg != nil {
		if configured := s.cfg.Gateway.OpenAIWS.APIKeyWSMaxRequestBytes; configured > 0 {
			return configured
		}
		if legacy := s.cfg.Gateway.OpenAIWS.WSMaxRequestBytes; legacy > 0 {
			return legacy
		}
	}
	return s.openAIWSHTTPBridgeThresholdBytes()
}

func (s *OpenAIGatewayService) shouldBridgeOpenAIWSHTTP(account *domain.Account, payload []byte, previousResponseID string) bool {
	if account != nil && account.Platform == domain.PlatformGrok {
		return true
	}
	if strings.TrimSpace(previousResponseID) != "" {
		return false
	}
	return s.shouldRouteOpenAIWSHTTPPayloadForAccount(account, payload) && openaiws.OpenAIWSHTTPFullInputBody(payload)
}

func (s *OpenAIGatewayService) shouldBridgeOpenAIWSPassthroughFirstMessage(account *domain.Account, payload []byte) bool {
	if account != nil && account.Platform == domain.PlatformGrok {
		return true
	}
	if !s.shouldRouteOpenAIWSHTTPPayloadForAccount(account, payload) {
		return false
	}
	if !json.Valid(payload) {
		return false
	}

	i := openaiws.SkipOpenAIWSJSONSpace(payload, 0)
	if i >= len(payload) || payload[i] != '{' {
		return false
	}
	i++
	eventType := "response.create"
	previousResponseID := ""
	typeSeen, previousResponseIDSeen := false, false
	for {
		i = openaiws.SkipOpenAIWSJSONSpace(payload, i)
		if i >= len(payload) || payload[i] == '}' {
			break
		}
		keyStart := i
		keyEnd := openaiws.ScanOpenAIWSJSONString(payload, keyStart)
		i = openaiws.SkipOpenAIWSJSONSpace(payload, keyEnd)
		if i >= len(payload) || payload[i] != ':' {
			return false
		}
		i = openaiws.SkipOpenAIWSJSONSpace(payload, i+1)
		valueStart := i
		i = openaiws.SkipOpenAIWSJSONValue(payload, i)

		key := ""
		if keyEnd-keyStart <= 128 {
			_ = json.Unmarshal(payload[keyStart:keyEnd], &key)
		}
		switch key {
		case "type":
			if typeSeen {
				return false
			}
			typeSeen = true
			var value *string
			if err := json.Unmarshal(payload[valueStart:i], &value); err != nil {
				return false
			}
			if value == nil || strings.TrimSpace(*value) == "" {
				eventType = "response.create"
			} else {
				eventType = strings.TrimSpace(*value)
			}
		case "previous_response_id":
			if previousResponseIDSeen {
				return false
			}
			previousResponseIDSeen = true
			var value *string
			if err := json.Unmarshal(payload[valueStart:i], &value); err != nil {
				return false
			}
			if value != nil {
				previousResponseID = strings.TrimSpace(*value)
			}
		}
		i = openaiws.SkipOpenAIWSJSONSpace(payload, i)
		if i < len(payload) && payload[i] == ',' {
			i++
		}
	}
	return eventType == "response.create" && previousResponseID == "" && openaiws.OpenAIWSHTTPFullInputBody(payload)
}

type openAIWSToolCallReplayCollector struct {
	items        []json.RawMessage
	seen         map[string]struct{}
	allItems     []json.RawMessage
	allSeen      map[string]int
	allBytes     int
	done         map[int]int
	coverage     openAIWSOutputCoverage
	allTruncated bool
	allOnly      bool // A full-history retry does not need a second copy of tool calls.
	budget       *openAIWSBridgeHistoryBudget
	disabled     bool
	toolOverflow bool
}

func (c *openAIWSToolCallReplayCollector) AddEvent(eventType string, message []byte) {
	if c.disabled || c.toolOverflow {
		return
	}
	view := gatewayprotocol.RequestJSONReadOnlyString(message)
	switch strings.TrimSpace(eventType) {
	case "response.output_item.done":
		item := gjson.Get(view, "item")
		c.addItem(item)
		before := len(c.allItems)
		pos := c.addAllItem(item, false)
		if index, ok := openAIMessageEventIndex(message); ok && pos == before {
			if c.done == nil {
				c.done = make(map[int]int)
			}
			c.done[index] = pos
		}
	case "response.completed", "response.done":
		c.finishOutput(gjson.Get(view, "response.output"))
	default:
		if !c.allTruncated && !c.coverage.track(eventType, message) {
			c.allTruncated = true
		}
	}
}

func (c *openAIWSToolCallReplayCollector) finishOutput(output gjson.Result) {
	// 仅在收到过 done 时才需要恢复终态顺序。重复 ID 不得挤掉其他项目。
	var ordered []json.RawMessage
	if output.IsArray() {
		seen := make([]bool, len(c.allItems))
		output.ForEach(func(i, item gjson.Result) bool {
			c.addItem(item)
			pos := c.addAllItem(item, true)
			if len(seen) != 0 && pos >= 0 {
				if pos == len(seen) {
					// 稀疏快照只补缺失的索引，不覆盖已有 done 的位置。
					index := int(i.Int())
					if _, exists := c.done[index]; c.done != nil && !exists {
						c.done[index] = pos
					}
					seen = append(seen, false)
				}
				if !seen[pos] {
					seen[pos] = true
					ordered = append(ordered, c.allItems[pos])
				}
			}
			return !c.toolOverflow
		})
	}
	if len(ordered) == len(c.allItems) {
		c.allItems, c.done = ordered, nil
	}
	c.allTruncated = c.allTruncated || !c.coverage.coveredBy(c.allItems, c.done)
	c.allItems = orderedReplayItems(c.allItems, c.done)
	c.allSeen, c.done = nil, nil
}

func (c *openAIWSToolCallReplayCollector) Items() []json.RawMessage {
	if c.allTruncated || len(c.items) == 0 {
		return slices.Clone(c.items)
	}
	// 工具子序列也从终态取参数。独立的工具副本只在全量历史超限时兜底。
	if len(c.items) == len(c.allItems) {
		return c.AllItems()
	}
	items := make([]json.RawMessage, 0, len(c.items))
	for _, raw := range c.allItems {
		if gatewayprotocol.IsCodexToolCallContextItemType(gjson.GetBytes(raw, "type").Str) {
			items = append(items, raw)
		}
	}
	return items
}

// ReplayComplete reports whether the selected replay sequence covers all outputs.
func (c *openAIWSToolCallReplayCollector) ReplayComplete() bool {
	return c != nil && !c.disabled && !c.toolOverflow && !c.allTruncated && (c.allOnly || len(c.allItems) == len(c.items))
}

func (c *openAIWSToolCallReplayCollector) AllItems() []json.RawMessage {
	if c == nil || c.allTruncated {
		return nil
	}
	return slices.Clone(c.allItems)
}

func openAIWSReplayItemKey(item gjson.Result) string {
	if id := strings.TrimSpace(item.Get("id").Str); id != "" {
		return id
	}
	if call := strings.TrimSpace(item.Get("call_id").Str); call != "" {
		return call
	}
	return strings.TrimSpace(item.Raw)
}

func (c *openAIWSToolCallReplayCollector) addAllItem(item gjson.Result, terminal bool) int {
	if c.allTruncated || !item.IsObject() || strings.TrimSpace(item.Get("type").Str) == "" {
		return -1
	}
	key := openAIWSReplayItemKey(item)
	pos, exists := c.allSeen[key]
	raw := item.Raw
	delta := len(raw)
	if exists {
		if !terminal || !completedBridgeItem(item) || gatewayprotocol.RequestJSONReadOnlyString(c.allItems[pos]) == raw {
			return pos
		}
		delta -= len(c.allItems[pos])
	}
	cost := int64(delta)
	if !exists {
		cost += int64(len(key) + openAIWSBridgeHistoryItemOverhead)
	}
	if (!exists && len(c.allItems) >= openaiws.OpenAIWSAccountFailoverReplayMaxItems) ||
		c.allBytes+delta > openaiws.OpenAIWSAccountFailoverReplayMaxBytes ||
		(c.budget != nil && cost > 0 && !c.budget.reserve(cost)) {
		c.allTruncated = true
		c.allItems, c.allSeen = nil, nil
		return -1
	}
	if c.budget != nil && cost < 0 {
		c.budget.release(-cost)
	}
	if !exists {
		if c.allSeen == nil {
			c.allSeen = make(map[string]int)
		}
		pos = len(c.allItems)
		c.allSeen[strings.Clone(key)] = pos
		c.allItems = append(c.allItems, nil)
	}
	c.allItems[pos] = json.RawMessage(raw)
	c.allBytes += delta
	return pos
}

func (c *openAIWSToolCallReplayCollector) addItem(item gjson.Result) {
	if c.allOnly || !item.Exists() || item.Type != gjson.JSON {
		return
	}
	raw := strings.TrimSpace(item.Raw)
	if raw == "" || !strings.HasPrefix(raw, "{") {
		return
	}
	if !gatewayprotocol.IsCodexToolCallContextItemType(item.Get("type").String()) {
		return
	}
	key := strings.TrimSpace(item.Get("id").String())
	if key == "" {
		key = strings.TrimSpace(item.Get("call_id").String())
	}
	if key == "" {
		key = raw
	}
	if _, ok := c.seen[key]; ok {
		return
	}
	if c.budget != nil && !c.budget.reserve(int64(len(raw)+len(key)+openAIWSBridgeHistoryItemOverhead)) {
		c.toolOverflow = true
		c.items, c.seen = nil, nil
		return
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	c.seen[strings.Clone(key)] = struct{}{}
	c.items = append(c.items, json.RawMessage(raw))
}

func (s *OpenAIGatewayService) proxyOpenAIWSHTTPBridgeTurn(
	ctx context.Context,
	c *gin.Context,
	account *domain.Account,
	token string,
	payload []byte,
	payloadBytes int,
	originalModel string,
	imageBillingModel string,
	imageSizeTier string,
	imageInputSize string,
	grokCacheIdentity string,
	turn int,
	writeClientMessage func([]byte) error,
) (*domain.OpenAIForwardResult, error) {
	fingerprintIDs := resolveCodexFingerprintIDsFromGinContext(account, c)
	if turn > 1 {
		fingerprintIDs = nextCodexFingerprintTurn(fingerprintIDs)
	}
	return s.proxyOpenAIWSHTTPBridgeTurnWithFingerprint(
		ctx, c, account, token, payload, payloadBytes, originalModel,
		imageBillingModel, imageSizeTier, imageInputSize, grokCacheIdentity, turn,
		fingerprintIDs, nil, "", writeClientMessage,
	)
}

func (s *OpenAIGatewayService) proxyOpenAIWSHTTPBridgeTurnWithFingerprint(
	ctx context.Context,
	c *gin.Context,
	account *domain.Account,
	token string,
	payload []byte,
	payloadBytes int,
	originalModel string,
	imageBillingModel string,
	imageSizeTier string,
	imageInputSize string,
	grokCacheIdentity string,
	turn int,
	fingerprintIDs *codexFingerprintIDs,
	replayCollector *openAIWSToolCallReplayCollector,
	storedParent string,
	writeClientMessage func([]byte) error,
) (*domain.OpenAIForwardResult, error) {
	if s == nil {
		return nil, errors.New("service is nil")
	}
	if s.httpUpstream == nil {
		return nil, errors.New("openai http upstream is nil")
	}
	if account == nil {
		return nil, errors.New("account is nil")
	}
	if writeClientMessage == nil {
		return nil, errors.New("client websocket writer is nil")
	}
	visibleOutputTTFT := s.useOpenAIVisibleOutputTTFT(ctx)
	var lineage *openAIInvalidEncryptedTurnTracker
	if account.IsOpenAI() {
		lineage = &openAIInvalidEncryptedTurnTracker{service: s, c: c, account: account, scopeBody: payload}
		payload = s.stripKnownInvalidEncrypted(c, account, payload, openaiws.InvalidEncryptedScope{})
		defer lineage.flush()
	}
	responseModelObserver := &gatewayprotocol.UpstreamResponseModelObserver{}
	timingCollector := &openaitiming.Collector{}

	// SIWC 只能使用本地合并后的历史，不转发客户端的父响应指针。
	if account.IsOpenAISIWC() {
		prepared, planErr := prepareSIWCHTTPRequest(c, account, payload, siwcTransportHTTPBridge)
		if planErr != nil {
			_ = writeClientMessage(openaiws.BuildOpenAIWSHTTPBridgeErrorEvent(http.StatusBadRequest, planErr.Error()))
			return nil, planErr
		}
		payload = prepared
	}
	body, err := openaiws.PrepareOpenAIWSHTTPBridgeSessionBody(payload, storedParent)
	if err != nil {
		return nil, fmt.Errorf("prepare http bridge body: %w", err)
	}
	lite := account.Platform != domain.PlatformGrok && isOpenAIResponsesLiteWebSocketPayload(payload)
	if lite {
		liteBody, liteChanged, liteErr := normalizeOpenAIResponsesLitePayloadForAccount(body, account)
		if liteErr != nil {
			return nil, fmt.Errorf("normalize responses Lite payload: %w", liteErr)
		}
		if liteChanged {
			body = liteBody
		}
	}

	if account.IsOpenAIOAuth() && !account.IsOpenAISIWC() {
		headerLite := c != nil && c.Request != nil && isOpenAIResponsesLiteHeader(c.GetHeader(gatewayprotocol.ResponsesLiteHeader))
		body, _, err = normalizeOpenAIOAuthReplayHistoryForAccount(body, account, false, lite || headerLite)
		if err != nil {
			return nil, fmt.Errorf("normalize HTTP bridge replay: %w", err)
		}
	}
	modelCtx := withOpenAIOAuthGatewayTurnKey(ctx, turn)
	if account.Platform == domain.PlatformGrok {
		modelCtx = withGrokTeamRateLimitModel(ctx, openaiws.ResolveGrokWSUpstreamModel(account, body, originalModel))
	}
	upstreamCtx, releaseUpstreamCtx := detachOpenAIUpstreamContext(modelCtx, account)
	var upstreamReq *http.Request
	if account.Platform == domain.PlatformGrok {
		upstreamModel := openaiws.ResolveGrokWSUpstreamModel(account, body, originalModel)
		grokIntentSourceBody := body
		body, err = gatewayprotocol.PatchGrokResponsesBody(body, upstreamModel)
		if err != nil {
			releaseUpstreamCtx()
			return nil, err
		}
		grokMixedCacheIntent := inspectGrokFreeToolCacheIntent(body)
		body, err = applyGrokResponsesCacheIdentityWithIntent(body, hasGrokResponsesToolIntent(grokIntentSourceBody), grokCacheIdentity, account.IsGrokOAuth())
		if err != nil {
			releaseUpstreamCtx()
			return nil, fmt.Errorf("apply grok prompt cache identity: %w", err)
		}
		body, err = applyGrokFreeRequestToolCacheRouteWithIntent(c, body, grokMixedCacheIntent, account, grokCacheIdentity)
		if err != nil {
			releaseUpstreamCtx()
			return nil, fmt.Errorf("apply grok Free function-tool cache route: %w", err)
		}
		upstreamReq, err = buildGrokResponsesRequest(upstreamCtx, c, account, body, token, grokCacheIdentity, s.cfg)
	} else {
		upstreamReq, err = s.buildUpstreamRequestOpenAIPassthroughWithFingerprint(upstreamCtx, c, account, body, token, fingerprintIDs)
	}
	releaseUpstreamCtx()
	if err != nil {
		return nil, err
	}
	if lite {
		upstreamReq.Header.Set(gatewayprotocol.ResponsesLiteHeader, "true")
	}
	// The passthrough builder already stripped the mapped Lite body marker.
	stripMappedGPT55LiteHeader(upstreamReq, account, body)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	if c != nil {
		c.Set("openai_passthrough", true)
		c.Set("openai_ws_http_bridge", true)
	}

	turnStart := time.Now()
	if lineage != nil {
		lineage.payload = body
	}
	resp, err := s.doAccountHTTPUpstream(upstreamReq, proxyURL, account)
	if err != nil {
		if limited := openAIOAuthGatewayRateLimitFailover(err); limited != nil {
			return nil, limited
		}
		if turn == 1 {
			return nil, s.handleOpenAIUpstreamTransportError(modelCtx, c, account, err, true)
		}
		safeErr := upstreamerror.SanitizeUpstreamErrorMessage(err.Error())
		_ = writeClientMessage(openaiws.BuildOpenAIWSHTTPBridgeErrorEvent(http.StatusBadGateway, gatewayprotocol.OpenAIGenericUpstreamFailureClientMessage))
		return nil, fmt.Errorf("upstream http bridge request failed: %s", safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		const limit = openaiws.OpenAIWSHTTPBridgeErrorBodyLimitBytes
		respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		complete := readErr == nil && len(respBody) <= limit
		respBody = respBody[:min(len(respBody), limit)]
		lineage.observe(respBody)
		if denied := openAIWorkspaceIPFailure(account, resp.StatusCode, resp.Header, respBody); denied != nil {
			return nil, denied
		}
		if complete {
			if rejection := s.observeSIWCRejection(c, account, resp.StatusCode, respBody); rejection != nil {
				learnSIWCCapabilityEvidence(c, account, rejection.evidence)
				if failover := siwcFailover(c, rejection); failover != nil {
					return nil, failover
				}
				_ = writeClientMessage(rejection.clientEvent(nil))
				return nil, rejection
			}
		}
		markOpenAICyberPolicyEvent(c, respBody, resp.StatusCode, nil)
		safety := GetOpsCyberPolicy(c) != nil || gatewayprotocol.GetOpsOpenAISafety(c) != nil
		if resp.StatusCode >= 500 && openAIToolResultRetryAllowed(c, account) && openAIToolResultTransientFailure(respBody) &&
			openAICompleteToolResultRequest(body) {
			return nil, s.toolResultFailover(ctx, c, account, resp.Header, respBody, originalModel)
		}
		upstreamMsg := upstreamerror.SanitizeUpstreamErrorMessage(strings.TrimSpace(upstreamerror.InternalExtractUpstreamErrorMessage(respBody)))
		if upstreamMsg == "" {
			upstreamMsg = http.StatusText(resp.StatusCode)
		}
		shouldFailover := !safety && s.shouldFailoverOpenAIUpstreamResponse(resp.StatusCode, upstreamMsg, respBody)
		if account.Platform == domain.PlatformGrok {
			shouldFailover = s.shouldFailoverGrokUpstreamError(resp.StatusCode, respBody)
			s.handleGrokAccountUpstreamError(modelCtx, account, resp.StatusCode, resp.Header, respBody)
			if shouldFailover && (turn == 1 || resp.StatusCode == http.StatusTooManyRequests) {
				return nil, gatewayprotocol.NewOpenAIUpstreamFailoverError(resp.StatusCode, resp.Header, respBody, upstreamMsg, false)
			}
		} else if shouldFailover && (turn == 1 || resp.StatusCode == http.StatusTooManyRequests || gatewayprotocol.IsOpenAIUpstreamCapacityShedEvent(respBody)) {
			return nil, s.handleFailoverErrorResponsePassthrough(ctx, resp, c, account, body, respBody)
		}
		if !safety && account.Platform != domain.PlatformGrok && (shouldFailover || gatewayprotocol.ShouldCooldownOpenAITransientUpstreamError(resp.StatusCode, respBody)) {
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, canonicalModel)
		}
		clientMessage := upstreamMsg
		if IsOpenAIGenericUpstreamFailureBody(respBody) {
			clientMessage = gatewayprotocol.OpenAIGenericUpstreamFailureClientMessage
		}
		_ = writeClientMessage(openaiws.BuildOpenAIWSHTTPBridgeErrorEvent(resp.StatusCode, clientMessage))
		return nil, fmt.Errorf("upstream http bridge error: status=%d message=%s", resp.StatusCode, upstreamMsg)
	}
	switch account.Platform {
	case domain.PlatformGrok:
		s.updateGrokUsageFromResponse(modelCtx, account, resp.Header, resp.StatusCode)
	case domain.PlatformOpenAI:
		s.adaptOpenAIHTTP200JSONError(resp, !isEventStreamResponse(resp.Header) && openAIToolResultTurn(body))
	}

	responseID := ""
	usage := domain.OpenAIUsage{}
	imageCounter := gatewayprotocol.NewOpenAIImageOutputCounter()
	var firstTokenMs *int
	var localFirstEventTTFTMs *int
	reqStream := openaiws.OpenAIWSPayloadBoolFromRaw(body, "stream", true)
	eventCount := 0
	tokenEventCount := 0
	terminalEventCount := 0
	if replayCollector == nil {
		replayCollector = &openAIWSToolCallReplayCollector{}
	}
	firstEventType := ""
	lastEventType := ""
	upstreamTerminalEvent := ""
	sawDone := false
	wroteDownstream := false
	var delivered *openAIWSBridgeDelivery
	// 非存储型 API Key 和普通 OAuth 共享交付历史。persistent 仍按原始事件保留时钟与推理项。
	if !replayCollector.disabled && !replayCollector.allOnly && usesOpenAIWSBridgeHistory(account) &&
		(!account.IsOpenAIApiKey() || gjson.GetBytes(payload, "store").Type != gjson.True) {
		budget := replayCollector.budget
		if budget == nil {
			budget = &openAIWSBridgeHistoryBudget{}
			defer budget.reset()
		}
		delivered = &openAIWSBridgeDelivery{budget: budget}
		// 记录投影后的实际帧，而不是上游原始事件或仍在等待刷出的消息。
		write := writeClientMessage
		writeClientMessage = func(message []byte) error {
			if err := write(message); err != nil {
				return err
			}
			delivered.record(message)
			return nil
		}
	}
	writeProjectedMessage, finishMessageProjection := projectOpenAIResponsesMessageWriter(writeClientMessage)
	writeClientMessage = writeProjectedMessage
	defer func() {
		if wroteDownstream {
			_ = finishMessageProjection()
		}
	}()
	pendingClientMessages := make([][]byte, 0, 4)
	pendingClientMessageBytes := int64(0)
	capacityFailoverSuppressedLogged := false
	clientDisconnected := false
	var createdAtStamper gatewayprotocol.ResponsesCreatedAtStamper
	mappedModel := ""
	needModelReplace := false
	var mappedModelBytes []byte
	if originalModel != "" {
		mappedModel = strings.TrimSpace(gjson.GetBytes(body, "model").String())
		if mappedModel == "" {
			mappedModel = domain.NormalizeOpenAIModelForUpstream(account, account.GetMappedModel(originalModel))
		}
		needModelReplace = mappedModel != "" && mappedModel != originalModel
		if needModelReplace {
			mappedModelBytes = []byte(mappedModel)
		}
	}

	resultWithUsage := func() *domain.OpenAIForwardResult {
		if localFirstEventTTFTMs != nil &&
			(upstreamTerminalEvent == "response.completed" || upstreamTerminalEvent == "response.done") {
			firstTokenMs = localFirstEventTTFTMs
		}
		imageCount := imageCounter.Count()
		continuationResponseID := ""
		if upstreamTerminalEvent == "response.completed" || upstreamTerminalEvent == "response.done" {
			continuationResponseID = responseID
		}
		result := &domain.OpenAIForwardResult{
			RequestID: responseID,
			// The bridge uses the upstream Responses ID as the continuation
			// anchor. Keep it in ResponseID as well; the ingress loop reads that
			// field for OAuth/SIWC turns before accepting the next frame.
			ResponseID:                    continuationResponseID,
			Usage:                         usage,
			Model:                         originalModel,
			UpstreamModel:                 mappedModel,
			UpstreamResponseModel:         responseModelObserver.Model(),
			OpenAITiming:                  timingCollector.Snapshot(),
			UpstreamResponseModelConflict: responseModelObserver.Conflict(),
			ServiceTier:                   extractOpenAIServiceTierFromBody(body),
			ReasoningEffort:               gatewayprotocol.ApplyThinkingEnabledFallback(extractOpenAIReasoningEffortFromRequestBody(nil, account.IsOpenAI(), body, mappedModel, originalModel), body, mappedModel),
			Stream:                        reqStream,
			OpenAIWSMode:                  true,
			ClientProtocol:                "ws",
			UpstreamProtocol:              "http",
			UpstreamTerminalEvent:         upstreamTerminalEvent,
			ResponseHeaders:               openaiws.CloneHeader(resp.Header),
			Duration:                      time.Since(turnStart),
			FirstTokenMs:                  firstTokenMs,
		}
		if replayInput := replayCollector.Items(); len(replayInput) > 0 {
			result.WsReplayInput = replayInput
			result.WsReplayInputExists = true
		}
		result.WsAccountFailoverReplayInput = replayCollector.AllItems()
		if imageCount > 0 {
			result.ImageCount = imageCount
			result.ImageSize = imageSizeTier
			result.ImageInputSize = imageInputSize
			result.ImageOutputSizes = imageCounter.Sizes()
			result.BillingModel = imageBillingModel
		}
		return result
	}

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := appbilling.DefaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanBuf := gatewayprotocol.GetSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)
	defer gatewayprotocol.PutSSEScannerBuf64K(scanBuf)

	flushClientMessages := func(last []byte) error {
		messages := append(pendingClientMessages, last)
		pendingClientMessages = nil
		pendingClientMessageBytes = 0
		for _, message := range messages {
			if err := writeClientMessage(message); err != nil {
				if openaiws.IsOpenAIWSClientDisconnectError(err) {
					clientDisconnected = true
					closeStatus, closeReason := openaiws.SummarizeOpenAIWSReadCloseError(err)
					openaiws.LogOpenAIWSModeInfo(
						"ingress_ws_http_bridge_client_disconnected_drain account_id=%d turn=%d close_status=%s close_reason=%s",
						account.ID, turn, closeStatus,
						openaiws.TruncateOpenAIWSLogValue(closeReason, openaiws.OpenAIWSHeaderValueMaxLen),
					)
					return nil
				}
				return openaiws.WrapOpenAIWSIngressTurnError(
					"write_client", fmt.Errorf("write client websocket event: %w", err), wroteDownstream,
				)
			}
			wroteDownstream = true
		}
		return nil
	}

	var pendingLimit openAIWSPendingLimit
	defer pendingLimit.flush(ctx, s, account)
	var bareError []byte
	var bareErrorMessage, sseEventType string
	var bareErrorStatus int
	upstreamProgress := false
	canReplay := func() bool {
		return !wroteDownstream && !clientDisconnected && !upstreamProgress &&
			!usage.HasObservedTokens() && imageCounter.BillableCount() == 0
	}
	applyBareError := func() {
		lineage.observe(bareError)
		if bareErrorStatus != 0 {
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
			s.handleOpenAIAccountUpstreamError(ctx, account, bareErrorStatus, resp.Header, bareError, canonicalModel)
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := extractOpenAISSEEventLine(line); ok {
			sseEventType = name
			continue
		}
		if strings.TrimSpace(line) == "" {
			sseEventType = ""
			continue
		}
		data, ok := gatewayprotocol.ExtractOpenAISSEDataLine(line)
		if !ok {
			continue
		}
		trimmedData := strings.TrimSpace(data)
		if trimmedData == "" {
			continue
		}
		if trimmedData == "[DONE]" {
			sawDone = true
			continue
		}

		upstreamMessage := []byte(trimmedData)
		if sseEventType != "" && strings.TrimSpace(gjson.GetBytes(upstreamMessage, "type").String()) == "" {
			if patched, err := sjson.SetBytes(upstreamMessage, "type", sseEventType); err == nil {
				upstreamMessage = patched
			}
		}
		if normalized, changed := normalizeCompletedImageGenerationStatus(upstreamMessage); changed {
			upstreamMessage = normalized
		}
		eventType, eventResponseID, response := openaiws.ParseOpenAIWSEventEnvelope(upstreamMessage)
		// 与原生 WS 共用快照合并：先采集计量，再决定是否隐藏事件或重试。
		if account.IsOpenAI() {
			if !strings.HasSuffix(eventType, ".delta") && gjson.ValidBytes(upstreamMessage) &&
				gatewayprotocol.ObserveOpenAIWSUsage(upstreamMessage, eventType, openaiws.IsOpenAIWSTerminalEvent(eventType), &usage, imageCounter) {
				upstreamProgress = true
			}
			if !upstreamProgress && openAIStreamEventIsPreambleTrimmed(eventType) {
				upstreamProgress = openAIFrameHasProgress(upstreamMessage)
			}
		} else {
			if openaiws.OpenAIWSEventShouldParseUsage(eventType) {
				openaiws.ParseOpenAIWSResponseUsageFromCompletedEvent(upstreamMessage, &usage)
			}
			imageCounter.AddSSEData(upstreamMessage)
		}
		if account.IsOpenAI() && eventType == "" && openAIResponsesCapacityFailure(upstreamMessage) {
			upstreamMessage, _ = normalizeOpenAIResponsesErrorEvent(upstreamMessage)
			eventType, eventResponseID, response = openaiws.ParseOpenAIWSEventEnvelope(upstreamMessage)
		}
		terminal := openAIWSTerminalEvent(eventType, response, upstreamMessage)
		if bareError != nil {
			switch {
			case terminal == "response.completed" || terminal == "response.done":
				pendingLimit.discardOnSuccess(terminal)
				bareError = nil
			case terminal == "response.failed":
				lineage.observe(bareError)
				bareError = nil
			case eventType == "error":
			default:
				// 等真实终态，后续中间帧既不发给客户端，也不进入工具重放历史。
				continue
			}
		}
		rejection := s.siwcEventRejection(c, account, eventType, upstreamMessage)
		if rejection != nil {
			learnSIWCCapabilityEvidence(c, account, rejection.evidence)
		}
		if account.Platform == domain.PlatformOpenAI {
			if rejection == nil && (eventType == "" || eventType == "error" || eventType == "response.failed") && canReplay() &&
				!isOpenAIWorkspaceIPEvent(account, upstreamMessage) && openAIToolResultRetryAllowed(c, account) && openAIToolResultTransientFailure(upstreamMessage) &&
				openAICompleteToolResultRequest(body) {
				return nil, s.toolResultFailover(ctx, c, account, resp.Header, upstreamMessage, originalModel)
			}
			if eventType == openAIStreamKeepaliveEventType && !wroteDownstream {
				// WebSocket pings already keep the client alive.
				continue
			}
		}
		createdAtStamper.Observe(upstreamMessage, eventType)
		responseModelObserver.ObserveOpenAI(upstreamMessage, eventType)
		timingCollector.Observe(upstreamMessage, eventType)
		// 交付历史只认 response.id，顶层 id 可能只是当前事件的 ID。
		if responseID == "" && eventResponseID != "" && (delivered == nil || response.Get("id").Str != "") {
			responseID = eventResponseID
		}
		if eventType != "" {
			eventCount++
			if firstEventType == "" {
				firstEventType = eventType
			}
			lastEventType = eventType
		}
		isTokenEvent := openaiws.IsOpenAIWSTokenEvent(eventType)
		if isTokenEvent {
			tokenEventCount++
		}
		isLocalFirstEventTTFT := isOpenAILocalFirstEventType(eventType)
		if isOpenAIWSTTFTEvent(eventType, visibleOutputTTFT) &&
			(firstTokenMs == nil || isLocalFirstEventTTFT) {
			ms := int(time.Since(turnStart).Milliseconds())
			if isLocalFirstEventTTFT {
				if localFirstEventTTFTMs == nil {
					localFirstEventTTFTMs = &ms
				}
			} else if firstTokenMs == nil {
				firstTokenMs = &ms
			}
		}
		if eventType == "response.incomplete" || gatewayprotocol.IsOpenAIRefusalStreamEvent(eventType, upstreamMessage) {
			gatewayprotocol.MarkOpenAIUpstreamSafetyEvent(c, 200, upstreamMessage, "")
		}
		if eventType == "error" || eventType == "response.failed" {
			if eventType == "response.failed" {
				lineage.observe(upstreamMessage)
			}
			if isOpenAIWorkspaceIPEvent(account, upstreamMessage) {
				if canReplay() {
					return nil, newOpenAIWorkspaceIPFailure(resp.Header)
				}
				upstreamMessage = openAIWorkspaceIPClientEvent(upstreamMessage)
			} else if rejection != nil {
				if canReplay() {
					if failover := siwcFailover(c, rejection); failover != nil {
						upstreamTerminalEvent = eventType
						return resultWithUsage(), failover
					}
				}
				if !clientDisconnected {
					_ = writeClientMessage(rejection.clientEvent(upstreamMessage))
				}
				upstreamTerminalEvent = eventType
				return resultWithUsage(), rejection
			}
			markOpenAICyberPolicyEvent(c, upstreamMessage, http.StatusOK, &usage)
		}

		failurePayload := upstreamMessage
		if needModelReplace && len(mappedModelBytes) > 0 && openaiws.OpenAIWSEventMayContainModel(eventType) && strings.Contains(trimmedData, mappedModel) {
			upstreamMessage = openaiws.ReplaceOpenAIWSMessageModel(upstreamMessage, mappedModel, originalModel)
		}
		if s.toolCorrector != nil && openaiws.OpenAIWSEventMayContainToolCalls(eventType) && openaiws.OpenAIWSMessageLikelyContainsToolCalls(upstreamMessage) {
			if corrected, changed := s.toolCorrector.CorrectToolCallsInSSEBytes(upstreamMessage); changed {
				upstreamMessage = corrected
			}
		}
		if stamped, changed := createdAtStamper.Stamp(upstreamMessage, eventType); changed {
			upstreamMessage = stamped
		}
		if delivered == nil {
			replayCollector.AddEvent(eventType, upstreamMessage)
		}

		// 终态已收到；切号或下写失败都不能丢失额度信号。
		if terminal == "response.failed" {
			pendingLimit.observe(ctx, s, account, canonicalOpenAIAccountSchedulingModel(account, originalModel), resp.Header, failurePayload)
		}
		var upstreamEventErr error
		if eventType == "error" || eventType == "response.failed" {
			errMessage := extractOpenAISSEErrorMessage(upstreamMessage)
			if errMessage == "" {
				errMessage = "upstream error event"
			}
			statusCode := OpenAIStreamFailureStatus(upstreamMessage, errMessage)
			shouldFailover := openAIResponseFailureShouldFailover(upstreamMessage, errMessage)
			if eventType == "error" {
				errCodeRaw, errTypeRaw, _ := openaiws.ParseOpenAIWSErrorEventFields(upstreamMessage)
				if account.IsOpenAI() {
					statusCode = openAIWSFailureHTTPStatus(upstreamMessage, errCodeRaw, errTypeRaw)
					shouldFailover = shouldFailover && !openAIStreamBareQuotaErrorEvent(upstreamMessage)
				} else {
					statusCode = openaiws.OpenAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
				}
			}
			requestScopedCapacity := gatewayprotocol.IsOpenAIUpstreamCapacityShedEvent(upstreamMessage)
			if account.Platform == domain.PlatformGrok && eventType == "error" {
				// SSE error events do not carry an HTTP status. The local status
				// mapper therefore defaults unknown xAI codes (for example
				// new_sensitive) to 502; classify the body as a request-scoped
				// 403 before applying status-based failover or account state.
				if grokupstream.IsGrokContentPolicyRejection(http.StatusForbidden, upstreamMessage) {
					shouldFailover = false
				} else {
					shouldFailover = s.shouldFailoverGrokUpstreamError(statusCode, upstreamMessage)
					s.handleGrokAccountUpstreamError(modelCtx, account, statusCode, resp.Header, upstreamMessage)
				}
			}
			canRetryTurn := turn == 1 || statusCode == http.StatusTooManyRequests ||
				(account.Platform == domain.PlatformOpenAI && requestScopedCapacity)
			failover := canReplay() && shouldFailover && canRetryTurn
			if wroteDownstream && requestScopedCapacity && !capacityFailoverSuppressedLogged {
				logOpenAICapacityFailoverSuppressed(ctx, account, "ws_http_bridge", resp.Header.Get("x-request-id"), eventType)
				capacityFailoverSuppressedLogged = true
			}
			if eventType == "error" && account.IsOpenAI() {
				// 裸错不代表本轮已结束。未切号时，等上游终态再决定是否记账号异常。
				bareError, bareErrorMessage, bareErrorStatus = upstreamMessage, errMessage, 0
				if statusCode == http.StatusTooManyRequests && !requestScopedCapacity {
					pendingLimit.add(canonicalOpenAIAccountSchedulingModel(account, originalModel), resp.Header, failurePayload)
				} else if shouldFailover && !requestScopedCapacity {
					bareErrorStatus = statusCode
					if transient := openaiws.OpenAIWSPayloadTransientStatus(upstreamMessage); transient != 0 {
						bareErrorStatus = transient
					}
				}
				if !failover {
					continue
				}
				applyBareError()
			}
			if failover {
				if account.Platform == domain.PlatformGrok {
					return nil, gatewayprotocol.NewOpenAIUpstreamFailoverError(statusCode, resp.Header, upstreamMessage, errMessage, false)
				}
				return nil, s.newOpenAIStreamFailoverError(
					c, account, true, resp.Header.Get("x-request-id"), upstreamMessage, errMessage, resp.Header,
				)
			}
			if eventType == "error" {
				upstreamEventErr = errors.New(errMessage)
			}
		}

		clientMessage := upstreamMessage
		if eventType == "error" || eventType == "response.failed" {
			if rewritten, changed := sanitizeOpenAICapacityShedErrorForClient(clientMessage); changed {
				clientMessage = rewritten
			}
		}
		if !clientDisconnected {
			// Each turn has its own replay boundary. Later turns require the
			// complete current-turn payload reconstructed by relayHTTP.
			stageBeforeSemanticOutput := account.Platform == domain.PlatformOpenAI && !wroteDownstream
			stageFull := int64(len(clientMessage)) > openAIFirstOutputStageMaxBytes-pendingClientMessageBytes
			commitStagedMessages := !stageBeforeSemanticOutput ||
				(stageFull && (turn > 1 || !canReplay())) ||
				openAIStreamDataStartsClientOutput(string(clientMessage), eventType) ||
				openaiws.IsOpenAIWSTerminalEvent(eventType)
			if stageBeforeSemanticOutput && !commitStagedMessages {
				if stageFull {
					return nil, s.newOpenAIStreamFailoverError(
						c,
						account,
						true,
						resp.Header.Get("x-request-id"),
						nil,
						"OpenAI WS HTTP bridge first-output staging limit exceeded",
						resp.Header,
					)
				}
				pendingClientMessages = append(pendingClientMessages, append([]byte(nil), clientMessage...))
				pendingClientMessageBytes += int64(len(clientMessage))
			} else if err := flushClientMessages(clientMessage); err != nil {
				return nil, err
			}
		}

		if upstreamEventErr != nil {
			return resultWithUsage(), upstreamEventErr
		}
		if terminal != "" {
			upstreamTerminalEvent = terminal
			terminalEventCount++
			firstTokenMsValue := -1
			if firstTokenMs != nil {
				firstTokenMsValue = *firstTokenMs
			}
			openaiws.LogOpenAIWSModeInfo(
				"ingress_ws_http_bridge_turn_completed account_id=%d turn=%d response_id=%s payload_bytes=%d duration_ms=%d events=%d token_events=%d terminal_events=%d first_event=%s last_event=%s first_token_ms=%d client_disconnected=%v",
				account.ID,
				turn,
				openaiws.TruncateOpenAIWSLogValue(responseID, openaiws.OpenAIWSIDValueMaxLen),
				payloadBytes,
				time.Since(turnStart).Milliseconds(),
				eventCount,
				tokenEventCount,
				terminalEventCount,
				openaiws.TruncateOpenAIWSLogValue(firstEventType, openaiws.OpenAIWSLogValueMaxLen),
				openaiws.TruncateOpenAIWSLogValue(lastEventType, openaiws.OpenAIWSLogValueMaxLen),
				firstTokenMsValue,
				clientDisconnected,
			)
			result := resultWithUsage()
			if account.IsOpenAI() {
				if delivered != nil {
					if !clientDisconnected && ctx.Err() == nil && delivered.parent != "" && delivered.parent == result.ResponseID {
						result.WsReplayInputExists = true
						result.WsReplayInput = delivered.output
						if account.IsOpenAIApiKey() && !openaiws.ReplayWithinFailoverLimits(delivered.output) {
							replayCollector.allTruncated = true
						} else {
							result.WsAccountFailoverReplayInput = delivered.output
						}
					} else {
						result.ResponseID = ""
					}
				} else if clientDisconnected {
					result.ResponseID = ""
				} else {
					result.ResponseID = openAIWSCompletedParentID(upstreamTerminalEvent, response)
				}
				if result.ResponseID != "" {
					result.RequestID = result.ResponseID
				}
			}
			return result, nil
		}
	}
	terminalErr := errors.New("upstream http bridge stream ended before terminal event")
	if err := scanner.Err(); err != nil {
		terminalErr = fmt.Errorf("read upstream http bridge stream: %w", err)
	} else if bareError != nil {
		terminalErr = errors.New(bareErrorMessage)
	} else if sawDone {
		terminalErr = errors.New("upstream http bridge stream sent [DONE] before terminal event")
	}
	if bareError != nil {
		applyBareError()
	} else if turn == 1 && canReplay() {
		return nil, s.handleOpenAIUpstreamTransportError(modelCtx, c, account, terminalErr, true)
	} else {
		bareErrorMessage = "Upstream stream ended before completion"
	}
	if account.IsOpenAI() && (bareError != nil || !canReplay()) {
		upstreamTerminalEvent = "response.failed"
		if !clientDisconnected {
			frame := buildOpenAIWSHTTPBridgeFailedEvent(responseID, originalModel, createdAtStamper.Value(), bareError, bareErrorMessage)
			if err := flushClientMessages(frame); err != nil {
				return resultWithUsage(), err
			}
		}
	}
	return resultWithUsage(), terminalErr
}
