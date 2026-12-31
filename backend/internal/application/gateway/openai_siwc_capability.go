package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// SIWCCapabilityMask records only capabilities that were explicitly present in
// the request. It is deliberately separate from endpoint capabilities: a
// rejected image input must not poison hosted-tool or text routing.
type SIWCCapabilityMask uint32

const (
	SIWCCapabilityUnsupportedInput SIWCCapabilityMask = 1 << iota
	SIWCCapabilityHostedTools
	SIWCCapabilityItemReference
	SIWCCapabilityMaxToolCalls
	SIWCCapabilityImage
	SIWCCapabilityFile
)

// SIWCCapabilityMultimodal is kept as a query mask for callers that need to
// ask whether either media family is present. Cache entries store Image and
// File separately so a failure for one family cannot veto the other.
const SIWCCapabilityMultimodal = SIWCCapabilityImage | SIWCCapabilityFile

const (
	siwcCapabilityTTL        = time.Hour
	siwcCapabilityMaxEntries = 4096
)

type siwcCapabilityContextKey struct{}
type siwcCapabilityBypassContextKey struct{}

const siwcCapabilityDispatchKey = "openai_siwc_capability_dispatch"

type siwcCapabilityRequest struct {
	mask      SIWCCapabilityMask
	transport string
	body      []byte
	cache     *siwcCapabilityRequestCache
	bridgeWS  func(*domain.Account) bool
}

type siwcCapabilityRequestCache struct {
	sync.Mutex
	masks map[siwcCapabilityCacheKey]SIWCCapabilityMask
}

type siwcCapabilityCacheKey struct {
	transport string
	options   siwcRequestOptions
}

type siwcCapabilityDispatch struct {
	accountID int64
	model     string
	transport string
	mask      SIWCCapabilityMask
	credHash  string
	version   uint64
}

type siwcCapabilityKey struct {
	accountID int64
	model     string
	transport string
	credHash  string
}

type siwcCapabilityEntry struct {
	mask      SIWCCapabilityMask
	expiresAt time.Time
	touchedAt time.Time
	version   uint64
}

var siwcCapabilityStore = struct {
	sync.Mutex
	entries map[siwcCapabilityKey]siwcCapabilityEntry
	version uint64
}{entries: make(map[siwcCapabilityKey]siwcCapabilityEntry)}

// WithSIWCCapabilityRequirements attaches the request's concrete capabilities
// before account selection. It is safe for non-SIWC requests and is a no-op for
// malformed JSON, allowing the existing request validation to report the error.
func WithSIWCCapabilityRequirements(ctx context.Context, body []byte) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	profile := inspectSIWCRequestProfile(body)
	ctx = context.WithValue(ctx, siwcRequestRouteContextKey{}, profile.route)
	req := siwcCapabilityRequest{mask: profile.mask, transport: "any", body: body}
	if req.mask != 0 {
		req.cache = &siwcCapabilityRequestCache{}
	}
	return context.WithValue(ctx, siwcCapabilityContextKey{}, req)
}

// WithSIWCResponsesTransport 仅用于本次 Responses 选号，不改变 Chat、Messages 或原生 WS。
func (s *OpenAIGatewayService) WithSIWCResponsesTransport(ctx context.Context, c *gin.Context, body []byte) context.Context {
	req, _ := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	if req.mask == 0 || GetOpenAIClientTransport(c) != OpenAIClientTransportHTTP {
		return ctx
	}
	req.bridgeWS = func(account *domain.Account) bool {
		decision := resolveOpenAIWSDecisionForHTTPAcceleration(c, account, body, false, OpenAIClientTransportHTTP,
			domain.OpenAIWSProtocolDecision{}, s.openAIHTTPWSSSEAccelerationConfig())
		if !isOpenAIHTTPWSClientBridgeDecision(decision) || s.isOpenAIWSFallbackCooling(account.ID) {
			return false
		}
		var conversation string
		if isOpenAIHTTPWSSessionDecision(decision) && openAIRequestBodyFieldView(c, body, "previous_response_id").Str == "" {
			conversation, _ = siwcResponsesAffinity(c, body, false)
		}
		_, key := s.planHTTPWSSessionRoute(ctx, c, account, body, decision, conversation)
		return key == "" || !s.httpWSSessions.cooling(key, time.Now()) || !openaiws.OpenAIWSHTTPFullInputBody(body)
	}
	return context.WithValue(ctx, siwcCapabilityContextKey{}, req)
}

