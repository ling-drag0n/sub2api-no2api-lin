package tokenrefresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	refresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

type openAIRefreshBlockPreparer interface {
	PrepareOpenAIRefreshBlock(account *domain.Account, until time.Time, reason string) func()
}

func (s *TokenRefreshService) SetOpenAIAuthorizationFailureSink(sink ports.OpenAIAuthorizationFailureSink) {
	if s != nil {
		s.authFailureMu.Lock()
		s.authFailureSink = sink
		s.authFailureMu.Unlock()
	}
}

func (s *TokenRefreshService) handoffOpenAIAuthorizationFailure(ctx context.Context, account *domain.Account, reason string) (bool, error) {
	if s == nil || account == nil || !account.IsOpenAIOAuth() || account.IsCredentialShadow() ||
		account.IsOpenAIPersonalAccessToken() || account.IsOpenAIAgentIdentity() {
		return false, nil
	}
	s.authFailureMu.RLock()
	sink := s.authFailureSink
	s.authFailureMu.RUnlock()
	if sink == nil {
		return false, nil
	}
	return sink.HandleAuthorizationFailure(ctx, account, reason)
}

func (s *TokenRefreshService) prepareRefreshBlock(account *domain.Account, until time.Time) func() {
	reason := "token_refresh_non_retryable"
	if !until.IsZero() {
		reason = "token_refresh_retry_exhausted"
	}
	if blocker, ok := s.runtimeBlocker.(openAIRefreshBlockPreparer); ok && account.IsOpenAIOAuth() {
		return blocker.PrepareOpenAIRefreshBlock(account, until, reason)
	}
	return func() { s.notifyAccountSchedulingBlocked(account, until, reason) }
}

// 只允许本次刷新实际使用的账号快照认领失败。until 为零表示永久错误，
// 非零时仅延长临时冷却。旧请求不得在人工修复后重写状态或发布停调。
func (s *TokenRefreshService) persistOpenAIRefreshFailure(ctx context.Context, account *domain.Account, until time.Time, message string, cause error) error {
	// Permanent OpenAI refresh failures are the explicit terminal signal for
	// external reauthorization. Give a registered account the first chance to
	// atomically capture the failure and queue recovery; an unregistered account
	// falls through to the historical SetError path.
	if until.IsZero() {
		_, code := gatewayprotocol.OpenAIRefreshRejection(cause)
		reason := gatewayprotocol.OpenAIGuardRejectionReason(code)
		if reason == "" {
			reason = "refresh_failed"
		}
		handled, handoffErr := s.handoffOpenAIAuthorizationFailure(ctx, account, reason)
		if handoffErr != nil {
			slog.Error("token_refresh.authorization_guard_handoff_failed",
				"account_id", account.ID,
				"reason", reason,
				"error", handoffErr,
			)
		} else if handled {
			return nil
		}
	}
	// 写库前记录本机代次，但直到条件写成功才发布短时停调。
	publishBlock := s.prepareRefreshBlock(account, until)
	var applied bool
	var err error
	switch {
	case !until.IsZero():
		repo, ok := s.accountRepo.(ports.OpenAIOAuthRefreshCooldownRepository)
		if !ok {
			return &refresh.ProviderConfigurationRefreshError{Err: errors.New("OpenAI OAuth conditional cooldown repository is not configured")}
		}
		applied, err = repo.SetOpenAIOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, account.ID, account.Credentials, account.ProxyID, until, message)
	default:
		repo, ok := s.accountRepo.(ports.OpenAIOAuthErrorRepository)
		if !ok {
			return &refresh.ProviderConfigurationRefreshError{Err: errors.New("OpenAI OAuth conditional error repository is not configured")}
		}
		applied, err = repo.SetOpenAIOAuthErrorIfCredentialsUnchanged(ctx, account.ID, account.Credentials, account.ProxyID, message)
	}
	if err != nil {
		return &refresh.ProviderCycleContainmentRefreshError{
			Err: fmt.Errorf("failed to conditionally persist %s OAuth refresh failure: %w", account.Platform, err),
		}
	}
	if !applied {
		slog.Info("token_refresh.conditional_failure_skipped", "account_id", account.ID, "platform", account.Platform, "temporary", !until.IsZero())
		return ErrRefreshSkipped
	}
	publishBlock()
	return nil
}
