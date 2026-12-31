package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/gin-gonic/gin"
)

type httpWSParentGrant struct{ responseID, owner string }

// 调度粘性只决定去哪一个账号。归属来自已成功交付的响应，必须在调度前验证。
func (s *OpenAIGatewayService) PrepareHTTPWSSessionContinuation(ctx context.Context, key *domain.APIKey, responseID string) (context.Context, bool) {
	if s == nil || key == nil || strings.TrimSpace(responseID) == "" {
		return ctx, false
	}
	store := s.getOpenAIWSStateStore()
	groupID := gatewayprotocol.DerefGroupID(key.GroupID)
	accountID, err := store.GetResponseAccount(ctx, groupID, responseID)
	if err != nil || accountID <= 0 {
		return ctx, false
	}
	account, err := s.GetSchedulableAccount(ctx, accountID)
	if err != nil || account == nil || account.ResolveOpenAIHTTPWSSessionMode() != domain.OpenAIHTTPWSSessionModeFullSession {
		return ctx, false
	}
	owner, ok, err := store.GetHTTPResponseOwner(ctx, groupID, responseID)
	if err != nil || !ok || owner == "" || owner != httpWSResponseOwner(key, account) {
		return ctx, false
	}
	ctx = context.WithValue(ctx, httpWSParentGrant{}, httpWSParentGrant{responseID, owner})
	prior := ctx
	return withCodexContinuationSchedulingAffinity(ctx, func(candidate *domain.Account) bool {
		return candidate != nil && candidate.ID == accountID &&
			candidate.ResolveOpenAIHTTPWSSessionMode() == domain.OpenAIHTTPWSSessionModeFullSession &&
			codexContinuationSchedulingMatches(prior, candidate)
	}), true
}

func openAIHTTPWSSessionScope(c *gin.Context, account *domain.Account, sessionHash string) string {
	return httpWSSessionScopeForGroup(openaiws.GetOpenAIGroupIDFromContext(c), gatewayprotocol.GetAPIKeyIDFromContext(c), account, sessionHash)
}

func httpWSSessionScopeForGroup(groupID, apiKeyID int64, account *domain.Account, sessionHash string) string {
	principal, _ := gatewayprotocol.DeriveOpenAISessionHashes(httpWSAccountIdentity(account))
	return fmt.Sprintf("g:%d:k:%d:a:%d:p:%s:s:%s", groupID, apiKeyID, account.ID, principal, sessionHash)
}

// 在交付握手元数据前验证续接归属。独占 lease 是读取和更新 socket
// checkpoint 的边界，等待连接时另一分支可能已经推进了该检查点。
func (a *openAIWSForwardAttempt) prepareHTTPWSSessionTurn(lease *openaiws.OpenAIWSConnLease) error {
	// 超过基线容量时直接发送完整历史，避免再解码并计算一整轮无用摘要。
	// 显式续接仍须走下方的父响应归属校验。
	if input, _ := a.payload["input"].([]any); len(input) > httpWSSessionMaxBaseline && a.previousResponseID == "" {
		a.httpWSSessionPlan = &HTTPWSSessionTurnPlan{Payload: a.resolvePayloadJSON(), Reason: "baseline_too_large"}
		return nil
	}
	var previous *openaiws.HTTPWSSessionCheckpoint
	if checkpoint, ok := lease.HTTPWSSessionCheckpoint(); ok {
		previous = &checkpoint
	}
	if a.previousResponseID != "" && a.sessionHash == "" && previous != nil {
		// A delta-only client may omit session headers. Its explicit response
		// anchor restores the socket's scope only inside the same group/key/account.
		if prefix := openAIHTTPWSSessionScope(a.c, a.account, ""); strings.HasPrefix(previous.Scope, prefix) {
			a.httpWSSessionScope = previous.Scope
		}
	}
	if a.previousResponseID != "" && !a.httpWSParentVerified && (previous == nil || previous.Scope != a.httpWSSessionScope || previous.ResponseID != a.previousResponseID) {
		return openaiws.WrapOpenAIWSFallback("http_ws_continuation_unavailable", errors.New("HTTP WebSocket continuation does not match this session's latest completed response; resend the complete input history"))
	}
	scope := a.httpWSSessionScope
	if a.sessionHash == "" {
		scope = ""
	}
	planned, err := planHTTPWSSessionTurn(a.resolvePayloadJSON(), scope, a.account.ID, previous, a.account.IsOpenAISIWC())
	if err != nil {
		return fmt.Errorf("plan HTTP WS session turn: %w", err)
	}
	if planned.Delta {
		var decoded map[string]any
		if err := decodeOpenAIJSONUseNumber(planned.Payload, &decoded); err != nil {
			return fmt.Errorf("decode HTTP WS session delta: %w", err)
		}
		a.payload, a.payloadJSON = decoded, planned.Payload
		a.previousResponseID = planned.PreviousResponseID
		a.previousResponseIDKind = ClassifyOpenAIPreviousResponseIDKind(a.previousResponseID)
	}
	a.httpWSSessionPlan = &planned
	openaiws.LogOpenAIWSModeDebug("http_session_turn account_id=%d conn_id=%s incremental=%v reason=%s", a.account.ID, lease.ConnID(), planned.Delta, planned.Reason)
	return nil
}

