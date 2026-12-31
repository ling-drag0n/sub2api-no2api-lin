//go:build integration

package repository

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/google/uuid"
)

func (s *UsageLogRepoSuite) TestGetAccountPerformanceRedisAndInspectionIsolation() {
	accounts := newAccountRepositoryWithSQL(s.client, s.tx, nil)
	settings := NewSettingRepository(s.client)
	redis := testRedis(s.T())
	cfg := &config.Config{Database: config.DatabaseConfig{DBName: "performance_test"}}
	instance := func() *service.AccountUsageService {
		usage := service.NewAccountUsageService(accounts, s.repo, nil, nil, nil, nil, nil, nil, service.NewUsageCache(), nil, nil)
		usage.ConfigurePerformanceDisplay(NewAccountPerformanceCache(redis, cfg), settings)
		return usage
	}
	inspection := service.NewAccountInspectionService(accounts, instance(), settings)
	defer inspection.Stop()
	policy := service.DefaultAccountInspectionSettings()
	minimum := 80.0
	policy.Performance.WindowMinutes, policy.Performance.MinSamples = 25, 2
	policy.Performance.Enabled, policy.Performance.CachePercent.Min = true, &minimum
	_, err := inspection.UpdateSettings(s.ctx, &policy)
	s.Require().NoError(err)
	user := mustCreateUser(s.T(), s.client, &service.User{Email: "perf-redis@example.com"})
	key := mustCreateApiKey(s.T(), s.client, &service.APIKey{UserID: user.ID, Key: "sk-perf-redis", Name: "cache"})
	acc := mustCreateAccount(s.T(), s.client, &service.Account{Name: "perf-redis", Type: domain.AccountTypeAPIKey, Platform: domain.PlatformOpenAI})
	now := time.Now().UTC().Truncate(time.Millisecond)
	add := func(hits int) {
		_, err := s.repo.Create(s.ctx, &service.UsageLog{
			UserID: user.ID, APIKeyID: key.ID, AccountID: acc.ID, RequestID: uuid.NewString(),
			Model: "perf-test", InputTokens: 100 - hits, CacheReadTokens: hits, OutputTokens: 10,
			CreatedAt: now.Add(-time.Second),
		})
		s.Require().NoError(err)
	}
	add(100)
	ids := []int64{acc.ID}
	first, err := instance().GetAccountListHourlyUsageStatsBatch(s.ctx, ids, now)
	s.Require().NoError(err)
	s.Require().Equal(25, first[acc.ID].Performance.WindowMinutes)
	s.Require().Equal(1.0, *first[acc.ID].Performance.AvgCacheHitRate)
	// 第二个实例应读到 Redis 的 100% 快照，巡检必须读到新样本后的 50%。
	add(0)
	next, err := instance().GetAccountListHourlyUsageStatsBatch(s.ctx, ids, now.Add(time.Second))
	s.Require().NoError(err)
	s.Require().Equal(first[acc.ID].Performance, next[acc.ID].Performance)
	state, err := inspection.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	for _, result := range state.Results {
		if result.AccountID == acc.ID {
			s.Require().NotNil(result.Performance)
			s.Require().Equal(0.5, *result.Performance.AvgCacheHitRate)
			s.Require().Contains(result.Reasons, "performance_cache_percent_below_min")
			s.Require().True(result.Schedulable)
			return
		}
	}
	s.FailNow("performance account missing from inspection")
}