// WithSIWCCapabilityTransport records the transport selected for scheduling.
func WithSIWCCapabilityTransport(ctx context.Context, transport string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	req, _ := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	if transport != "" {
		req.transport = canonicalSIWCTransport(transport)
	}
	return context.WithValue(ctx, siwcCapabilityContextKey{}, req)
}

// canonicalSIWCCapabilityBody uses the same request plan as the SIWC outbound
// path. Scheduling must inspect the request that will actually be sent, not
// fields removed or rewritten by the plan.
func canonicalSIWCCapabilityBody(body []byte, transport string, options siwcRequestOptions) []byte {
	planTransport := siwcTransportHTTP
	switch canonicalSIWCTransport(transport) {
	case "ws":
		planTransport = siwcTransportWebSocket
	case "compact":
		planTransport = siwcTransportCompact
	}
	continuation := planTransport == siwcTransportWebSocket &&
		openAIResponseIDPattern.MatchString(gjson.GetBytes(body, "previous_response_id").Str)
	plan, err := prepareSIWCRequestPlanWithOptions(body, planTransport, continuation, nil, options)
	if err != nil {
		return body
	}
	return plan.body
}

// WithSIWCCapabilityDispatch records the actual model/transport/credential
// identity at the outbound boundary. The digest never contains a raw token.
func WithSIWCCapabilityDispatch(c *gin.Context, account *domain.Account, body []byte, transport string) {
	if c == nil || account == nil || !account.IsOpenAISIWC() {
		return
	}
	c.Set(siwcSuccessfulTerminalKey, false)
	ctx := context.Background()
	if c.Request != nil {
		ctx = c.Request.Context()
	}
	req, _ := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	model := requestModelForSIWC(body)
	if model == "" {
		model = "unknown"
	}
	if transport == "" {
		transport = req.transport
	}
	transport = canonicalSIWCTransport(transport)
	mask := ExtractSIWCCapabilities(body)
	dispatch := siwcCapabilityDispatch{
		accountID: account.ID,
		model:     model,
		transport: transport,
		mask:      mask,
		credHash:  siwcCredentialHash(account),
	}
	dispatch.version = siwcCapabilityVersion(siwcCapabilityKey{
		accountID: account.ID,
		model:     model,
		transport: transport,
		credHash:  dispatch.credHash,
	})
	c.Set(siwcCapabilityDispatchKey, dispatch)
}

// ClearSIWCCapabilitySuccess removes only the capabilities actually sent under
// this request's immutable account/model/credential key. Call it after a full
// successful terminal response and after any client-tool response restoration.
func ClearSIWCCapabilitySuccess(c *gin.Context, account *domain.Account) {
	if c == nil || account == nil {
		return
	}
	dispatch, ok := c.Get(siwcCapabilityDispatchKey)
	state, okState := dispatch.(siwcCapabilityDispatch)
	if !ok || !okState || state.accountID != account.ID || state.mask == 0 {
		return
	}
	key := siwcCapabilityKey{state.accountID, state.model, state.transport, state.credHash}
	removeSIWCCapabilities(key, state.mask, state.version)
}

func withSIWCCapabilityBypass(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, siwcCapabilityBypassContextKey{}, true)
}

func siwcCapabilityBypassed(ctx context.Context) bool {
	bypassed, _ := ctx.Value(siwcCapabilityBypassContextKey{}).(bool)
	return bypassed
}

func siwcCapabilityRequestPresent(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	req, ok := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	return ok && req.mask != 0
}

