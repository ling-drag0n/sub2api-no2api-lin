package openai

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type openAIQuotaCacheRepo struct {
	ports.AccountRepository
	updates map[int64]map[string]any
	err     error
}

func (r *openAIQuotaCacheRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	if r.err != nil {
		return r.err
	}
	if r.updates == nil {
		r.updates = make(map[int64]map[string]any)
	}
	r.updates[id] = updates
	return nil
}

func (r *openAIQuotaCacheRepo) SaveOpenAIUsageSnapshot(ctx context.Context, target gatewayprotocol.OpenAIUsageSnapshotTarget, updates map[string]any) (bool, error) {
	return true, r.UpdateExtra(ctx, target.AccountID, updates)
}

func TestQuotaSnapshotDistinguishesMissingAndExpiredReset(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	usage := &gatewayprotocol.OpenAIQuotaUsage{
		FetchedAt: now.Unix(),
		RateLimitsByLimitID: map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket{
			"codex": {
				Primary:   &gatewayprotocol.OpenAIAppServerRateLimitWindow{UsedPercent: 100, WindowDurationMins: 300},
				Secondary: &gatewayprotocol.OpenAIAppServerRateLimitWindow{UsedPercent: 100, WindowDurationMins: 10080, ResetsAt: now.Unix() - 10},
			},
		},
	}
	updates := codexMainWindowUpdates(usage, now)
	require.EqualValues(t, 100, updates["codex_5h_used_percent"])
	require.Contains(t, updates, "codex_5h_reset_at")
	require.Nil(t, updates["codex_5h_reset_at"])
	require.Nil(t, updates["codex_5h_reset_after_seconds"])
	require.False(t, gatewayprotocol.OpenAIQuotaWindowReset(updates, "5h", now))
	require.True(t, gatewayprotocol.OpenAIQuotaWindowReset(updates, "7d", now))
}

func TestCacheRateLimitSnapshotProjectsOnlySelectedWindow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		shadow   bool
		hasSpark bool
		want     float64
	}{
		{"parent", false, true, 14},
		{"spark", true, true, 75},
		{"missing spark", true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIQuotaCacheRepo{}
			svc := &OpenAIQuotaService{accountRepo: repo}
			at := time.Now().Unix()
			observed := time.Unix(at, 800123456).UTC()
			usage := &gatewayprotocol.OpenAIQuotaUsage{
				ObservedAt: observed,
				FetchedAt:  at,
				RateLimit: &gatewayprotocol.OpenAIRateLimit{PrimaryWindow: &gatewayprotocol.OpenAIRateLimitWindow{
					LimitWindowSeconds: 18000, ResetAt: at + 600, UsedPercent: 14,
				}},
			}
			if tc.hasSpark {
				usage.AdditionalRateLimits = []gatewayprotocol.OpenAIAdditionalRateLimit{{
					MeteredFeature: "codex_bengalfox",
					RateLimit: &gatewayprotocol.OpenAIRateLimit{PrimaryWindow: &gatewayprotocol.OpenAIRateLimitWindow{
						LimitWindowSeconds: 18000, ResetAfterSeconds: 60, UsedPercent: 75,
					}},
				}}
			}
			id := int64(42)
			if tc.shadow {
				id = 43
			}
			usage.SnapshotTarget = gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: id, OwnerID: 42, Workspace: "private-workspace"}
			raw, err := json.Marshal(usage)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "private-workspace")
			require.Contains(t, string(raw), observed.Format(time.RFC3339Nano))
			require.NoError(t, svc.CacheRateLimitSnapshot(t.Context(), id, usage))
			updates := repo.updates[id]
			if tc.want == 0 {
				require.NotContains(t, updates, "codex_5h_used_percent")
				require.Nil(t, updates[openAIQuotaRateLimitSnapshotKey])
			} else {
				require.EqualValues(t, tc.want, updates["codex_5h_used_percent"])
				require.Equal(t, observed.Format(time.RFC3339Nano), updates["codex_usage_updated_at"])
				raw, err := json.Marshal(updates[openAIQuotaRateLimitSnapshotKey])
				require.NoError(t, err)
				var replay gatewayprotocol.OpenAIQuotaUsage
				require.NoError(t, json.Unmarshal(raw, &replay))
				require.Equal(t, observed, replay.ObservedAt)
				require.Equal(t, at, replay.FetchedAt)
				if tc.shadow {
					probe := BuildCodexSparkWindowExtraUpdates(usage, time.Unix(at, 0))
					require.Equal(t, updates["codex_5h_observed_at"], probe["codex_5h_observed_at"])
					require.Nil(t, replay.RateLimit)
					require.Equal(t, usage.AdditionalRateLimits, replay.AdditionalRateLimits)
				}
			}
			require.NotContains(t, updates, "model_rate_limits")
		})
	}
}

