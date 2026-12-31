//go:build integration

package repository

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/google/uuid"
)

func (s *UsageLogRepoSuite) TestGetAccountPerformanceEvidenceBatchWindowAndRecovery() {
	end := time.Now().UTC().Truncate(time.Millisecond)
	start, resumed := end.Add(-25*time.Minute), end.Add(-10*time.Minute)
	user := mustCreateUser(s.T(), s.client, &service.User{Email: "perf-evidence@example.com"})
	key := mustCreateApiKey(s.T(), s.client, &service.APIKey{UserID: user.ID, Key: "sk-perf-evidence", Name: "evidence"})
	account := func(name string, boundary any) int64 {
		return mustCreateAccount(s.T(), s.client, &service.Account{
			Name:  name,
			Extra: map[string]any{domain.AccountInspectionResumedAtExtraKey: boundary},
		}).ID
	}
	active := account("resumed", resumed.UnixMilli())
	untrusted := account("string-boundary", "123456789012345")
	deleted := account("deleted", nil)
	add := func(id int64, at time.Time, model string, value int) {
		duration := 1000
		_, err := s.repo.Create(s.ctx, &service.UsageLog{
			RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID, AccountID: id,
			Model: model, CreatedAt: at, Stream: true, FirstTokenMs: &value, DurationMs: &duration,
			InputTokens: 100 - value, CacheReadTokens: value, OutputTokens: value,
		})
		s.Require().NoError(err)
	}
	add(active, resumed.Add(-time.Millisecond), "model-a", 90)
	add(active, resumed, "model-a", 10)
	add(active, end.Add(-time.Millisecond), "model-b", 30)
	add(active, end, "model-a", 90)
	add(untrusted, start.Add(-time.Millisecond), "model-a", 90)
	add(untrusted, start, "model-a", 40)
	add(deleted, resumed, "model-b", 60)
	s.Require().NoError(s.client.Account.UpdateOneID(deleted).SetDeletedAt(end).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(active).SetPlatform(domain.PlatformOpenAI).SetStatus(domain.StatusActive).SetSchedulable(true).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(untrusted).SetPlatform(domain.PlatformOpenAI).SetSchedulable(false).Exec(s.ctx))
	candidates, err := s.repo.ListOpenAIPerformanceCandidates(s.ctx, active-1, 1)
	s.Require().NoError(err)
	s.Require().Len(candidates, 1)
	s.Require().Equal(active, candidates[0].ID)
	s.Require().Empty(candidates[0].Credentials)
	s.Require().Equal(float64(resumed.UnixMilli()), candidates[0].Extra[domain.AccountInspectionResumedAtExtraKey])
	next, err := s.repo.ListOpenAIPerformanceCandidates(s.ctx, active, 5)
	s.Require().NoError(err)
	for _, item := range next {
		s.Require().NotContains([]int64{active, untrusted, deleted}, item.ID)
	}

	ids := []int64{active, untrusted, deleted, active, -1}
	rows, err := s.repo.GetAccountPerformanceEvidenceBatch(s.ctx, ids, start, end)
	s.Require().NoError(err)
	s.Require().Len(rows, 2)
	s.Require().NotContains(rows, deleted)
	p := rows[active]
	s.Require().NotNil(p)
	s.Require().Equal(end, p.CapturedAt)
	s.Require().Equal(25, p.WindowMinutes)
	s.Require().Equal(int64(2), p.TPSSamples)
	s.Require().Equal(int64(2), p.TTFTSamples)
	s.Require().Equal(int64(2), p.CacheSamples)
	s.Require().InDelta(20, *p.AvgTPS, 1e-8)
	s.Require().InDelta(20, *p.AvgTTFTMs, 1e-8)
	s.Require().InDelta(0.2, *p.AvgCacheHitRate, 1e-8)
	s.Require().Equal(int64(1), rows[untrusted].TPSSamples)
	s.Require().InDelta(40, *rows[untrusted].AvgTPS, 1e-8)

	// 同一窗口重新读取也要看到新写入的记录，不得沿用上一次聚合结果。
	add(active, resumed.Add(time.Second), "model-b", 50)
	fresh, err := s.repo.GetAccountPerformanceEvidenceBatch(s.ctx, ids, start, end)
	s.Require().NoError(err)
	s.Require().Equal(int64(3), fresh[active].TPSSamples)
	s.Require().InDelta(30, *fresh[active].AvgTPS, 1e-8)
}
