package handler

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"

	coderws "github.com/coder/websocket"
	"go.uber.org/zap"
)

func openAIWSConcurrencyCloseStatus(err error) coderws.StatusCode {
	status, _, _ := concurrencyErrorResponse(err, "request")
	if status == http.StatusTooManyRequests {
		return coderws.StatusTryAgainLater
	}
	return coderws.StatusInternalError
}

func normalizeOpenAIWSBootstrapBeforeScheduling(reqLog *zap.Logger, payload []byte) []byte {
	normalized, bootstrapKind, changed := apicompat.NormalizeCodexCallOutputBootstrap(payload)
	if !changed {
		return payload
	}
	if reqLog != nil {
		reqLog.Info("openai.websocket_codex_bootstrap_normalized",
			zap.String("kind", bootstrapKind),
			zap.String("normalization", "call_output_to_user_message"),
		)
	}
	return normalized
}

// isOpenAIWSClientEarlyDisconnect reports whether ReadOpenAIWSClientMessage
// ended because the client closed/dropped the socket or canceled the request
// before sending the first frame (as opposed to the server's read timeout or a
// frame/size protocol violation).
func isOpenAIWSClientEarlyDisconnect(err error) bool {
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	switch coderws.CloseStatus(err) {
	case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
		return true
	default:
		return false
	}
}