func TestSparkPushSnapshotKeepsOnlySparkAndItsAbsoluteReset(t *testing.T) {
	repo := &openAIQuotaCacheRepo{}
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: 43, OwnerID: 42}
	now := time.Now().Unix()
	usage := &gatewayprotocol.OpenAIQuotaUsage{
		FetchedAt: now,
		RateLimitsByLimitID: map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket{
			"codex": {LimitID: "codex"},
			"codex_bengalfox": {LimitID: "codex_bengalfox", Primary: &gatewayprotocol.OpenAIAppServerRateLimitWindow{
				UsedPercent: 72, WindowDurationMins: 300, ResetsAt: now + 600,
			}},
		},
	}
	require.NoError(t, persistUsagePushSnapshot(t.Context(), repo, target, usage))
	updates := repo.updates[43]
	snapshot, ok := updates[openAIQuotaRateLimitSnapshotKey].(*OpenAIRateLimitSnapshot)
	require.True(t, ok)
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "observed_at", "旧数据不编造精确时间")
	require.Len(t, snapshot.RateLimitsByLimitID, 1)
	require.Contains(t, snapshot.RateLimitsByLimitID, "codex_bengalfox")
	require.EqualValues(t, 72, updates["codex_5h_used_percent"])
	require.EqualValues(t, 600, updates["codex_5h_reset_after_seconds"])
	require.Len(t, usage.RateLimitsByLimitID, 2)
}

func TestCacheResetCreditsSnapshot(t *testing.T) {
	t.Run("complete snapshot is persisted", func(t *testing.T) {
		repo := &openAIQuotaCacheRepo{}
		svc := &OpenAIQuotaService{accountRepo: repo}
		credits := &gatewayprotocol.OpenAIRateLimitResetCredits{
			AvailableCount: 1,
			Credits:        []gatewayprotocol.OpenAIRateLimitResetCreditDetail{{ExpiresAt: "2026-08-04T00:00:00Z"}},
		}

		require.NoError(t, svc.CacheResetCreditsSnapshot(context.Background(), 42, credits))
		require.Equal(t, credits, repo.updates[42][openAIQuotaResetCreditsKey])
	})

	t.Run("zero count allows an empty expiration list", func(t *testing.T) {
		repo := &openAIQuotaCacheRepo{}
		svc := &OpenAIQuotaService{accountRepo: repo}
		credits := &gatewayprotocol.OpenAIRateLimitResetCredits{AvailableCount: 0}

		require.NoError(t, svc.CacheResetCreditsSnapshot(context.Background(), 42, credits))
		require.Equal(t, credits, repo.updates[42][openAIQuotaResetCreditsKey])
	})

	for _, tc := range []struct {
		name    string
		credits *gatewayprotocol.OpenAIRateLimitResetCredits
	}{
		{name: "nil snapshot", credits: nil},
		{name: "positive count without expirations", credits: &gatewayprotocol.OpenAIRateLimitResetCredits{AvailableCount: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIQuotaCacheRepo{}
			svc := &OpenAIQuotaService{accountRepo: repo}

			require.Error(t, svc.CacheResetCreditsSnapshot(context.Background(), 42, tc.credits))
			require.Empty(t, repo.updates)
		})
	}

	t.Run("repository error is preserved as cause", func(t *testing.T) {
		repoErr := errors.New("database unavailable")
		repo := &openAIQuotaCacheRepo{err: repoErr}
		svc := &OpenAIQuotaService{accountRepo: repo}

		err := svc.CacheResetCreditsSnapshot(context.Background(), 42, &gatewayprotocol.OpenAIRateLimitResetCredits{
			AvailableCount: 1,
			Credits:        []gatewayprotocol.OpenAIRateLimitResetCreditDetail{{ExpiresAt: "2026-08-04T00:00:00Z"}},
		})

		require.ErrorIs(t, err, repoErr)
	})
}

