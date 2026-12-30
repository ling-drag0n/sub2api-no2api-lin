package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type qualityQueueStub map[int64]time.Time

func (q qualityQueueStub) Schedule(_ context.Context, items []QualityProbeDue) error {
	for _, item := range items {
		q[item.AccountID] = item.DueAt
	}
	return nil
}

func (q qualityQueueStub) Due(_ context.Context, now time.Time, limit int) ([]QualityProbeDue, error) {
	var due []QualityProbeDue
	for id, at := range q {
		if !at.After(now) {
			due = append(due, QualityProbeDue{AccountID: id, DueAt: at})
		}
	}
	slices.SortFunc(due, func(a, b QualityProbeDue) int { return a.DueAt.Compare(b.DueAt) })
	return due[:min(limit, len(due))], nil
}

func (q qualityQueueStub) Ack(_ context.Context, items []QualityProbeDue) error {
	for _, item := range items {
		if q[item.AccountID].Equal(item.DueAt) {
			delete(q, item.AccountID)
		}
	}
	return nil
}

func queuedProbeFixture(t *testing.T) (*AccountQualityMonitoringService, *qualityPauseRepoStub, *qualityStageProbeStub, AccountQualitySettings, qualityQueueStub) {
	t.Helper()
	svc, repo, probe, settings := newProbeFixture()
	svc.settingRepo = &inspectionSettingRepoStub{values: map[string]string{}}
	q := qualityQueueStub{}
	svc.probeQueue = q
	settings.Enabled, settings.Model = true, "gpt-5.4"
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	return svc, repo, probe, settings, q
}

func TestNewQualityProbeUsesSavedPolicyWithoutReplacingFullRun(t *testing.T) {
	svc, repo, probe, settings, q := queuedProbeFixture(t)
	a := &repo.accounts[0]
	ScheduleNewAccountProbe(t.Context(), q, a)
	ScheduleNewAccountProbe(t.Context(), q, a)
	require.Len(t, q, 1)
	other := *a
	other.ID = 10
	repo.accounts = append(repo.accounts, other)
	settings.QuestionPreset, settings.Stage1Prompt, settings.Stage1Answer = "custom", "2 + 2?", "4"
	settings.Effort, settings.FailureThreshold = "high", 1
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	store, ok := svc.settingRepo.(*inspectionSettingRepoStub)
	require.True(t, ok)
	const previousRun = `{"run_id":"previous","status":"succeeded"}`
	store.values[accountQualityStateKey] = previousRun
	probe.responses = []string{"5"}
	require.NoError(t, svc.beginQualityRun())
	require.NoError(t, svc.runQueuedProbes())
	svc.endQualityRun()
	require.Len(t, q, 1)
	require.NoError(t, svc.runQueuedProbes())
	require.Equal(t, []string{settings.Stage1Prompt}, probe.prompts)
	require.Equal(t, []bool{true}, repo.actions)
	require.Equal(t, previousRun, store.values[accountQualityStateKey])
	require.Empty(t, q)
	require.Zero(t, svc.pendingQualityRuns())
}

func TestReauthorizedAccountGetsOneProbeEvenAfterRecentAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		probe.responses = []string{"21", "20", "20"}
		_, err := svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		time.Sleep(5 * time.Second)
		a.Credentials = map[string]any{"_token_version": time.Now().UnixMilli()}
		ScheduleNewAccountProbe(t.Context(), q, a)
		time.Sleep(3 * time.Second)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, probe.prompts, 2, "新授权不能沿用几秒前的旧答卷")
		require.Equal(t, "wrong", latestQualityEntry(a.Extra)["answer_outcome"])

		// 同一次授权的缓存同步重试以及紧邻的全量轮次都不重复累计。
		_, err = svc.executeRun(t.Context(), "scheduled", nil, settings)
		require.NoError(t, err)
		time.Sleep(2 * time.Minute)
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, probe.prompts, 2)
		require.Empty(t, q)
		require.Empty(t, repo.actions)
	})
}

func TestQualityProbeAnswerBeforeGrantCommitDoesNotConsumeNewGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, _, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		probe.responses = []string{"21", "20"}
		next := map[string]any{"access_token": "second-grant"}
		changed, err := a.StampOAuthGrant(next, time.Now())
		require.NoError(t, err)
		require.True(t, changed)

		// 新凭据已生成，但事务尚未提交；此时全量巡检仍拿到旧凭据。
		time.Sleep(time.Millisecond)
		_, err = svc.RunNow(t.Context(), "scheduled")
		require.NoError(t, err)
		require.Len(t, probe.prompts, 1)
		time.Sleep(time.Millisecond)
		a.Credentials = next
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, probe.prompts, 2, "不能用旧凭据的答卷抵扣新授权")
		require.Empty(t, q)
	})
}

