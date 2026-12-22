package openai

import (
	"context"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
)

type openAIAutoResetCreditCandidate struct{ ID, ExpiresAt string }
type openAIAutoResetUsage struct {
	FetchedAt             int64
	RateLimit             *gatewayprotocol.OpenAIRateLimit
	RateLimitResetCredits *gatewayprotocol.OpenAIRateLimitResetCredits
	snapshot              *gatewayprotocol.OpenAIQuotaUsage
	autoResetCandidates   []openAIAutoResetCreditCandidate
}
type autoResetCandidateCollectorKey struct{}
type autoResetCandidateCollector struct {
	candidates []openAIAutoResetCreditCandidate
}

func captureAutoResetCandidates(ctx context.Context, details *openAIRateLimitResetCreditDetails) {
	if collector, _ := ctx.Value(autoResetCandidateCollectorKey{}).(*autoResetCandidateCollector); collector != nil && details != nil {
		collector.candidates = details.AutoResetCandidates
	}
}
func (s *OpenAIQuotaService) QueryAutoResetUsage(ctx context.Context, accountID int64) (*openAIAutoResetUsage, error) {
	collector := &autoResetCandidateCollector{}
	usage, err := s.QueryUsage(context.WithValue(ctx, autoResetCandidateCollectorKey{}, collector), accountID)
	if err != nil || usage == nil {
		return nil, err
	}
	return &openAIAutoResetUsage{FetchedAt: usage.FetchedAt, RateLimit: usage.RateLimit, RateLimitResetCredits: usage.RateLimitResetCredits, snapshot: usage, autoResetCandidates: collector.candidates}, nil
}

type openAIAutoResetPostResult struct {
	WarningCode string
	Quota       *openAIAutoResetUsage
}

func (s *OpenAIQuotaAutoResetService) postReset(ctx context.Context, accountID int64) openAIAutoResetPostResult {
	// 即使兑换结果来自幂等回放，也只用本次回读的额度判断是否可恢复。
	usage, err := s.quota.QueryAutoResetUsage(ctx, accountID)
	if err != nil || usage == nil {
		return openAIAutoResetPostResult{WarningCode: "reset_credit_cache_refresh_failed"}
	}
	result := openAIAutoResetPostResult{Quota: usage}
	snapshot := usage.publicUsage()
	usageErr := s.quota.CacheResetCreditsSnapshot(ctx, accountID, usage.RateLimitResetCredits)
	snapshotErr := s.quota.CacheRateLimitSnapshot(ctx, accountID, snapshot)
	if usageErr != nil || snapshotErr != nil {
		result.WarningCode = "reset_credit_cache_refresh_failed"
	}
	if s.recoverer == nil {
		result.WarningCode = "reset_credit_account_recovery_failed"
	} else if _, _, err := s.recoverer.MaybeAutoEnableOpenAIAccountAfterQuotaQuery(ctx, accountID, snapshot); err != nil {
		result.WarningCode = "reset_credit_account_recovery_failed"
	}
	return result
}

func (u *openAIAutoResetUsage) publicUsage() *gatewayprotocol.OpenAIQuotaUsage {
	if u == nil {
		return nil
	}
	if u.snapshot != nil {
		return u.snapshot
	}
	return &gatewayprotocol.OpenAIQuotaUsage{FetchedAt: u.FetchedAt, RateLimit: u.RateLimit, RateLimitResetCredits: u.RateLimitResetCredits}
}