func (s *UsageLogRepoSuite) TestGetAccountListHourlyUsageStatsBatch() {
	end := time.Now().UTC().Truncate(time.Second)
	start := end.Add(-time.Hour)
	acc := mustCreateAccount(s.T(), s.client, &service.Account{Name: "performance"})
	empty := mustCreateAccount(s.T(), s.client, &service.Account{Name: "empty"})
	ids := []int64{acc.ID, empty.ID, acc.ID}
	addUser := func(name string) func(service.UsageLog) {
		user := mustCreateUser(s.T(), s.client, &service.User{Email: name + "@example.com"})
		key := mustCreateApiKey(s.T(), s.client, &service.APIKey{UserID: user.ID, Key: "sk-" + name, Name: name})
		return func(log service.UsageLog) {
			log.UserID, log.APIKeyID, log.AccountID = user.ID, key.ID, acc.ID
			log.RequestID, log.Model = uuid.NewString(), "perf-test"
			if log.CreatedAt.IsZero() {
				log.CreatedAt = start
			}
			_, err := s.repo.Create(s.ctx, &log)
			s.Require().NoError(err)
		}
	}
	a, b := addUser("perf-a"), addUser("perf-b")
	ms, fast, slow, invalid := 1000, 100, 500, 1001
	a(service.UsageLog{InputTokens: 10, OutputTokens: 10, Stream: true, DurationMs: &ms, FirstTokenMs: &fast})
	a(service.UsageLog{CacheCreationTokens: 50, CacheReadTokens: 50, OutputTokens: 20, Stream: true, DurationMs: &ms, FirstTokenMs: &slow})
	b(service.UsageLog{CacheReadTokens: 1000, OutputTokens: 30, Stream: true, DurationMs: &ms, FirstTokenMs: &slow})
	b(service.UsageLog{OutputTokens: 1, DurationMs: &ms, FirstTokenMs: &fast})
	b(service.UsageLog{OutputTokens: 20, Stream: true, DurationMs: &ms, FirstTokenMs: &invalid})
	b(service.UsageLog{OutputTokens: 20, DurationMs: &ms, FirstTokenMs: &fast})
	b(service.UsageLog{InputTokens: 100, OutputTokens: 80, ImageCount: 1, DurationMs: &ms})
	b(service.UsageLog{InputTokens: 100, OutputTokens: 80, VideoCount: 1, DurationMs: &ms})
	b(service.UsageLog{InputTokens: 100, OutputTokens: 80, ImageOutputTokens: 1, DurationMs: &ms})
	b(service.UsageLog{InputTokens: 100, OutputTokens: 80, RequestType: domain.RequestTypeLive, DurationMs: &ms})
	b(service.UsageLog{InputTokens: 1000, OutputTokens: 90, DurationMs: &ms, CreatedAt: end})
	_, err := s.repo.sql.ExecContext(s.ctx, `
		INSERT INTO ops_error_logs (account_id, error_phase, error_type, status_code, is_count_tokens, created_at)
		VALUES ($1, 'upstream', 'http_error', 400, FALSE, $2),
		       ($1, 'upstream', 'http_error', 503, FALSE, $2),
		       ($1, 'upstream', 'http_error', 500, TRUE, $2)`, acc.ID, start)
	s.Require().NoError(err)

	result, err := s.repo.GetAccountListHourlyUsageStatsBatch(s.ctx, ids, start, end)
	s.Require().NoError(err)
	s.Require().Len(result, 2)
	original, err := s.repo.GetAccountHourlyUsageStatsBatch(s.ctx, ids, start, end)
	s.Require().NoError(err)
	evidence, err := s.repo.GetAccountPerformanceEvidenceBatch(s.ctx, ids, start, end)
	s.Require().NoError(err)
	s.Require().Len(evidence, 2)
	for id, stats := range result {
		s.Require().Nil(stats.Health)
		s.Require().NotNil(stats.Performance)
		s.Require().Equal(end, stats.Performance.CapturedAt)
		s.Require().Equal(60, stats.Performance.WindowMinutes)
		// 无恢复边界时，实时证据和页面均值、样本数一致，证据查询不做分位数排序。
		expected := *stats.Performance
		expected.P25TTFTMs, expected.P95CacheHitRate = nil, nil
		s.Require().Equal(&expected, evidence[id])
		actual := *stats
		actual.Performance, original[id].Health = nil, nil
		s.Require().Equal(original[id], &actual)
	}
	p := result[acc.ID].Performance
	s.Require().Equal(int64(5), p.TPSSamples)
	s.Require().InDelta(20, *p.AvgTPS, 1e-8)
	s.Require().Equal(int64(3), p.TTFTSamples)
	s.Require().InDelta(1100.0/3, *p.AvgTTFTMs, 1e-8)
	s.Require().InDelta(350, *p.P25TTFTMs, 1e-8) // 用户均值 300 和 500
	s.Require().Equal(int64(3), p.CacheSamples)
	s.Require().InDelta(0.5, *p.AvgCacheHitRate, 1e-8)
	s.Require().InDelta(0.9625, *p.P95CacheHitRate, 1e-8) // 用户均值 25% 和 100%
	s.Require().InDelta(1050.0/1510, *result[acc.ID].CacheHitRate, 1e-8)
	p = result[empty.ID].Performance
	s.Require().Zero(p.CacheSamples)
	s.Require().Nil(p.AvgCacheHitRate)
	s.Require().Nil(p.P95CacheHitRate)
	s.Require().Nil(p.AvgTPS)
	s.Require().Nil(p.AvgTTFTMs)
	s.Require().Nil(p.P25TTFTMs)
}