func TestQueuedQualityProbeDropsIneligibleOrAlreadyObservedAccounts(t *testing.T) {
	for _, reason := range []string{"deleted", "outside scope", "expired", "invalid", "already checked"} {
		t.Run(reason, func(t *testing.T) {
			svc, repo, probe, settings, q := queuedProbeFixture(t)
			a := &repo.accounts[0]
			ScheduleNewAccountProbe(t.Context(), q, a)
			switch reason {
			case "deleted":
				repo.accounts = nil
			case "outside scope":
				settings.AccountScope, settings.AccountIDs = "accounts", []int64{10}
			case "expired":
				expired := time.Now().Add(-time.Second)
				a.ExpiresAt = &expired
			case "invalid":
				a.Status = domain.StatusError
			case "already checked":
				a.Extra[accountQualityLastCheckedExtraKey] = time.Now().UTC().Format(time.RFC3339Nano)
				a.Extra[domain.AccountQualityAnswerStreakExtraKey] = map[string]any{"policy_key": settings.streakKey(routingProbe(a))}
			}
			_, err := svc.UpdateSettings(t.Context(), &settings)
			require.NoError(t, err)
			require.NoError(t, svc.runQueuedProbes())
			require.Empty(t, q)
			require.Empty(t, probe.prompts)
		})
	}
}

func TestQualityProbeWorkerRetainsPendingAccountWhileDisabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		settings.Enabled = false
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		last, err := json.Marshal(map[string]any{"status": "succeeded", "last_run_at": time.Now()})
		require.NoError(t, err)
		store, ok := svc.settingRepo.(*inspectionSettingRepoStub)
		require.True(t, ok)
		store.values[accountQualityStateKey] = string(last)
		ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[0])
		require.NoError(t, svc.runQueuedProbes())
		svc.Start()
		defer svc.Stop()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.Len(t, q, 1)
		require.Empty(t, probe.prompts)
		settings.Enabled = true
		probe.responses = []string{"21"}
		_, err = svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		time.Sleep(40 * time.Second)
		synctest.Wait()
		require.Empty(t, q)
		require.Len(t, probe.prompts, 1)
		require.Equal(t, string(last), store.values[accountQualityStateKey])
	})
}

func TestQualityProbeDisableCancelsScheduledRoundButNotManual(t *testing.T) {
	for _, pending := range []bool{false, true} {
		svc, _, probe, settings, _ := queuedProbeFixture(t)
		if pending {
			require.NoError(t, svc.beginQualityRun())
			require.True(t, svc.enqueueQualityRun("scheduled"))
		}
		settings.Enabled = false
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		probe.responses = []string{"21"}
		if pending {
			svc.finishQualityRun()
			svc.runWG.Wait()
		} else {
			_, err = svc.RunNow(t.Context(), "scheduled")
			require.NoError(t, err)
		}
		require.Empty(t, probe.prompts)
		require.Zero(t, svc.pendingQualityRuns())
		require.False(t, svc.running.Load())
		store, ok := svc.settingRepo.(*inspectionSettingRepoStub)
		require.True(t, ok)
		require.NotContains(t, store.values, accountQualityStateKey)

		_, err = svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		require.Len(t, probe.prompts, 1)
	}
}

func TestQualityProbeRechecksOverlappingCooldownsBeforeSending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		now := time.Now().UTC()
		rate, temp, model := now.Add(10*time.Second), now.Add(20*time.Second), now.Add(30*time.Second)
		a.RateLimitResetAt, a.TempUnschedulableUntil = &rate, &temp
		a.Extra[domain.ModelRateLimitsKey] = map[string]any{
			settings.Model: map[string]any{"rate_limit_reset_at": model.Format(time.RFC3339)},
			"other":        map[string]any{"rate_limit_reset_at": now.Add(time.Hour).Format(time.RFC3339)},
		}
		state, err := svc.RunNow(t.Context(), "scheduled")
		require.NoError(t, err)
		require.Empty(t, state.Results)
		require.Equal(t, model, q[a.ID])
		require.Empty(t, a.Extra[accountQualityHistoryExtraKey])
		time.Sleep(30 * time.Second)
		overload := now.Add(45 * time.Second)
		a.OverloadUntil = &overload
		require.NoError(t, svc.runQueuedProbes())
		require.Equal(t, overload, q[a.ID])
		require.Empty(t, probe.prompts)
		time.Sleep(15 * time.Second)
		probe.responses = []string{"21"}
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, probe.prompts, 1)
		require.Empty(t, q)
		require.Len(t, repo.extra[a.ID][accountQualityHistoryExtraKey], 1)
	})
}