func siwcCapabilityVetoed(ctx context.Context, account *domain.Account, requestedModel string, requireCompact bool) bool {
	if account == nil || !account.IsOpenAISIWC() || ctx == nil || siwcCapabilityBypassed(ctx) {
		return false
	}
	req, ok := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	if !ok || req.mask == 0 {
		return false
	}
	requestedModel = scheduler.OpenAIRequestModelForSupport(ctx, requestedModel)
	model := domain.ResolveOpenAIAccountUpstreamModelForRequest(account, requestedModel, requireCompact)
	if model == "" {
		model = requestedModel
	}
	key := siwcCapabilityKey{
		accountID: account.ID,
		model:     model,
		transport: siwcCapabilityTransportForAccount(req.transport, requireCompact),
		credHash:  siwcCredentialHash(account),
	}
	mask, ok := getSIWCCapabilities(key)
	if !requireCompact && req.transport == "any" && req.bridgeWS != nil && account.ResolveOpenAIHTTPWSSessionMode() != domain.OpenAIHTTPWSSessionModeOff {
		// 无已知拒绝时不解析候选请求；仅命中负缓存后才需要确认真实出口。
		wsKey := key
		wsKey.transport = "ws"
		wsMask, wsOK := getSIWCCapabilities(wsKey)
		if (ok || wsOK) && req.bridgeWS(account) {
			key, mask, ok = wsKey, wsMask, wsOK
		}
	}
	if !ok {
		return false
	}
	return mask&req.canonicalMask(key.transport, siwcRequestOptionsForAccount(account)) != 0
}

// 仅命中账号负缓存后才计算。相同传输和转换选项共用结果，锁只属于本次请求。
func (req siwcCapabilityRequest) canonicalMask(transport string, options siwcRequestOptions) SIWCCapabilityMask {
	key := siwcCapabilityCacheKey{transport, options}
	req.cache.Lock()
	defer req.cache.Unlock()
	if mask, ok := req.cache.masks[key]; ok {
		return mask
	}
	if req.cache.masks == nil {
		req.cache.masks = make(map[siwcCapabilityCacheKey]SIWCCapabilityMask)
	}
	mask := ExtractSIWCCapabilities(canonicalSIWCCapabilityBody(req.body, transport, options))
	req.cache.masks[key] = mask
	return mask
}

func learnSIWCCapabilityEvidence(c *gin.Context, account *domain.Account, evidence SIWCCapabilityMask) {
	if c == nil || account == nil || !account.IsOpenAISIWC() {
		return
	}
	// A clear "text only" rejection is the one intentional multi-bit
	// observation: it disables both media families at once. Other ambiguous
	// evidence must remain single-family so one failure cannot poison routing.
	if evidence == 0 || (evidence&(evidence-1) != 0 && evidence != SIWCCapabilityMultimodal) {
		return
	}
	value, exists := c.Get(siwcCapabilityDispatchKey)
	dispatch, valid := value.(siwcCapabilityDispatch)
	if !exists || !valid || dispatch.accountID != account.ID || dispatch.mask == 0 || evidence&dispatch.mask == 0 {
		return
	}
	putSIWCCapabilities(siwcCapabilityKey{account.ID, dispatch.model, canonicalSIWCTransport(dispatch.transport), dispatch.credHash}, evidence)
}

func getSIWCCapabilities(key siwcCapabilityKey) (SIWCCapabilityMask, bool) {
	key.transport = canonicalSIWCTransport(key.transport)
	now := time.Now()
	siwcCapabilityStore.Lock()
	defer siwcCapabilityStore.Unlock()
	entry, ok := siwcCapabilityStore.entries[key]
	if !ok {
		return 0, false
	}
	if !now.Before(entry.expiresAt) {
		delete(siwcCapabilityStore.entries, key)
		return 0, false
	}
	entry.touchedAt = now
	siwcCapabilityStore.entries[key] = entry
	return entry.mask, true
}

