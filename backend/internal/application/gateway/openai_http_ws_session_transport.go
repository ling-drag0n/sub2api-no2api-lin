package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAIHTTPWSDeltaDisconnect = "http_ws_delta_disconnect"
	openAIHTTPWSSessionKey      = "openai_http_ws_session"
)

// 在 OAuth 改写元数据前固定客户端身份。只在本次请求中保存路由决定。
type httpWSSessionRoute struct {
	identity, scope, edgeKey, dialKey string
	originalBody                      []byte
	fullInput                         bool
	recovering                        bool
	firstFrame                        *domain.HTTPWSFirstFrame
}

func currentHTTPWSSession(c *gin.Context) httpWSSessionRoute {
	value, _ := c.Get(openAIHTTPWSSessionKey)
	route, _ := value.(httpWSSessionRoute)
	return route
}

// 仅保存发生过降级的会话。正常请求无需写缓存或启动定时器。
type httpWSSessionRoutes struct {
	mu      sync.Mutex
	entries map[string]httpWSFallback
}

type httpWSFallback struct {
	reason       string
	since, until time.Time
}

func (state httpWSFallback) active(now time.Time) bool {
	return state.reason != "" && (state.until.IsZero() || now.Before(state.until))
}

func (r *httpWSSessionRoutes) lookup(scope string, now time.Time) (reason string, recovering bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.entries[scope]
	if !ok || state.reason == "" {
		return "", false
	}
	if state.active(now) {
		return state.reason, false
	}
	// 记录恢复起点，禁止上一轮未结束的拨号覆盖已恢复的会话。
	r.entries[scope] = httpWSFallback{since: now}
	return "", true
}

func (r *httpWSSessionRoutes) disable(scope, reason string, started, now time.Time, advice time.Duration) {
	if scope == "" {
		return
	}
	// 426 只在当前会话内持续禁用。瞬态故障至少等待五分钟。
	ttl := 5 * time.Minute
	if reason == "upgrade_required" || reason == "ws_unsupported" {
		ttl = 0
	} else if advice > ttl {
		ttl = advice
	}
	r.remember(scope, reason, started, now, ttl)
}

func (r *httpWSSessionRoutes) remember(key, reason string, started, now time.Time, ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior := r.entries[key]; ttl > 0 && (prior.since.After(started) || prior.active(now)) {
		return
	}
	if r.entries == nil {
		r.entries = make(map[string]httpWSFallback)
	}
	openaiws.EnsureBindingCapacity(r.entries, key, 8192)
	state := httpWSFallback{reason: reason, since: now}
	if ttl > 0 {
		state.until = now.Add(ttl)
	}
	r.entries[key] = state
}

// 选号只读会话降级状态，不消费过期后的首次恢复机会，也不发布候选账号的路由。
func (r *httpWSSessionRoutes) cooling(key string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[key].active(now)
}

func (s *OpenAIGatewayService) planHTTPWSSessionRoute(ctx context.Context, c *gin.Context, account *domain.Account, body []byte, decision domain.OpenAIWSProtocolDecision, siwcAffinity string) (httpWSSessionRoute, string) {
	// 跨组选号成功后才会更新 Gin 中的 API Key，预测期间应使用本次候选分组。
	groupID, attempting := ctx.Value(domain.ApiKeyGroupRoutingAttemptKey{}).(int64)
	if !attempting {
		groupID = openaiws.GetOpenAIGroupIDFromContext(c)
	}
	keyID := gatewayprotocol.GetAPIKeyIDFromContext(c)
	firstTurn := isOpenAIHTTPWSSSEAccelerationDecision(decision)
	route := httpWSSessionRoute{originalBody: body}
	if !firstTurn {
		route.identity = httpWSSessionIdentity(c, body)
		if account.IsOpenAISIWC() {
			if !validSIWCConversationHeaders(c.Request.Header) {
				route.identity = ""
			} else if route.identity == "" && siwcAffinity != "" {
				// 仅用于找到候选 socket。能否增量由独占租约上的历史比对决定。
				route.identity = "siwc:" + siwcAffinity
			}
		}
		if route.identity != "" {
			route.scope = httpWSSessionScopeForGroup(groupID, keyID, account, route.identity)
		}
	}
	if firstTurn || (s.openAIWSHTTPTransportAllowed(ctx, c, account) && gjson.GetBytes(body, "previous_response_id").String() == "") {
		route.edgeKey = fmt.Sprintf("edge:%d:%d:%d:%x", groupID, keyID, account.ID, sha256.Sum256([]byte(account.EgressRoute().CacheKey()+"\x00"+gjson.GetBytes(body, "model").String())))
		key := route.scope
		if key == "" && s.openAIWSFallbackCooldown() > 0 {
			// 首轮和匿名请求只短暂避开相同路由，独立于 403 退避和会话历史。
			route.dialKey = "dial:" + route.edgeKey
			key = route.dialKey
		}
		return route, key
	}
	return route, ""
}

func (s *OpenAIGatewayService) routeHTTPWSSession(ctx context.Context, c *gin.Context, account *domain.Account, body []byte, fullInput bool, now time.Time, decision domain.OpenAIWSProtocolDecision, siwcAffinity string) domain.OpenAIWSProtocolDecision {
	// 复用入口已解析的历史分类，不把缺少调用或引用的增量请求送到新连接。
	if isOpenAIHTTPWSSSEAccelerationDecision(decision) && !fullInput {
		return openaiws.OpenAIWSHTTPDecision("http_sse_acceleration_incomplete_input")
	}
	route, key := s.planHTTPWSSessionRoute(ctx, c, account, body, decision, siwcAffinity)
	if key != "" {
		reason, resume := s.httpWSSessions.lookup(key, now)
		if reason != "" && fullInput {
			return openaiws.OpenAIWSHTTPDecision("ws_session_fallback:" + reason)
		}
		route.recovering = resume
	}
	if isOpenAIHTTPWSSessionDecision(decision) {
		route.fullInput = fullInput
		route.firstFrame = &domain.HTTPWSFirstFrame{}
	}
	c.Set(openAIHTTPWSSessionKey, route)
	return decision
}

