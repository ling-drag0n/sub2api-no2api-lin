//go:build integration

package repository

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestQualityProbeQueuePostCommitAndReschedule(t *testing.T) {
	ctx := t.Context()
	rdb := testRedis(t)
	api, worker := NewQualityProbeQueue(rdb), NewQualityProbeQueue(rdb)
	tx := testEntTx(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	items := []appaccounts.QualityProbeDue{{AccountID: 7, DueAt: now}, {AccountID: 9, DueAt: now}}
	require.NoError(t, api.Schedule(dbent.NewTxContext(ctx, tx), items))
	before, err := worker.Due(ctx, now, 10)
	require.NoError(t, err)
	require.Empty(t, before)
	require.NoError(t, tx.Commit())
	require.EqualValues(t, 2, rdb.ZCard(ctx, qualityProbeDueKey).Val(), "队列和原客户端应使用相同的 Redis 命名空间")
	due, err := worker.Due(ctx, now, 10)
	require.NoError(t, err)
	require.ElementsMatch(t, items, due)

	// 只差一微秒的新排期仍是不同任务，Redis Lua 的数字转换不能误删。
	next := []appaccounts.QualityProbeDue{{AccountID: 7, DueAt: now.Add(time.Microsecond)}}
	require.NoError(t, api.Schedule(ctx, next))
	require.NoError(t, worker.Ack(ctx, due))
	got, err := worker.Due(ctx, next[0].DueAt, 10)
	require.NoError(t, err)
	require.Equal(t, next, got)
	require.NoError(t, worker.Ack(ctx, got))
}

// 使用真实 Worker、Redis 和 PostgreSQL；只替换 HTTP 上游。首测不应启动新一轮全量。
func (s *AccountRepoSuite) TestQualityProbeWorkerUsesCurrentModelAndPolicy() {
	a := s.newProbeOAuthAccount("queue-worker")
	rdb := testRedis(s.T())
	q := NewQualityProbeQueue(rdb)
	settings := NewSettingRepository(s.client)
	const answer = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	upstream := &testutil.QueuedHTTPUpstreamStub{Responses: []*http.Response{{
		StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(answer)),
	}}}
	test := appaccounts.NewAccountTestService(s.repo, nil, nil, nil, nil, upstream, &config.Config{}, nil)
	svc := appaccounts.ProvideAccountQualityMonitoringService(s.repo, q, settings, NewLeaderLockCache(rdb), nil, nil, test, nil, nil, nil)
	defer svc.Stop()
	appaccounts.ScheduleNewAccountProbe(s.ctx, q, a)
	policy := appaccounts.DefaultAccountQualitySettings()
	policy.Enabled, policy.Stage2Enabled = true, false
	policy.AccountScope, policy.AccountIDs = "accounts", []int64{a.ID}
	policy.Model, policy.Effort = "gpt-5.4", "high"
	policy.QuestionPreset, policy.Stage1Prompt, policy.Stage1Answer = "custom", "2 + 2?", "4"
	_, err := svc.UpdateSettings(s.ctx, &policy)
	s.Require().NoError(err)
	report := fmt.Sprintf(`{"run_id":"previous","status":"succeeded","last_run_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
	s.Require().NoError(settings.Set(s.ctx, domain.SettingKeyAccountQualityState, report))
	s.Require().EqualValues(1, rdb.ZCard(s.ctx, qualityProbeDueKey).Val())
	svc.Start()
	s.Require().Eventually(func() bool {
		count, err := rdb.ZCard(s.ctx, qualityProbeDueKey).Result()
		return err == nil && count == 0
	}, 12*time.Second, 100*time.Millisecond)
	svc.Stop()
	s.Require().Len(upstream.RequestBodies, 1)
	body := string(upstream.RequestBodies[0])
	for _, want := range []string{"gpt-5.4", "high", "2 + 2?"} {
		s.Contains(body, want)
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	history := got.Extra[domain.AccountQualityHistoryExtraKey].([]any)
	s.Require().Len(history, 1)
	s.Equal("passed", history[0].(map[string]any)["answer_outcome"])
	after, err := settings.GetValue(s.ctx, domain.SettingKeyAccountQualityState)
	s.Require().NoError(err)
	s.Equal(report, after)
}
