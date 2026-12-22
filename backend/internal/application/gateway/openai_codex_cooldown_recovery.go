package gateway

import (
	"context"
	"log/slog"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// 额度头没有模型归属，也可能来自失败响应。只有同一模型确实成功，
// 才能提前撤销请求前已观察到的本地兜底；上游明确给出的等待时间始终保留。
func (s *OpenAIGatewayService) recoverCodexModelFallback(ctx context.Context, accountID int64, observed domain.ModelRateLimitSnapshot, result *domain.OpenAIForwardResult) {
	if observed.Reason != scheduler.OpenAIModelFallbackReason || result == nil ||
		!result.SucceededForScheduling() || result.UpstreamResponseModelConflict || result.ClientDisconnect {
		return
	}
	model := result.UpstreamModel
	if model == "" {
		model = result.Model
	}
	if model == "" || model != observed.Scope || result.UpstreamResponseModel != model {
		return
	}
	until, err := time.Parse(time.RFC3339, observed.RateLimitResetAt)
	if err != nil || !until.After(time.Now()) {
		return
	}
	if repo, ok := s.accountRepo.(scheduler.ModelRateLimitConditionalClearer); ok {
		if _, err := repo.ClearModelRateLimitIfUnchanged(ctx, accountID, observed); err != nil {
			slog.Warn("openai_model_fallback_recovery_failed", "account_id", accountID, "error", err)
		}
	}
}