var errHTTPWSEdgeCooling = errors.New("upstream WebSocket handshake temporarily unavailable")

// 仅确定的边缘拦截连续出现两次才短暂退避。已有的健康 socket 可继续使用。
func (r *httpWSSessionRoutes) observeDial(key string, dial *openaiws.OpenAIWSDialError, now time.Time) {
	if key == "" {
		return
	}
	edge := false
	if dial != nil && dial.StatusCode == http.StatusForbidden {
		body := strings.TrimSpace(string(dial.ResponseBody))
		edge = strings.HasPrefix(body, "<") && gatewayprotocol.IsCloudflareChallengeResponse(dial.ResponseHeaders.Get("cf-mitigated"), body)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !edge {
		delete(r.entries, key)
		return
	}
	if r.entries == nil {
		r.entries = make(map[string]httpWSFallback)
	}
	openaiws.EnsureBindingCapacity(r.entries, key, 8192)
	state := httpWSFallback{since: now, until: now.Add(30 * time.Second)}
	if now.Before(r.entries[key].until) {
		state.reason = "edge_backoff"
	}
	r.entries[key] = state
}

// 握手阶段尚未发送请求。来源不明的 403 不足以认定 OAuth 凭据失效。
func httpWSHandshakeReason(dial *openaiws.OpenAIWSDialError) string {
	if gjson.ValidBytes(dial.ResponseBody) && !hasDuplicateJSONObjectKeys(gjson.ParseBytes(dial.ResponseBody)) {
		e := gjson.GetBytes(dial.ResponseBody, "error")
		switch e.Get("code").String() {
		case "model_not_found", "model_not_available", "model_not_supported", "model_access_denied":
			return "model_unavailable"
		case "account_deactivated", "account_forbidden", "account_disabled", "organization_deactivated", "deactivated_workspace", "token_revoked", "token_invalidated":
			return "auth_failed"
		}
		switch e.Get("type").String() {
		case "permission_error", "authentication_error", "account_deactivated", "account_forbidden":
			return "auth_failed"
		}
	}
	return "upstream_forbidden"
}

func httpWSSessionRetryAfter(err error) time.Duration {
	var dial *openaiws.OpenAIWSDialError
	if errors.As(err, &dial) {
		return gatewayprotocol.OpenAIUpstreamRetryAfterDelay(dial.ResponseHeaders, dial.ResponseBody)
	}
	return 0
}

func (s *OpenAIGatewayService) retryHTTPWSSessionTransport(ctx context.Context, c *gin.Context, p *openAIResponsesForwardPayload, err error, reason string, attempt int, started time.Time) (retry bool, decision string) {
	switch reason {
	case "prewarm_read_event", "prewarm_write", "prewarm_invalid_completion":
		// 预热帧没有业务输入。下一次直接发送完整业务帧。
		return attempt == 1, "prewarm"
	case openAIHTTPWSDeltaDisconnect:
		if attempt != 1 {
			return false, "attempt_limit"
		}
		if !openAIOriginalRequestReplaySafe(c) {
			return false, "original_unsafe"
		}
		if !openaiws.OpenAIWSHTTPReplaySafeBody(p.body) || !openaiws.OpenAIWSHTTPReplaySafeBody(p.canonicalTransportBody) {
			return false, "prepared_unsafe"
		}
	case "dial_failed", "upstream_5xx":
		var dial *openaiws.OpenAIWSDialError
		if !errors.As(err, &dial) || (dial.StatusCode != 0 && dial.StatusCode < 500) || s.openAIWSRetryTotalBudget() <= 0 {
			return false, "dial"
		}
	default:
		return false, "not_retryable"
	}
	advice := httpWSSessionRetryAfter(err)
	delay := s.openAIWSRetryBackoff(attempt)
	if advice > delay {
		delay = advice
	}
	budget := s.openAIWSRetryTotalBudget()
	if budget > 0 && delay > budget-time.Since(started) || budget == 0 && advice > 0 {
		s.recordOpenAIWSRetryExhausted()
		return false, "retry_budget"
	}
	if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
		return false, "deadline"
	}
	s.recordOpenAIWSRetryAttempt(delay)
	if waitOpenAITransportRetry(ctx, delay) != nil {
		return false, "canceled"
	}
	return true, "retry_ws"
}

// 在请求提交前处理建连失败。上游给出的等待期限同样约束本次 HTTP 重试。
func (s *OpenAIGatewayService) allowHTTPWSSessionFallback(c *gin.Context, err error, reason string, started time.Time, canFallback bool) bool {
	advice := httpWSSessionRetryAfter(err)
	switch reason {
	case "dial_failed":
		if !canFallbackOpenAIHTTPWSSSEAcceleration(err) {
			return false
		}
		fallthrough
	case "upgrade_required", "ws_unsupported", "upstream_5xx", "ws_connection_limit_reached":
		if canFallback {
			s.httpWSSessions.disable(currentHTTPWSSession(c).scope, reason, started, time.Now(), advice)
		}
	case "upstream_forbidden", "edge_backoff", "acquire_timeout", "conn_queue_full", openAIHTTPWSSessionSizeReason:
		// 单帧超限、本地争用和单次握手拒绝不改变后续会话路由。
	default:
		return false
	}
	if advice > 0 {
		c.Header("Retry-After", strconv.FormatInt(int64((advice-1)/time.Second)+1, 10))
		return false
	}
	return canFallback
}