func putSIWCCapabilities(key siwcCapabilityKey, mask SIWCCapabilityMask) {
	if key.accountID <= 0 || mask == 0 {
		return
	}
	key.transport = canonicalSIWCTransport(key.transport)
	now := time.Now()
	siwcCapabilityStore.Lock()
	defer siwcCapabilityStore.Unlock()
	for candidate, entry := range siwcCapabilityStore.entries {
		if !now.Before(entry.expiresAt) {
			delete(siwcCapabilityStore.entries, candidate)
		}
	}
	existing, exists := siwcCapabilityStore.entries[key]
	if exists {
		mask |= existing.mask
	}
	if !exists && len(siwcCapabilityStore.entries) >= siwcCapabilityMaxEntries {
		var oldest siwcCapabilityKey
		var oldestAt time.Time
		for len(siwcCapabilityStore.entries) >= siwcCapabilityMaxEntries {
			oldest = siwcCapabilityKey{}
			oldestAt = time.Time{}
			for candidate, entry := range siwcCapabilityStore.entries {
				if oldestAt.IsZero() || entry.touchedAt.Before(oldestAt) {
					oldest, oldestAt = candidate, entry.touchedAt
				}
			}
			if oldestAt.IsZero() {
				break
			}
			delete(siwcCapabilityStore.entries, oldest)
		}
	}
	siwcCapabilityStore.version++
	siwcCapabilityStore.entries[key] = siwcCapabilityEntry{mask: mask, expiresAt: now.Add(siwcCapabilityTTL), touchedAt: now, version: siwcCapabilityStore.version}
}

func removeSIWCCapabilities(key siwcCapabilityKey, mask SIWCCapabilityMask, snapshotVersion uint64) {
	key.transport = canonicalSIWCTransport(key.transport)
	siwcCapabilityStore.Lock()
	defer siwcCapabilityStore.Unlock()
	entry, ok := siwcCapabilityStore.entries[key]
	if !ok {
		return
	}
	if entry.version > snapshotVersion {
		return
	}
	entry.mask &^= mask
	if entry.mask == 0 || !time.Now().Before(entry.expiresAt) {
		delete(siwcCapabilityStore.entries, key)
		return
	}
	entry.touchedAt = time.Now()
	siwcCapabilityStore.entries[key] = entry
}

func siwcCredentialHash(account *domain.Account) string {
	if account == nil {
		return ""
	}
	selected := map[string]any{
		"auth_mode":     account.GetCredential("auth_mode"),
		"token_version": account.GetCredential("_token_version"),
		"refresh_token": account.GetCredential("refresh_token"),
		"access_token":  account.GetCredential("access_token"),
		"client_id":     account.GetCredential("client_id"),
		"base_url":      account.GetOpenAIBaseURL(),
		"egress_mode":   string(account.EgressRoute().Mode),
	}
	if account.ProxyID != nil {
		selected["proxy_id"] = strconv.FormatInt(*account.ProxyID, 10)
	}
	route := account.EgressRoute()
	if route.PoolID > 0 {
		selected["egress_pool_id"] = strconv.FormatInt(route.PoolID, 10)
	}
	if route.BindingVersion > 0 {
		selected["egress_binding_version"] = strconv.FormatInt(route.BindingVersion, 10)
	}
	raw, _ := json.Marshal(selected)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func requestModelForSIWC(body []byte) string {
	return jsonview.ParseRaw(body).Get("model").String()
}

// 仅遍历协议字段，长历史也要检查末尾的媒体。参数、schema 和任意结果对象均不展开。
func ExtractSIWCCapabilities(body []byte) SIWCCapabilityMask {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return 0
	}
	root := jsonview.ParseRaw(body)
	if !root.IsObject() {
		return 0
	}
	scanner := siwcCapabilityScanner{}
	return scanner.scanRequest(root)
}

const (
	siwcCapabilityToolLimit  = 512
	siwcCapabilityDepthLimit = 8
)

const (
	siwcContentBits = SIWCCapabilityUnsupportedInput | SIWCCapabilityMultimodal
	siwcInputBits   = siwcContentBits | SIWCCapabilityItemReference | SIWCCapabilityHostedTools
	siwcRequestBits = siwcInputBits | SIWCCapabilityMaxToolCalls
)