func TestCacheRateLimitSnapshot(t *testing.T) {
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: 42, OwnerID: 42}
	t.Run("persists the main bucket and scheduling window without token history", func(t *testing.T) {
		repo := &openAIQuotaCacheRepo{}
		svc := &OpenAIQuotaService{accountRepo: repo}
		usage := &gatewayprotocol.OpenAIQuotaUsage{
			SnapshotTarget: target,
			FetchedAt:      123,
			RateLimitsByLimitID: map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket{
				"codex": {
					LimitID: "codex",
					Primary: &gatewayprotocol.OpenAIAppServerRateLimitWindow{UsedPercent: 77, WindowDurationMins: 10080, ResetsAt: 1730947200},
				},
			},
			ServerTokenUsage: &gatewayprotocol.OpenAIServerTokenUsage{Summary: gatewayprotocol.OpenAITokenUsageSummary{LifetimeTokens: testutil.Int64Ptr(999)}},
		}

		require.NoError(t, svc.CacheRateLimitSnapshot(context.Background(), 42, usage))
		got, ok := repo.updates[42][openAIQuotaRateLimitSnapshotKey].(*OpenAIRateLimitSnapshot)
		require.True(t, ok)
		require.Equal(t, int64(123), got.FetchedAt)
		require.Equal(t, float64(77), got.RateLimitsByLimitID["codex"].Primary.UsedPercent)
		require.EqualValues(t, 77, repo.updates[42]["codex_7d_used_percent"])
	})

	t.Run("clears an old snapshot when no bucket is returned", func(t *testing.T) {
		repo := &openAIQuotaCacheRepo{}
		svc := &OpenAIQuotaService{accountRepo: repo}

		require.NoError(t, svc.CacheRateLimitSnapshot(context.Background(), 42, &gatewayprotocol.OpenAIQuotaUsage{SnapshotTarget: target}))
		value, exists := repo.updates[42][openAIQuotaRateLimitSnapshotKey]
		require.True(t, exists)
		require.Nil(t, value)
	})

	t.Run("wraps repository errors", func(t *testing.T) {
		repoErr := errors.New("database unavailable")
		repo := &openAIQuotaCacheRepo{err: repoErr}
		svc := &OpenAIQuotaService{accountRepo: repo}

		err := svc.CacheRateLimitSnapshot(context.Background(), 42, &gatewayprotocol.OpenAIQuotaUsage{
			SnapshotTarget: target,
			RateLimitsByLimitID: map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket{
				"codex": {LimitID: "codex"},
			},
		})
		require.ErrorIs(t, err, repoErr)
	})
}

func TestCacheRateLimitSnapshotStoresCreditsBalance(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want *OpenAICredits
	}{
		{name: "decimal string", raw: `{"has_credits":true,"unlimited":false,"balance":"12.50"}`, want: &OpenAICredits{HasCredits: true, Balance: creditsBalancePtr("12.50")}},
		{name: "numeric balance", raw: `{"has_credits":true,"unlimited":false,"balance":7}`, want: &OpenAICredits{HasCredits: true, Balance: creditsBalancePtr("7")}},
		{name: "unlimited", raw: `{"has_credits":true,"unlimited":true,"balance":null}`, want: &OpenAICredits{HasCredits: true, Unlimited: true}},
		{name: "absent", raw: ``, want: nil},
		{name: "malformed", raw: `{"balance":"1"}`, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIQuotaCacheRepo{}
			svc := &OpenAIQuotaService{accountRepo: repo}
			usage := &gatewayprotocol.OpenAIQuotaUsage{FetchedAt: 1700000000, SnapshotTarget: gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: 42, OwnerID: 42}}
			if tc.raw != "" {
				usage.Credits = json.RawMessage(tc.raw)
			}
			require.NoError(t, svc.CacheRateLimitSnapshot(context.Background(), 42, usage))
			snapshot, ok := repo.updates[42][OpenAIQuotaCreditsSnapshotKey].(openAICreditsSnapshot)
			require.True(t, ok)
			require.Equal(t, int64(1700000000), snapshot.FetchedAt)
			require.Equal(t, tc.want, snapshot.Credits)
		})
	}
}

func creditsBalancePtr(v string) *string { return &v }
