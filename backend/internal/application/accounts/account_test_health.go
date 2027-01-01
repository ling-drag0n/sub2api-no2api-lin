package accounts

import (
	"context"
	"net/http"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

type QualityProbeHealth interface {
	HandleQualityProbeError(context.Context, *domain.Account, string, *gatewayprotocol.ProbeUpstreamError) time.Time
}

// 请求构造、网络和读流错误的附加信息可能含地址、查询参数或凭据，探针只保留本地错误类别。
func qualityProbeLocalError(ctx context.Context, message string) string {
	if context.Cause(ctx) == context.DeadlineExceeded || strings.Contains(message, "deadline exceeded") || strings.Contains(message, "timeout") {
		return "Quality probe timeout"
	}
	label, _, _ := strings.Cut(message, ": ")
	return label
}

// 人工连接测试允许根据上游限流信号恢复旧错误，质量探针不走这条路径。
func (s *AccountTestService) reconcileOpenAI429State(ctx context.Context, account *domain.Account, headers http.Header, body []byte) {
	if s == nil || s.accountRepo == nil || account == nil {
		return
	}

	appscheduler.PersistOpenAI429PlanType(ctx, s.accountRepo, account, body)

	resetAt := gatewayprotocol.OpenAI429AccountResetTime(account, headers, body)
	if resetAt == nil {
		return
	}

	if err := s.accountRepo.SetRateLimited(ctx, account.ID, *resetAt); err != nil {
		return
	}

	now := time.Now()
	account.RateLimitedAt = &now
	account.RateLimitResetAt = resetAt

	// 仅有 Retry-After 时先冷却，不据此认定旧的鉴权错误已经恢复。
	if account.IsOpenAIOAuth() && account.Status == domain.StatusError && gatewayprotocol.OpenAI429QuotaResetTime(headers, body) != nil {
		if err := s.accountRepo.ClearError(ctx, account.ID); err != nil {
			return
		}
		account.Status = domain.StatusActive
		account.ErrorMessage = ""
	}
}