func TestNewQualityProbeRechecksEarlyRecoveryAndCoalescesNextTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		held := time.Now().Add(time.Hour)
		a.RateLimitResetAt = &held
		a.Schedulable = false
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, q, 1)
		require.Empty(t, probe.prompts)
		a.RateLimitResetAt = nil
		time.Sleep(time.Minute)
		probe.responses = []string{"21", "21"}
		require.NoError(t, svc.runQueuedProbes())
		require.Empty(t, q)
		require.Len(t, probe.prompts, 1)
		require.False(t, a.Schedulable)
		_, err := svc.executeRun(t.Context(), "scheduled", nil, settings)
		require.NoError(t, err)
		require.Len(t, probe.prompts, 1, "首测和紧接的自动巡检不能重复计数")
		_, err = svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		require.Len(t, probe.prompts, 2, "管理员明确要求重测时不合并")
	})
}

func TestQueuedQualityProbeRetainsRequestOnSaveFailure(t *testing.T) {
	svc, repo, probe, _, q := queuedProbeFixture(t)
	repo.err = errors.New("save failed")
	ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[0])
	probe.responses = []string{"21"}
	require.ErrorIs(t, svc.runQueuedProbes(), repo.err)
	require.Len(t, q, 1)
	require.False(t, svc.running.Load())
}

func TestQueuedQualityProbeUsesCurrentPolicyAfterFullRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		settings.ActionMode = qualityActionRecord
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[0])
		probe.responses = []string{"20", "20"}
		_, err = svc.RunNow(t.Context(), "scheduled")
		require.NoError(t, err)
		require.Empty(t, repo.actions)

		settings.ActionMode, settings.FailureThreshold = qualityActionPause, 1
		_, err = svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		require.NoError(t, svc.runQueuedProbes())
		require.Equal(t, []bool{true}, repo.actions)
		require.Len(t, probe.prompts, 2)
		require.Empty(t, q)
	})
}

func TestQueuedQualityProbeKeepsNewCooldownBeforeDeduplication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, _, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		probe.responses = []string{"21", "21"}
		_, err := svc.RunNow(t.Context(), "scheduled")
		require.NoError(t, err)
		time.Sleep(time.Second)
		ScheduleNewAccountProbe(t.Context(), q, a)
		reset := time.Now().Add(time.Minute)
		a.RateLimitResetAt = &reset
		require.NoError(t, svc.runQueuedProbes())
		require.Equal(t, reset.UTC(), q[a.ID])
		require.Len(t, probe.prompts, 1)
		time.Sleep(time.Minute)
		require.NoError(t, svc.runQueuedProbes())
		require.Empty(t, q)
		require.Len(t, probe.prompts, 2)
	})
}

func TestQueuedQualityProbeDefersSIWCOnlyWhileInScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, settings, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		a.Schedulable = false
		a.Credentials = map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC}
		a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountPauseSourceSIWCUsageLimit
		settings.ActionMode = qualityActionRecord
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		ScheduleNewAccountProbe(t.Context(), q, a)
		expired := *a
		past := time.Now().Add(-time.Hour)
		expired.ID, expired.ExpiresAt = 8, &past
		repo.accounts = append(repo.accounts, expired)
		a = &repo.accounts[0]
		q[expired.ID] = time.Now()
		require.NoError(t, svc.runQueuedProbes())
		require.NotContains(t, q, expired.ID)
		require.True(t, q[a.ID].After(time.Now()))
		require.Empty(t, probe.prompts)

		settings.ActionMode, settings.RecoveryThreshold = qualityActionPause, 1
		_, err = svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		time.Sleep(qualityRecheckInterval)
		probe.responses = []string{"21"}
		original := q[a.ID]
		require.NoError(t, svc.runQueuedProbes())
		require.True(t, a.Schedulable)
		require.Len(t, probe.prompts, 1)
		require.Empty(t, q)

		// 恢复已提交，Redis 未确认时重领同一排期。
		q[a.ID] = original
		time.Sleep(2 * qualityRecheckInterval)
		require.NoError(t, svc.runQueuedProbes())
		require.Empty(t, q)
		require.Len(t, probe.prompts, 1)
	})
}

