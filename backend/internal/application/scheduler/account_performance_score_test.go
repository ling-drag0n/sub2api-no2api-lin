package scheduler

import (
	"context"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

type performanceRankingPolicy struct {
	OpenAIAccountSchedulingPolicy
}

func (performanceRankingPolicy) OpenAIWSLBTopKForRequest(context.Context) int { return 1 }

func (performanceRankingPolicy) OpenAIWSSchedulerWeightsForRequest(context.Context) gatewayprotocol.GatewayOpenAIWSSchedulerScoreWeightsView {
	return OpenAIWSSchedulerWeightsFromConfig(nil)
}

func TestAccountPerformanceScoresMatchSchedulerAndPreservePriority(t *testing.T) {
	t.Cleanup(gatewayprotocol.ClearAccountPerformanceScores)
	a := &domain.Account{ID: 97101, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey}
	b := &domain.Account{ID: 97102, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey}
	accounts := []*domain.Account{a, b}
	scheduler := &DefaultOpenAIAccountScheduler{policy: performanceRankingPolicy{}}
	before := BuildOpenAIAccountSchedulerScoreSnapshot(accounts, nil)
	now := time.Now()
	row := func(rate float64) *usagestats.AccountPerformanceStats {
		return &usagestats.AccountPerformanceStats{CapturedAt: now, WindowMinutes: 60, CacheSamples: 8, AvgCacheHitRate: &rate}
	}
	policy := appsettings.AccountPerformancePolicy{SchedulingEnabled: true, WindowMinutes: 60, MinSamples: 5, CacheWeight: 20}
	var scores gatewayprotocol.AccountPerformanceScoreBuilder
	scores.AddPage(policy, map[int64]*usagestats.AccountPerformanceStats{a.ID: row(0), b.ID: row(1)}, now)
	scores.Publish()
	shown := BuildOpenAIAccountSchedulerScoreSnapshot(accounts, nil)
	require.Equal(t, before[a.ID].BaseScore-10, shown[a.ID].BaseScore)
	require.Equal(t, before[b.ID].BaseScore+10, shown[b.ID].BaseScore)
	req := domain.OpenAIAccountScheduleRequest{}
	plan := scheduler.BuildOpenAIAccountLoadPlan(t.Context(), req, accounts, nil)
	for _, candidate := range plan.Candidates {
		require.Equal(t, shown[candidate.Account.ID].BaseScore, candidate.Score)
	}
	require.Equal(t, b.ID, plan.SelectionOrder[0].Account.ID)
	weights := OpenAIWSSchedulerWeightsFromConfig(nil)
	sticky := gatewayprotocol.InternalBuildOpenAIAccountSchedulerScoreSnapshot(accounts, nil, weights, true, gatewayprotocol.DefaultOpenAISchedulingRatePolicy())
	plan = scheduler.BuildOpenAIAccountLoadPlan(t.Context(), domain.OpenAIAccountScheduleRequest{
		StickyWeighted: true, StickyAccountID: a.ID, StickyPreviousAccountID: a.ID, PreviousResponseCanMove: true,
	}, accounts, nil)
	for _, candidate := range plan.Candidates {
		if candidate.Account.ID == a.ID {
			require.Equal(t, sticky[a.ID].StickyScore, candidate.Score)
			require.Equal(t, shown[a.ID].BaseScore+weights.Previous+weights.SessionSticky, candidate.Score)
		}
	}
	// 即使分数差距很大，也不能跨越显式账号优先级或重新引入已过滤账号。
	b.Priority = 2
	plan = scheduler.BuildOpenAIAccountLoadPlan(t.Context(), req, accounts, nil)
	require.Equal(t, a.ID, plan.SelectionOrder[0].Account.ID)
	plan = scheduler.BuildOpenAIAccountLoadPlan(t.Context(), req, accounts[:1], nil)
	require.Len(t, plan.SelectionOrder, 1)
	require.Equal(t, a.ID, plan.SelectionOrder[0].Account.ID)
}
