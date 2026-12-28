package gateway

import (
	"context"
	"testing"

	appscheduler "github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type openAI403CounterResetStub struct {
	resetCalls []int64
}

func (s *openAI403CounterResetStub) IncrementOpenAI403Count(context.Context, int64, int) (int64, error) {
	return 0, nil
}

func (s *openAI403CounterResetStub) ResetOpenAI403Count(_ context.Context, accountID int64) error {
	s.resetCalls = append(s.resetCalls, accountID)
	return nil
}

func TestOpenAIGatewayServiceRecordUsage_FailedWSBillsWithoutResetting403(t *testing.T) {
	counter := &openAI403CounterResetStub{}
	rateLimitSvc := appscheduler.NewRateLimitService(nil, nil, nil, nil, nil)
	rateLimitSvc.SetOpenAI403CounterCache(counter)
	usageRepo := &testutil.OpenAIRecordUsageLogRepoStub{Inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &domain.UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.rateLimitService = nilcontract.Normalize[GatewayRateLimitPolicy](rateLimitSvc)

	err := svc.RecordUsage(t.Context(), &OpenAIRecordUsageInput{
		Result: &domain.OpenAIForwardResult{
			RequestID: "resp_metered_error", Model: "gpt-5.1", OpenAIWSMode: true,
			UpstreamTerminalEvent: "error",
			Usage:                 domain.OpenAIUsage{InputTokens: 11, CacheReadInputTokens: 4, OutputTokens: 3},
		},
		APIKey:  &domain.APIKey{ID: 1001, Group: &domain.Group{RateMultiplier: 1}},
		User:    &domain.User{ID: 2001},
		Account: &domain.Account{ID: 777, Platform: domain.PlatformOpenAI},
	})
	require.NoError(t, err)
	require.Empty(t, counter.resetCalls)
	require.Equal(t, 1, usageRepo.Calls)
	require.Equal(t, 1, billingRepo.calls)
	require.Positive(t, billingRepo.lastCmd.BalanceCost)
	require.Equal(t, usageRepo.LastLog.ActualCost, billingRepo.lastCmd.BalanceCost)
}

func TestOpenAIGatewayServiceRecordUsage_ResetsOpenAI403CounterForZeroUsage(t *testing.T) {
	counter := &openAI403CounterResetStub{}
	rateLimitSvc := appscheduler.NewRateLimitService(nil, nil, nil, nil, nil)
	rateLimitSvc.SetOpenAI403CounterCache(counter)

	usageRepo := &testutil.OpenAIRecordUsageLogRepoStub{Inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &domain.UsageBillingApplyResult{Applied: true}}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, userRepo, subRepo, nil)
	svc.rateLimitService = nilcontract.Normalize[GatewayRateLimitPolicy](rateLimitSvc)

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &domain.OpenAIForwardResult{
			RequestID: "resp_zero_usage_reset_403",
			Model:     "gpt-5.1",
		},
		APIKey:  &domain.APIKey{ID: 1001, Group: &domain.Group{RateMultiplier: 1}},
		User:    &domain.User{ID: 2001},
		Account: &domain.Account{ID: 777, Platform: domain.PlatformOpenAI},
	})

	require.NoError(t, err)
	require.Equal(t, []int64{777}, counter.resetCalls)
	require.Equal(t, 1, usageRepo.Calls)
}
