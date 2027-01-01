//go:build unit

package gateway

import (
	"context"
	"net/http"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type prewarmQuotaRepo struct {
	testutil.RateLimitAccountRepoStub
	target gatewayprotocol.OpenAIUsageSnapshotTarget
}

func (r *prewarmQuotaRepo) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	r.target = target
	return true, r.UpdateExtra(ctx, target.AccountID, updates)
}

func TestCodexPrewarmContinuation429UsesNormalSchedulingPolicy(t *testing.T) {
	repo := &prewarmQuotaRepo{}
	rateSvc := appscheduler.NewRateLimitService(repo, nil, nil, nil, nil)
	gateway := &OpenAIGatewayService{rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](rateSvc)}
	account := &domain.Account{
		ID:          126,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"plan_type":                  "plus",
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{
				map[string]any{
					"error_code":       float64(http.StatusTooManyRequests),
					"keywords":         []any{"limit reached"},
					"duration_minutes": float64(30),
				},
			},
		},
		Extra: map[string]any{domain.CodexPrewarmContinuationExtraKey: true},
	}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "7200")
	headers.Set("x-codex-primary-window-minutes", "10080")
	body := []byte(`{"error":{"type":"usage_limit_reached","message":"limit reached","plan_type":"free"}}`)

	shouldDisable := gateway.handleOpenAIAccountUpstreamError(
		context.Background(), account, http.StatusTooManyRequests, headers, body, "gpt-5.5",
	)

	require.True(t, shouldDisable)
	require.Zero(t, repo.RateLimitedCalls)
	require.Equal(t, 1, repo.ModelRateLimitCalls)
	require.Equal(t, "gpt-5.5", repo.LastModelRateScope)
	require.Zero(t, repo.TempCalls)
	require.Zero(t, repo.SetErrorCalls)
	require.False(t, gateway.IsOpenAIAccountRuntimeBlocked(account))
	require.Equal(t, 1, repo.UpdateExtraCalls, "Codex usage headers remain observational")
	require.Equal(t, account.ID, repo.target.OwnerID)
	require.Equal(t, 100.0, repo.LastExtraUpdates["codex_7d_used_percent"])
	require.Equal(t, "free", account.Credentials["plan_type"])
}
