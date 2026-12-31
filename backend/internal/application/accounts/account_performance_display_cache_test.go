package accounts

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type performanceDisplayCacheStub struct {
	windows map[int]listUsageRows
	err     error
}

func (c *performanceDisplayCacheStub) LoadAccountPerformance(_ context.Context, ids []int64, minutes int) (listUsageRows, error) {
	if c.err != nil {
		return nil, c.err
	}
	rows := make(listUsageRows)
	for _, id := range ids {
		if row := c.windows[minutes][id]; row != nil {
			// 故意共用指针，验证标旧和填充实时观测不会污染共享缓存。
			rows[id] = row
		}
	}
	return rows, nil
}

func (c *performanceDisplayCacheStub) StoreAccountPerformance(_ context.Context, rows listUsageRows, minutes int) error {
	if c.err != nil {
		return c.err
	}
	if c.windows[minutes] == nil {
		c.windows[minutes] = make(listUsageRows)
	}
	for id, row := range rows {
		c.windows[minutes][id] = row
	}
	return nil
}

func TestAccountPerformanceDisplayCacheSharedFreshnessAndWindow(t *testing.T) {
	shared := &performanceDisplayCacheStub{windows: make(map[int]listUsageRows)}
	settings := &inspectionSettingRepoStub{values: map[string]string{}}
	instance := func(repo *accountListPerformanceRepoStub) *AccountUsageService {
		svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
		svc.ConfigurePerformanceDisplay(shared, settings)
		return svc
	}
	now := time.Now().UTC()
	ids := []int64{11}
	_, err := instance(&accountListPerformanceRepoStub{}).GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now)
	require.NoError(t, err)
	original := shared.windows[60][11]
	require.NotNil(t, original)

	repo := &accountListPerformanceRepoStub{err: context.DeadlineExceeded}
	second := instance(repo)
	fresh, err := second.GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now.Add(time.Minute-time.Nanosecond))
	require.NoError(t, err)
	require.Equal(t, now, fresh[11].Performance.CapturedAt)
	require.False(t, fresh[11].Performance.Stale)
	require.Empty(t, repo.queries)

	for _, age := range []time.Duration{time.Minute, 3*time.Minute - time.Nanosecond} {
		rows, err := instance(repo).GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now.Add(age))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotNil(t, rows[11])
		require.True(t, rows[11].Performance.Stale)
		require.Equal(t, now, rows[11].Performance.CapturedAt)
		require.False(t, original.Performance.Stale)
	}
	expired, err := instance(repo).GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now.Add(3*time.Minute))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, expired)
	require.Len(t, repo.queries, 3)

	// 第二个实例仍有一份本地新鲜快照；更改窗口后本地和共享快照都必须失效。
	require.NoError(t, settings.Set(t.Context(), domain.SettingKeyAccountInspectionSettings, `{"performance":{"window_minutes":15}}`))
	repo.err = nil
	changed, err := second.GetAccountListHourlyUsageStatsBatch(t.Context(), ids, now.Add(time.Second))
	require.NoError(t, err)
	require.Equal(t, 15, changed[11].Performance.WindowMinutes)
	require.Equal(t, now.Add(time.Second-15*time.Minute), repo.start)
	require.Len(t, repo.queries, 4)
	require.NotNil(t, shared.windows[15][11])
	require.Equal(t, 60, original.Performance.WindowMinutes)
}

func TestAccountPerformanceDisplayCacheRedisFailureFallsBackToDatabase(t *testing.T) {
	repo := &accountListPerformanceRepoStub{}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	svc.ConfigurePerformanceDisplay(&performanceDisplayCacheStub{err: context.DeadlineExceeded}, nil)
	now := time.Now().UTC()
	for _, at := range []time.Time{now, now.Add(time.Second)} {
		rows, err := svc.GetAccountListHourlyUsageStatsBatch(t.Context(), []int64{1, 2}, at)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		require.Equal(t, now, rows[2].Performance.CapturedAt)
	}
	require.Equal(t, [][]int64{{1, 2}}, repo.queries)
}

type performanceDisplayBlockingRepo struct {
	accountHourlyUsageBatchRepoStub
	calls   atomic.Int32
	release chan struct{}
}

func (r *performanceDisplayBlockingRepo) GetAccountListHourlyUsageStatsBatch(_ context.Context, ids []int64, start, end time.Time) (listUsageRows, error) {
	r.calls.Add(1)
	<-r.release
	return (&accountListPerformanceRepoStub{}).GetAccountListHourlyUsageStatsBatch(context.Background(), ids, start, end)
}

func TestAccountPerformanceDisplayCacheCoalescesConcurrentPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &performanceDisplayBlockingRepo{release: make(chan struct{})}
		svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
		now := time.Now().UTC()
		const readers = 8
		type response struct {
			rows listUsageRows
			err  error
		}
		results := make(chan response, readers)
		for range readers {
			go func() {
				rows, err := svc.GetAccountListHourlyUsageStatsBatch(context.Background(), []int64{1, 2}, now)
				results <- response{rows, err}
			}()
		}
		// 等全部读者进入等待，再放行数据库；不依赖 sleep 或调度时序。
		synctest.Wait()
		close(repo.release)
		for range readers {
			got := <-results
			require.NoError(t, got.err)
			require.Len(t, got.rows, 2)
		}
		require.Equal(t, int32(1), repo.calls.Load())
	})
}
