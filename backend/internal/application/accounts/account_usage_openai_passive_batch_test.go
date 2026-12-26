package accounts

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

func TestGetPassiveUsageBatchUsesPersistedSnapshotsAndTwoWindowBatches(t *testing.T) {
	repo := &accountUsageByStartBatchRepoStub{batchResult: map[int64]*usagestats.AccountStats{
		41: {Requests: 3, StandardCost: 1.25},
	}}
	service := &AccountUsageService{usageLogRepo: repo}
	accounts := []*domain.Account{
		{ID: 41, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Extra: map[string]any{
			"codex_5h_used_percent": 25.0,
		}},
		{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey},
	}

	usage := service.GetPassiveUsageBatch(context.Background(), accounts)

	require.Len(t, usage, 1)
	require.NotNil(t, usage[41].FiveHour)
	require.Equal(t, 25.0, usage[41].FiveHour.Utilization)
	require.EqualValues(t, 3, usage[41].FiveHour.WindowStats.Requests)
	require.Equal(t, int64(2), repo.batchCalls.Load())
	require.Zero(t, repo.singleCalls.Load())

	repo.batchResult, repo.batchErr = nil, context.DeadlineExceeded
	usage = service.GetPassiveUsageBatch(t.Context(), accounts)
	require.Equal(t, 25.0, usage[41].FiveHour.Utilization)
	require.Nil(t, usage[41].FiveHour.WindowStats)
	require.Zero(t, repo.singleCalls.Load())
}