// 在预热和裁剪都完成后读实际业务帧；不记录工具名、会话标识或请求内容。
func (a *openAIWSForwardAttempt) recordHTTPWSFirstFrame(lease *openaiws.OpenAIWSConnLease) {
	frame := currentHTTPWSSession(a.c).firstFrame
	if frame == nil || frame.Parent != "" {
		return
	}
	frame.Plan = a.httpWSSessionPlan.Reason
	frame.Reused = lease.Reused()
	frame.PreferredHit = a.preferredConnID != "" && a.preferredConnID == lease.ConnID()
	switch {
	case a.prewarmContinuation:
		frame.Parent = "prewarm"
	case a.httpWSSessionPlan.Delta:
		frame.Parent = "delta"
	case a.previousResponseID != "":
		frame.Parent = "explicit"
	default:
		frame.Parent = "none"
	}
	if !hasOpenAIImageGenerationTool(a.payload) {
		frame.ImageTool = "none"
	} else if frame.ImageTool == "" {
		frame.ImageTool = "provided"
	}
	frame.ToolChoice = "default"
	if raw := a.payload["tool_choice"]; raw != nil {
		choice, _ := raw.(string)
		switch choice {
		case "auto", "required", "none":
			frame.ToolChoice = choice
		default:
			frame.ToolChoice = "other"
		}
	}
	a.c.Set(domain.OpsHTTPWSFirstFrameKey, frame)
}

var errHTTPWSFrameTooLarge = errors.New("HTTP WebSocket request exceeds the upstream frame limit")

func (s *OpenAIGatewayService) checkHTTPWSFrameSize(lease *openaiws.OpenAIWSConnLease, account *domain.Account, decision domain.OpenAIWSProtocolDecision, encoded []byte) error {
	// wsjson.Write 的 JSON 编码器在帧尾额外写一个换行。
	frameBytes := int64(len(encoded)) + 1
	if isOpenAIHTTPWSSSEAccelerationDecision(decision) && !account.IsOpenAISIWC() {
		limit := s.openAIHTTPWSSSEAccelerationConfig().SSEAccelerationMaxPayloadBytes
		if limit <= 0 {
			limit = config.DefaultOpenAIWSSSEAccelerationMaxPayloadBytes
		}
		if frameBytes > limit {
			return openaiws.WrapOpenAIWSFallback(openAIHTTPWSSessionSizeReason, errHTTPWSFrameTooLarge)
		}
	}
	if !s.openAIWSHTTPBridgeEnabled() {
		return nil
	}
	var threshold int64
	if limit, ok := lease.UpstreamMessageLimit(); ok {
		threshold, _ = openAIWSBridgeThresholdForLimit(s.openAIWSHTTPBridgeLocalThresholdBytesForAccount(account), limit)
	} else {
		threshold = s.openAIWSHTTPBridgeThresholdBytesForAccount(account)
	}
	if frameBytes >= threshold {
		return openaiws.WrapOpenAIWSFallback(openAIHTTPWSSessionSizeReason, errHTTPWSFrameTooLarge)
	}
	return nil
}
