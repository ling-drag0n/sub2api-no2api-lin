package gateway

import (
	"context"
	"errors"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
)

func (s *OpenAIGatewayService) forwardOpenAIWSV2(
	ctx context.Context,
	c *gin.Context,
	account *domain.Account,
	reqBody map[string]any,
	token string,
	decision domain.OpenAIWSProtocolDecision,
	isCodexCLI bool,
	reqStream bool,
	originalModel string,
	mappedModel string,
	startTime time.Time,
	attempt int,
	lastFailureReason string,
	agentTaskRecoveryTried *bool,
	fingerprintIDs *codexFingerprintIDs,
	allowAuthRecovery bool,
) (*domain.OpenAIForwardResult, error) {
	if s == nil || account == nil {
		return nil, openaiws.WrapOpenAIWSFallback("invalid_state", errors.New("service or account is nil"))
	}

	attemptState := openAIWSForwardAttempt{
		service: s, ctx: ctx, c: c, account: account, decision: decision,
		stream: reqStream, isCodexCLI: isCodexCLI, originalModel: originalModel,
		mappedModel: mappedModel, startTime: startTime, fingerprintIDs: fingerprintIDs,
		allowAuthRecovery: allowAuthRecovery,
		visibleOutputTTFT: s.useOpenAIVisibleOutputTTFT(ctx),
	}
	if err := attemptState.prepare(reqBody, token, attempt, lastFailureReason); err != nil {
		return nil, err
	}

	acquireCtx, acquireCancel := context.WithTimeout(ctx, s.openAIWSAcquireTimeout())
	defer acquireCancel()
	lease, err := attemptState.acquire(acquireCtx, agentTaskRecoveryTried)
	if err != nil {
		return nil, err
	}
	relay := openAIWSResponseRelay{
		openAIWSForwardAttempt: &attemptState,
		lease:                  lease,
	}
	defer func() {
		if !relay.cleanExit && (!attemptState.httpWSSession || attemptState.requestWriteStarted) {
			lease.MarkBroken()
		}
		lease.Release()
	}()

	if attemptState.httpWSSession {
		if err := attemptState.prepareHTTPWSSessionTurn(lease); err != nil {
			return nil, err
		}
	}
	// 握手可能刚下发更小的上限。Full 先裁剪，两个模式都在预热前检查实际帧。
	if isOpenAIHTTPWSClientBridgeDecision(decision) {
		if err := s.checkHTTPWSFrameSize(lease, account, decision, attemptState.resolvePayloadJSON()); err != nil {
			relay.cleanExit = true
			return nil, err
		}
	}
	attemptState.observeHandshake(lease)
	if err := attemptState.sendRequest(lease, reqBody); err != nil {
		relay.cleanExit = errors.Is(err, errHTTPWSFrameTooLarge)
		return nil, err
	}
	result, err := relay.run(reqBody)
	// 已输出的轮次不再重试。等投影器排空后，以客户端实际收到的序号收尾。
	if relay.wroteDownstream && !relay.clientDisconnected && errors.Is(err, ErrOpenAIUpstreamStreamTruncated) {
		writeHTTPWSTruncatedResponse(c, account, relay.delivered)
	}
	return result, err
}
