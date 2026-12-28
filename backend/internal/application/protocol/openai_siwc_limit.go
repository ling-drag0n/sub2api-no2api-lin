package protocol

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/tidwall/gjson"
)

const SIWCUsageLimitCode = "subscription_sharing_usage_limit_exceeded"

// 只信任完整错误信封的机器码。正常输出、用户文本及普通 429 均不改变调度。
func IsSIWCUsageLimitError(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	event := gjson.Parse(RequestJSONReadOnlyString(body))
	if event.Get("status").Str == "completed" || event.Get("response.status").Str == "completed" {
		return false
	}
	switch event.Get("type").String() {
	case "error", "invalid_request_error":
		if code := event.Get("code"); code.Type == gjson.String && strings.TrimSpace(code.Str) == SIWCUsageLimitCode {
			return true
		}
	case "", "response.failed":
	case "response":
		if event.Get("status").String() != "failed" {
			return false
		}
	default:
		return false
	}
	for _, path := range []string{"error.code", "response.error.code", "error.upstream_error.code", "detail.code"} {
		if code := event.Get(path); code.Type == gjson.String && strings.TrimSpace(code.Str) == SIWCUsageLimitCode {
			return true
		}
	}
	return false
}

type siwcPauseWriter interface {
	PauseSIWCUsageLimit(context.Context, *domain.Account) error
}

// PauseSIWCUsageLimit 仅处理已确认的共享额度错误。停调与探针、请求的生命周期分离。
func PauseSIWCUsageLimit(ctx context.Context, repo ports.AccountRepository, account *domain.Account) error {
	if !account.IsOpenAISIWC() || account.IsCredentialShadow() || account.ID <= 0 || !account.Schedulable || account.Status != domain.StatusActive {
		return domain.ErrAccountPauseSuperseded
	}
	writer, ok := repo.(siwcPauseWriter)
	if !ok {
		slog.Warn("siwc.pause_writer_unavailable", "account_id", account.ID)
		return errors.New("SIWC pause storage unavailable")
	}
	writeCtx, cancel := OpenAIAccountStateContext(ctx)
	defer cancel()
	if err := writer.PauseSIWCUsageLimit(writeCtx, account); err != nil {
		if !errors.Is(err, domain.ErrAccountPauseSuperseded) {
			slog.Warn("siwc.usage_limit_pause_failed", "account_id", account.ID)
		}
		return err
	}
	slog.Info("siwc.usage_limit_paused", "account_id", account.ID)
	return nil
}