type siwcCapabilityScanner struct {
	toolDecls int
}

func (s *siwcCapabilityScanner) scanRequest(root gjson.Result) (mask SIWCCapabilityMask) {
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "max_tool_calls":
			mask |= SIWCCapabilityMaxToolCalls
		case "tools":
			mask |= s.scanToolDeclarations(value, 0)
		case "input":
			mask |= s.scanInput(value)
		case "messages":
			mask |= s.scanMessages(value)
		case "additional_tools":
			mask |= s.scanToolDeclarations(value.Get("tools"), 0)
		}
		return mask != siwcRequestBits
	})
	return mask
}

func (s *siwcCapabilityScanner) scanInput(input gjson.Result) (mask SIWCCapabilityMask) {
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			mask |= s.scanInputItem(item)
			return mask != siwcInputBits
		})
		return mask
	}
	return s.scanInputItem(input)
}

func (s *siwcCapabilityScanner) scanMessages(messages gjson.Result) (mask SIWCCapabilityMask) {
	if !messages.IsArray() {
		return 0
	}
	messages.ForEach(func(_, message gjson.Result) bool {
		if message.IsObject() {
			mask |= s.scanSIWCContent(message.Get("content"), true)
		}
		return mask != siwcContentBits
	})
	return mask
}

func (s *siwcCapabilityScanner) scanInputItem(item gjson.Result) (mask SIWCCapabilityMask) {
	if !item.IsObject() {
		return 0
	}
	typ := item.Get("type").String()
	if typ == "" && item.Get("role").Exists() {
		typ = "message"
	}
	switch typ {
	case "item_reference":
		mask |= SIWCCapabilityItemReference
	case "input_image":
		mask |= SIWCCapabilityImage
	case "input_file":
		mask |= SIWCCapabilityFile
	case "input_audio", "input_video":
		// SIWC's subscription-sharing contract lists text, image and file
		// messages only. Keep these items out of the multimodal capability
		// bucket: prepareSIWCInput rejects them before dispatch, so routing
		// must not treat them as a routable capability.
		mask |= SIWCCapabilityUnsupportedInput
	case "message":
		mask |= s.scanSIWCContent(item.Get("content"), false)
	case "additional_tools":
		mask |= s.scanToolDeclarations(item.Get("tools"), 0)
	case "", "input_text", "output_text", "reasoning", "timing", "configuration_update", "function_call", "tool_search_call", "tool_search_output", "web_search_call", "programmatic_tool_call", "programmatic_tool_call_output", "compaction_trigger", "compaction", "compaction_summary":
	case "function_call_output", "custom_tool_call_output":
		// Structured output arrays are converted into Responses content parts;
		// inspect only those direct protocol parts, never an opaque object result.
		if output := item.Get("output"); output.IsArray() {
			mask |= s.scanSIWCContent(output, false)
		}
	case "custom_tool_call":
	default:
		mask |= SIWCCapabilityUnsupportedInput
	}
	return mask
}

func (s *siwcCapabilityScanner) scanSIWCContent(content gjson.Result, anthropicMessages bool) (mask SIWCCapabilityMask) {
	if content.Type == gjson.String || content.Type == gjson.Null || !content.Exists() {
		return 0
	}
	if content.IsObject() {
		return s.scanSIWCContentPart(content, anthropicMessages)
	}
	if !content.IsArray() {
		return 0
	}
	content.ForEach(func(_, part gjson.Result) bool {
		mask |= s.scanSIWCContentPart(part, anthropicMessages)
		return mask != siwcContentBits
	})
	return mask
}