func TestQueuedQualityProbePartialFailureOnlyRetriesFailedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, _, settings, q := queuedProbeFixture(t)
		settings.MaxConcurrent, settings.FailureThreshold = 2, 1
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		// 仓储桩拒绝停调写入。只有可调度的账号会在答错后触发该错误。
		svc.accountRepo = repo.qualityRepoStub
		probe := &inspectionRecoveryProbeStub{result: &domain.ScheduledTestResult{Status: "success", ResponseText: "20"}}
		svc.accountTestSvc = probe
		second := repo.accounts[0]
		second.ID, second.Schedulable, second.Extra = 8, false, map[string]any{}
		repo.accounts = append(repo.accounts, second)
		repo.extra[second.ID] = second.Extra
		for i := range repo.accounts {
			ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[i])
		}
		require.ErrorContains(t, svc.runQueuedProbes(), "unexpected scheduling change")
		require.ElementsMatch(t, []int64{7, 8}, probe.calls)
		time.Sleep(time.Minute)
		probe.result.ResponseText = "21"
		require.NoError(t, svc.runQueuedProbes())
		require.ElementsMatch(t, []int64{7, 8, 7}, probe.calls)
		require.Len(t, second.Extra[accountQualityHistoryExtraKey], 1)
		require.Empty(t, q)
	})
}

func TestQueuedQualityProbeCoalescesFreshFullRunAfterEarlyRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, _, q := queuedProbeFixture(t)
		a := &repo.accounts[0]
		held := time.Now().Add(time.Hour)
		a.RateLimitResetAt = &held
		ScheduleNewAccountProbe(t.Context(), q, a)
		require.NoError(t, svc.runQueuedProbes())
		time.Sleep(10 * time.Second)
		a.RateLimitResetAt = nil
		probe.responses = []string{"20", "20"}
		_, err := svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		time.Sleep(50 * time.Second)
		require.NoError(t, svc.runQueuedProbes())
		require.Empty(t, q)
		require.Len(t, probe.prompts, 1, "人工已完成补测，不能重复累计答错")
		require.Empty(t, repo.actions)
	})
}

func TestQueuedQualityProbeLimitsOneBatchWithoutDroppingRemainder(t *testing.T) {
	svc, repo, probe, settings, q := queuedProbeFixture(t)
	settings.MaxConcurrent = 1
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	svc.accountRepo = repo.qualityRepoStub
	probe.responses = []string{"21", "21", "21"}
	for id := int64(8); id <= 9; id++ {
		a := repo.accounts[0]
		a.ID, a.Extra = id, map[string]any{}
		repo.extra[id] = a.Extra
		repo.accounts = append(repo.accounts, a)
	}
	for i := range repo.accounts {
		ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[i])
	}
	for i := range repo.accounts {
		require.NoError(t, svc.runQueuedProbes())
		require.Len(t, q, 2-i)
		require.Len(t, probe.prompts, i+1)
	}
	for _, extra := range repo.extra {
		require.Len(t, extra[accountQualityHistoryExtraKey], 1)
	}
}

func TestQualityProbeWorkerPicksUpNewAccountBetweenFullRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, repo, probe, _, q := queuedProbeFixture(t)
		last, err := json.Marshal(map[string]any{"status": "succeeded", "last_run_at": time.Now()})
		require.NoError(t, err)
		store, ok := svc.settingRepo.(*inspectionSettingRepoStub)
		require.True(t, ok)
		store.values[accountQualityStateKey] = string(last)
		probe.responses = []string{"21"}
		svc.Start()
		defer svc.Stop()
		synctest.Wait()
		ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[0])
		time.Sleep(2 * time.Second)
		require.Empty(t, probe.prompts)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, probe.prompts, 1)
		require.Empty(t, q)
		require.Equal(t, string(last), store.values[accountQualityStateKey])
		svc.Stop()
		time.Sleep(time.Second)
		ScheduleNewAccountProbe(t.Context(), q, &repo.accounts[0])
		time.Sleep(time.Minute)
		require.Len(t, q, 1)
		require.Len(t, probe.prompts, 1)
	})
}
