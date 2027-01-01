package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/upstreamerror"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 仅通知本次拨号的调用方改走 HTTP，不把回退标记带给下一个候选账号。
var errOpenAIWSIngressHTTPBridge = errors.New("websocket handshake requires HTTP bridge")

func (s *OpenAIGatewayService) fallbackOnIngressHandshake(ctx context.Context, account *domain.Account, status int, body []byte, passthrough bool) bool {
	ttl := s.openAIWSFallbackCooldown()
	if ttl < 30*time.Second {
		ttl = 30 * time.Second
	}
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUpgradeRequired, http.StatusNotImplemented:
		ttl = 10 * time.Minute
	case http.StatusForbidden:
		if len(body) != 0 {
			return false
		}
	case 0, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return false
	}
	if !appsettings.OpenAIWSAdaptiveIngressFromContext(ctx) &&
		(s.settingService == nil || s.settingService.ResolveOpenAIWebSocketIngressMode(ctx) != appsettings.OpenAIWebSocketIngressModeAuto) {
		return false
	}
	if !s.IsOpenAIAccountTransportCompatible(account, domain.OpenAIUpstreamTransportResponsesWebsocketV2HTTPBridgeFallback) {
		return false
	}
	s.openaiWSIngressHandshakeUntil.Store(account.ID, time.Now().Add(ttl))
	openaiws.LogOpenAIWSModeInfo("ingress_ws_fallback_http_bridge account_id=%d passthrough=%v dial_status=%d cooldown=%s",
		account.ID, passthrough, status, ttl)
	return true
}

// An acquire timeout may be local queue pressure. Only errors from an actual
// dial can change upstream health or consume the account-switch budget.
func (s *OpenAIGatewayService) handleOpenAIWSIngressDialFailure(ctx context.Context, c *gin.Context, account *domain.Account, model string, err error, canSwitch, passthrough bool) (error, bool) {
	if err == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return err, true
	}
	if errors.Is(err, openaiws.ErrOpenAIWSPreferredConnUnavailable) {
		return openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "upstream continuation connection is unavailable; please restart the conversation", err), true
	}
	var dial *openaiws.OpenAIWSDialError
	if !errors.As(err, &dial) || dial == nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, openaiws.ErrOpenAIWSConnQueueFull) {
			return openaiws.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "upstream websocket is busy, please retry later", err), true
		}
		return err, false
	}
	if denied := openAIWSDialWorkspaceIPFailure(account, err); denied != nil {
		return denied, true
	}
	status := dial.StatusCode
	if status == 0 {
		status = openaiws.OpenAIWSDialAuthStatus(err)
	}
	canSwitch = canSwitch && !codexContinuationRecoveryForbidden(c) && !codexContinuationRequiresExactConnection(c)
	accessDenied := isOpenAIUpstreamAccessStateCode(gjson.GetBytes(dial.ResponseBody, "error.code").String())
	if canSwitch && s.httpUpstream != nil && !accessDenied && s.fallbackOnIngressHandshake(ctx, account, status, dial.ResponseBody, passthrough) {
		return errOpenAIWSIngressHTTPBridge, true
	}
	if status <= 0 {
		if canSwitch {
			return s.handleOpenAIUpstreamTransportError(ctx, c, account, err, passthrough), true
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return openaiws.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "upstream websocket connect timeout", err), true
		}
		return err, false
	}
	safe := upstreamerror.SanitizeUpstreamErrorMessage(err.Error())
	detail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		limit := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if limit <= 0 {
			limit = 2048
		}
		detail = ops.TruncateString(upstreamerror.SanitizeUpstreamErrorMessage(string(dial.ResponseBody)), limit)
	}
	ops.InternalSetOpsUpstreamError(c, status, safe, detail)
	ops.AppendOpsUpstreamError(c, domain.OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name, Passthrough: passthrough,
		UpstreamStatusCode: status, UpstreamRequestID: dial.ResponseHeaders.Get("x-request-id"), Kind: "http_error", Message: safe, UpstreamResponseBody: detail,
	})
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		auth := s.newOpenAIWSDialAuthFailover(ctx, account, model, err)
		if canSwitch && auth != nil {
			if accessDenied {
				auth.Stage = domain.GatewayFailureStageAccountAuth
				auth.Reason = domain.OpenAIUpstreamAccessStateReason
				auth.ClientStatusCode = http.StatusBadGateway
				auth.ClientMessage = "Upstream access is temporarily unavailable, please retry later"
			}
			return auth, true
		}
		return openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "upstream websocket authentication failed", err), true
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUpgradeRequired, http.StatusNotImplemented:
		// An HTTP-only endpoint is healthy for HTTP. In particular a 501 must
		// never contribute to the model transient streak.
		if !canSwitch {
			return err, false
		}
		return &domain.UpstreamFailoverError{StatusCode: status, ResponseHeaders: dial.ResponseHeaders.Clone(), Scope: domain.GatewayFailureScopeRequest, NextAccountAction: domain.NextAccountRetry}, true
	}
	if status != http.StatusTooManyRequests && status < 500 {
		s.handleOpenAIWSDialTransientFailure(ctx, account, model, err)
		return err, false
	}
	// Preserve both sources of quota reset times and apply side effects once.
	disabled := s.handleOpenAIAccountUpstreamError(ctx, account, status, dial.ResponseHeaders, dial.ResponseBody, model)
	if !canSwitch {
		if status == http.StatusTooManyRequests {
			return openaiws.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "upstream rate limit exceeded, please retry later", err), true
		}
		return err, false
	}
	fail := gatewayprotocol.NewOpenAIUpstreamFailoverError(status, dial.ResponseHeaders, dial.ResponseBody, safe, false)
	if disabled {
		fail.RetryableOnSameAccount = false
	}
	return fail, true
}