func (s *siwcCapabilityScanner) scanSIWCContentPart(part gjson.Result, anthropicMessages bool) SIWCCapabilityMask {
	if !part.IsObject() {
		return 0
	}
	var mask SIWCCapabilityMask
	switch part.Get("type").String() {
	case "input_image", "image_url":
		mask |= SIWCCapabilityImage
	case "input_file", "file_url", "file":
		mask |= SIWCCapabilityFile
	case "input_audio", "input_video":
		mask |= SIWCCapabilityUnsupportedInput
	case "image":
		if anthropicMessages {
			mask |= SIWCCapabilityImage
		} else {
			return SIWCCapabilityUnsupportedInput
		}
	case "document":
		if anthropicMessages {
			mask |= SIWCCapabilityFile
		} else {
			return SIWCCapabilityUnsupportedInput
		}
	case "", "input_text", "output_text", "text", "refusal":
	case "tool_use":
		if !anthropicMessages {
			return SIWCCapabilityUnsupportedInput
		}
		// Anthropic Messages tool-use blocks carry arguments/results that are
		// deliberately opaque to this bounded scanner.
	case "tool_result":
		if !anthropicMessages {
			return SIWCCapabilityUnsupportedInput
		}
		// The Messages converter lifts direct image/document blocks from a
		// tool_result into a user message. Do not recurse into tool arguments or
		// arbitrary nested result objects.
		if content := part.Get("content"); content.IsArray() {
			content.ForEach(func(_, child gjson.Result) bool {
				switch child.Get("type").String() {
				case "image", "input_image":
					mask |= SIWCCapabilityImage
				case "document", "input_file", "file":
					mask |= SIWCCapabilityFile
				}
				return mask != SIWCCapabilityMultimodal
			})
		}
	default:
		return SIWCCapabilityUnsupportedInput
	}
	return mask
}

func (s *siwcCapabilityScanner) scanToolDeclarations(tools gjson.Result, depth int) (mask SIWCCapabilityMask) {
	if depth > siwcCapabilityDepthLimit || !tools.IsArray() {
		return 0
	}
	tools.ForEach(func(_, tool gjson.Result) bool {
		if s.toolDecls >= siwcCapabilityToolLimit {
			return false
		}
		s.toolDecls++
		if !tool.IsObject() {
			return true
		}
		typ := tool.Get("type").String()
		switch typ {
		case "function", "custom", "tool_search":
		case "web_search", "web_search_preview":
			mask |= SIWCCapabilityHostedTools
		case "namespace":
			mask |= s.scanToolDeclarations(tool.Get("tools"), depth+1)
		default:
			if typ != "" {
				mask |= SIWCCapabilityHostedTools
			}
		}
		return mask == 0
	})
	return mask
}

func siwcCapabilityVersion(key siwcCapabilityKey) uint64 {
	key.transport = canonicalSIWCTransport(key.transport)
	siwcCapabilityStore.Lock()
	defer siwcCapabilityStore.Unlock()
	entry, ok := siwcCapabilityStore.entries[key]
	if !ok || !time.Now().Before(entry.expiresAt) {
		if ok {
			delete(siwcCapabilityStore.entries, key)
		}
		return 0
	}
	return entry.version
}

func canonicalSIWCTransport(transport string) string {
	switch strings.ToLower(strings.TrimSpace(transport)) {
	case "", "http", "http_sse", "http_bridge", "bridge":
		return "http"
	case "any":
		return "any"
	case "compact":
		return "compact"
	case "ws", "websocket", "native_ws", "responses_websocket_v2":
		return "ws"
	default:
		return strings.ToLower(strings.TrimSpace(transport))
	}
}

func siwcCapabilityTransportForAccount(transport string, requireCompact bool) string {
	transport = canonicalSIWCTransport(transport)
	if requireCompact {
		return "compact"
	}
	if transport == "any" {
		return "http"
	}
	return transport
}

func siwcCapabilityTransportForSchedule(required domain.OpenAIUpstreamTransport) string {
	switch required {
	case domain.OpenAIUpstreamTransportHTTPSSE:
		return "http"
	case domain.OpenAIUpstreamTransportResponsesWebsocket, domain.OpenAIUpstreamTransportResponsesWebsocketV2, domain.OpenAIUpstreamTransportResponsesWebsocketV2Ingress:
		return "ws"
	case domain.OpenAIUpstreamTransportAny:
		return "any"
	default:
		return string(required)
	}
}
