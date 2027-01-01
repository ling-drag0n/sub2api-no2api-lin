//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
	"github.com/stretchr/testify/require"
)

func TestUsageLog_CacheAnalysisDrillDown(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)
	user := mustCreateUser(t, client, &domain.User{Email: "cache-analysis@test.com"})
	key := mustCreateApiKey(t, client, &domain.APIKey{UserID: user.ID, Key: "sk-cache-analysis", Name: "cache"})
	native := mustCreateAccount(t, client, &domain.Account{Name: "native", Platform: "openai"})
	siwc := mustCreateAccount(t, client, &domain.Account{
		Name: "siwc", Platform: "openai", Credentials: map[string]any{"auth_mode": " SIWC "},
	})
	other := mustCreateAccount(t, client, &domain.Account{Name: "other", Platform: "openai", Type: "apikey"})

	loc, err := time.LoadLocation("Asia/Kathmandu")
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 1, 0, 0, 0, loc)
	end := start.Add(2 * time.Hour)
	chat, responses := "/v1/chat/completions", "/v1/responses"
	insert := func(a *domain.Account, endpoint string, minute, input, creation, read int, observation *domain.CacheObservation) {
		t.Helper()
		_, err := repo.Create(ctx, &domain.UsageLog{
			UserID: user.ID, APIKeyID: key.ID, AccountID: a.ID, Model: "any",
			InboundEndpoint: &endpoint, RequestType: domain.RequestTypeStream,
			InputTokens: input, CacheCreationTokens: creation, CacheReadTokens: read,
			CacheObservation: observation, CreatedAt: start.Add(time.Duration(minute) * time.Minute),
		})
		require.NoError(t, err)
	}
	insert(native, chat, 0, 8191, 0, 0, nil)
	insert(native, chat, 1, 1, 1, 8190, nil)
	insert(siwc, responses, 2, 767, 0, 32000, nil)
	insert(siwc, responses, 3, 767, 1, 32000, nil)
	// A later credential change must not override the original mode.
	insert(siwc, responses, 60, 1000, 0, 99000, &domain.CacheObservation{Route: "native_responses", State: "hit"})
	insert(native, chat, 4, 8, 0, 0, &domain.CacheObservation{Route: "native_chat", State: "absent"})
	insert(other, chat, 5, 8, 0, 0, nil)
	insert(native, "/v1/messages", 6, 8, 0, 0, nil)
	insert(native, chat, 7, 0, 0, 0, nil)
	insert(native, chat, 120, 123, 0, 0, nil)

	f := UsageLogFilters{UserID: user.ID, StartTime: &start, EndTime: &end}
	rows, err := repo.GetCacheAnalysis(ctx, f, "hour", loc)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Equal(t, start, rows[0].Time)
	require.Equal(t, "native_chat", rows[0].Route)
	require.Equal(t, int64(2), rows[0].Requests)
	require.Equal(t, int64(2), rows[0].HistoricalRequests)
	require.Equal(t, int64(1), rows[0].MissingRequests)
	require.Equal(t, int64(16383), rows[0].TotalInput)
	require.Equal(t, int64(8190), rows[0].CacheRead)
	require.Equal(t, "siwc_responses", rows[1].Route)
	require.Equal(t, int64(1), rows[1].LongRequests)
	require.Equal(t, "native_responses", rows[2].Route)
	require.Equal(t, start.Add(time.Hour), rows[2].Time)

	for _, tc := range []struct {
		route, band string
		n           int64
	}{
		{"all", "", 5},
		{"native_chat", "lt8k", 1},
		{"native_chat", "8k_32k", 1},
		{"siwc_responses", "32k_100k", 1},
		{"native_responses", "gte100k", 1},
		{"siwc_responses", "gte100k", 0},
	} {
		f.CacheRoute, f.CacheInput = tc.route, tc.band
		stats, err := repo.GetStatsWithFilters(ctx, f)
		require.NoError(t, err)
		require.Equal(t, tc.n, stats.TotalRequests)
		logs, page, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, f)
		require.NoError(t, err)
		require.Len(t, logs, int(tc.n))
		require.Equal(t, tc.n, page.Total)
		buckets, err := repo.GetCacheAnalysis(ctx, f, "day", loc)
		require.NoError(t, err)
		var count, input int64
		for _, bucket := range buckets {
			count += bucket.Requests
			input += bucket.TotalInput
		}
		require.Equal(t, tc.n, count)
		require.Equal(t, stats.TotalInputTokens+stats.TotalCacheCreationTokens+stats.TotalCacheReadTokens, input)
	}

	// 仅缺读量的时段仍参与覆盖率，不得把它的输入当作未命中，也不应产生空明细入口。
	insert(siwc, chat, 11, 40000, 0, 0, &domain.CacheObservation{Route: "siwc_chat", State: "absent"})
	insert(siwc, chat, 12, 0, 0, 0, &domain.CacheObservation{Route: "siwc_chat", State: "absent"})
	insert(siwc, chat, 61, 40000, 0, 0, &domain.CacheObservation{Route: "siwc_chat", State: "zero"})
	insert(siwc, chat, 62, 4000, 0, 36000, &domain.CacheObservation{Route: "siwc_chat", State: "hit"})
	insert(siwc, chat, 63, 5000, 0, 0, &domain.CacheObservation{Route: "siwc_chat", State: "absent"})
	f.CacheRoute, f.CacheInput = "siwc_chat", "32k_100k"
	rows, err = repo.GetCacheAnalysis(ctx, f, "hour", loc)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, int64(1), rows[0].MissingRequests)
	require.Zero(t, rows[0].Requests)
	require.Zero(t, rows[0].TotalInput)
	require.Zero(t, rows[0].CacheRead)
	require.Zero(t, rows[0].LongRequests)
	require.Equal(t, int64(2), rows[1].Requests)
	require.Equal(t, int64(2), rows[1].LongRequests)
	require.Zero(t, rows[1].HistoricalRequests)
	require.Zero(t, rows[1].MissingRequests)
	require.Equal(t, int64(80000), rows[1].TotalInput)
	require.Equal(t, int64(36000), rows[1].CacheRead)
	stats, err := repo.GetStatsWithFilters(ctx, f)
	require.NoError(t, err)
	require.Equal(t, rows[1].Requests, stats.TotalRequests)
	logs, _, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, f)
	require.NoError(t, err)
	require.Len(t, logs, 2)
}
