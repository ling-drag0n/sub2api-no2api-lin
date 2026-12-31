package accounts

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

type accountListPerformanceRepoStub struct {
	accountHourlyUsageBatchRepoStub
	queries [][]int64
	start   time.Time
	err     error
}

func (r *accountListPerformanceRepoStub) GetAccountListHourlyUsageStatsBatch(_ context.Context, ids []int64, start, end time.Time) (map[int64]*usagestats.AccountHourlyUsageStats, error) {
	r.queries = append(r.queries, append([]int64(nil), ids...))
	r.start = start
	if r.err != nil {
		return nil, r.err
	}
	rows := make(map[int64]*usagestats.AccountHourlyUsageStats, len(ids))
	for _, id := range ids {
		rows[id] = &usagestats.AccountHourlyUsageStats{
			Performance: &usagestats.AccountPerformanceStats{CapturedAt: end, WindowMinutes: int(end.Sub(start) / time.Minute)},
		}
	}
	return rows, nil
}

func TestGetAccountListHourlyUsageStatsBatchCacheIsDisplayOnly(t *testing.T) {
	repo := &accountListPerformanceRepoStub{}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	query := func(offset time.Duration, ids ...int64) map[int64]*usagestats.AccountHourlyUsageStats {
		rows, err := svc.GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now.Add(offset))
		require.NoError(t, err)
		require.Len(t, rows, len(ids))
		return rows
	}
	query(0, 1, 2)
	require.Equal(t, now.Add(-time.Hour), repo.start)
	cached := query(time.Minute-time.Nanosecond, 2, 1)
	require.Equal(t, now, cached[2].Performance.CapturedAt)
	require.Len(t, repo.queries, 1)

	// 即使窗口完全相同，巡检也必须独立回源。
	live, err := svc.GetAccountHourlyUsageStatsBatch(t.Context(), []int64{1}, now.Add(-time.Hour), now)
	require.NoError(t, err)
	require.Nil(t, live[1].Performance)
	require.Equal(t, int64(1), repo.batchCalls.Load())

	query(time.Minute-time.Nanosecond, 2, 3, 4)
	mixed := query(time.Minute, 1, 3, 2)
	require.Equal(t, now.Add(time.Minute), mixed[1].Performance.CapturedAt)
	require.Equal(t, now.Add(time.Minute-time.Nanosecond), mixed[3].Performance.CapturedAt)
	svc.cache.DeleteAccount(1)
	query(time.Minute+time.Second, 1, 2)
	require.Equal(t, [][]int64{{1, 2}, {3, 4}, {1, 2}, {1}}, repo.queries)
}

func TestGetAccountListHourlyUsageStatsBatchMarksStaleRowsOnTimeout(t *testing.T) {
	repo := &accountListPerformanceRepoStub{}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	now := time.Now().UTC()
	_, err := svc.GetAccountListHourlyUsageStatsBatch(t.Context(), []int64{1}, now.Add(-time.Minute))
	require.NoError(t, err)
	_, err = svc.GetAccountListHourlyUsageStatsBatch(t.Context(), []int64{2}, now.Add(-time.Second))
	require.NoError(t, err)

	repo.err = context.DeadlineExceeded
	rows, err := svc.GetAccountListHourlyUsageStatsBatch(t.Context(), []int64{1, 2, 3}, now)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, rows, 2)
	require.True(t, rows[1].Performance.Stale)
	require.False(t, rows[2].Performance.Stale)
	require.NotContains(t, rows, int64(3))
	require.Contains(t, rows, int64(2))
	require.Equal(t, []int64{1, 3}, repo.queries[2])
	require.Zero(t, repo.batchCalls.Load())
	expired, err := svc.GetAccountListHourlyUsageStatsBatch(t.Context(), []int64{1}, now.Add(2*time.Minute))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, expired)
}

func TestAccountListUsageWithObservationsCountsOnlyRetainedAnswers(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	entry := func(age time.Duration, answer string) map[string]any {
		return map[string]any{"checked_at": now.Add(-age).Format(time.RFC3339Nano), "answer_outcome": answer}
	}
	history := []map[string]any{
		entry(0, "wrong"), entry(time.Nanosecond, "passed"), entry(30*time.Minute, "wrong"),
		entry(60*time.Minute, "passed"), entry(180*time.Minute, "wrong"),
		entry(180*time.Minute+time.Nanosecond, "wrong"), entry(-time.Nanosecond, "wrong"),
		entry(time.Second, "uncertain"), entry(time.Second, "error"),
		{"checked_at": now.Format(time.RFC3339Nano), "outcome": "wrong"},
		{"checked_at": "invalid", "answer_outcome": "wrong"},
	}
	decoded := []any{nil, 42}
	for _, item := range history {
		decoded = append(decoded, item)
	}
	captured := now.Add(-10 * time.Second)
	stats := &usagestats.AccountHourlyUsageStats{Performance: &usagestats.AccountPerformanceStats{CapturedAt: captured, WindowMinutes: 60}}
	for _, raw := range []any{history, decoded} {
		account := &domain.Account{ID: 42, Extra: map[string]any{domain.AccountQualityHistoryExtraKey: raw}}
		row := AccountListUsageWithObservations(stats, account, now)
		require.NotSame(t, stats, row)
		require.NotSame(t, stats.Performance, row.Performance)
		require.Equal(t, captured, row.Performance.CapturedAt)
		require.Equal(t, usagestats.AccountPerformanceQuality{Wrong: 1, Total: 2}, row.Performance.Quality30m)
		require.Equal(t, usagestats.AccountPerformanceQuality{Wrong: 1, Total: 3}, row.Performance.Quality60m)
		require.Equal(t, row.Performance.QualityWindow, row.Performance.Quality60m, "both 60-minute windows use [start, now)")
		require.Equal(t, usagestats.AccountPerformanceQuality{Wrong: 2, Total: 4}, row.Performance.Quality180m)
		require.Equal(t, usagestats.AccountPerformanceStats{CapturedAt: captured, WindowMinutes: 60}, *stats.Performance)
	}
}
