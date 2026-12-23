//go:build integration

package repository

import (
	"context"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

type fixtureQualityAnswer struct {
	text         string
	beforeAnswer func() error
	hookErr      error
}

func (f *fixtureQualityAnswer) RunQualityTestBackground(context.Context, int64, string, string, string) (*domain.ScheduledTestResult, error) {
	if hook := f.beforeAnswer; hook != nil {
		f.beforeAnswer = nil
		f.hookErr = hook()
		if f.hookErr != nil {
			return nil, f.hookErr
		}
	}
	return &domain.ScheduledTestResult{Status: "success", ResponseText: f.text}, nil
}

func (s *AccountRepoSuite) newQualityProbeForAccount(id int64, mode string, target *int64) (*appaccounts.AccountQualityMonitoringService, *fixtureQualityAnswer) {
	s.T().Helper()
	probe := &fixtureQualityAnswer{text: "3"}
	settings := appaccounts.DefaultAccountQualitySettings()
	settings.AccountScope, settings.AccountIDs = "accounts", []int64{id}
	settings.ActionMode, settings.DegradedGroupID = mode, target
	settings.QuestionPreset, settings.Stage1Prompt, settings.Stage1Answer = "custom", "2 + 2?", "4"
	settings.Stage2Enabled = false
	settings.FailureThreshold, settings.RecoveryThreshold = 2, 2
	groups := newGroupRepositoryWithSQL(s.client, s.repo.sql)
	svc := appaccounts.NewAccountQualityMonitoringService(s.repo, NewSettingRepository(s.client), probe, nil, nil, groups)
	_, err := svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	return svc, probe
}

func (s *AccountRepoSuite) TestQualityProbeRoundsPersistAcrossServiceRestarts() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "quality-rounds", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
	})
	store := NewSettingRepository(s.client)
	probe := &fixtureQualityAnswer{}
	settings := appaccounts.DefaultAccountQualitySettings()
	settings.ActionMode, settings.AccountScope, settings.AccountIDs = "auto_pause", "accounts", []int64{a.ID}
	settings.QuestionPreset, settings.Stage1Prompt, settings.Stage1Answer = "tibo", "True or False?", "True"
	settings.Stage2Enabled = false
	svc := appaccounts.NewAccountQualityMonitoringService(s.repo, store, probe, nil, nil, nil)
	_, err := svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	var pausedAt time.Time
	for i, answer := range []string{"False", "No", "true.", "是"} {
		probe.text = answer
		// 重新加载设置与账号，验证停调后仍进入复测队列，且不依赖进程内计数。
		svc = appaccounts.NewAccountQualityMonitoringService(s.repo, store, probe, nil, nil, nil)
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		s.Require().Equal(a.ID, state.Results[0].AccountID)
		s.Require().Equal([]string{"", "auto_paused", "", "auto_resumed"}[i], state.Results[0].QualityAction)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().Equal(i == 1 || i == 2, got.QualityAutoPaused())
		if i == 0 {
			s.Require().NotContains(got.Extra, domain.AccountQualityPausedAtExtraKey)
		} else {
			stamp, err := time.Parse(time.RFC3339Nano, got.Extra[domain.AccountQualityPausedAtExtraKey].(string))
			s.Require().NoError(err)
			if i == 1 {
				pausedAt = stamp
			}
			s.Require().Equal(pausedAt, stamp, "复测和恢复都应保留实际停调时间")
		}
		if i < 3 {
			s.Require().NotContains(got.Extra, domain.AccountQualityResumedAtExtraKey)
		} else {
			resumedAt, err := time.Parse(time.RFC3339Nano, got.Extra[domain.AccountQualityResumedAtExtraKey].(string))
			s.Require().NoError(err)
			s.Require().True(resumedAt.After(pausedAt))
		}
		history := got.Extra[domain.AccountQualityHistoryExtraKey].([]any)
		s.Require().Len(history, i+1)
		s.Require().Equal(answer, history[i].(map[string]any)["actual_answer"])
	}
}

func (s *AccountRepoSuite) TestLateFailureCircuitCannotClaimManualPause() {
	for _, action := range []string{"single", "bulk"} {
		s.Run(action, func() {
			a := s.newProbeOAuthAccount("late-circuit-" + action)
			// 请求发出时仍可调度，429/502 到达前管理员先关掉开关。
			s.Require().True(a.Schedulable)
			if action == "single" {
				s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
			} else {
				off := false
				_, err := s.repo.BulkUpdate(s.ctx, []int64{a.ID}, domain.AccountBulkUpdate{Schedulable: &off, ManualPause: true})
				s.Require().NoError(err)
			}
			reset := time.Now().UTC().Add(time.Minute)
			writeErr := s.repo.SetSchedulableWithReasonAndAutoEnable(s.ctx, a.ID, false, "late failure",
				domain.AccountAutoEnableSourceOpenAIOAuthFailure, &reset)
			got, err := s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			s.True(got.ManuallyPaused(), "迟到的熔断不能接管人工停调")
			s.NotContains(got.Extra, domain.AccountAutoEnableAtExtraKey)
			s.ErrorIs(writeErr, domain.ErrAccountPauseSuperseded)
			ids, err := s.repo.AutoEnableOpenAIOAuthAccountsAfterQuotaReset(s.ctx, reset.Add(time.Minute), 100)
			s.Require().NoError(err)
			s.NotContains(ids, a.ID)
			enabled, err := s.repo.AutoEnableOpenAIOAuthAccountIfMarked(s.ctx, a.ID)
			s.Require().NoError(err)
			s.False(enabled)
			got, err = s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			s.True(got.ManuallyPaused())
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeManualResumeUsesExplicitSource() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "manual-recovery", Platform: domain.PlatformOpenAI})
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	settings, err := svc.GetSettings(s.ctx)
	s.Require().NoError(err)
	settings.AutoResumeManual = true
	_, err = svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	probe.text = "4"
	disable := false
	bulkPause := func(manual bool) error {
		_, err := s.repo.BulkUpdate(s.ctx, []int64{a.ID}, domain.AccountBulkUpdate{Schedulable: &disable, ManualPause: manual})
		return err
	}
	for _, manual := range []bool{true, false} {
		if manual {
			s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
		} else {
			// 旧版停调没有来源。先复测两次，再直接批量停调，不需要短暂开启调度。
			s.Require().NoError(bulkPause(false))
			for range 2 {
				state, err := svc.RunNow(s.ctx, "manual")
				s.Require().NoError(err)
				s.Require().Len(state.Results, 1)
				s.Require().False(state.Results[0].Schedulable)
				s.Require().Empty(state.Results[0].QualityAction)
			}
			s.Require().NoError(bulkPause(true))
		}
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().True(got.ManuallyPaused())
		s.Require().False(got.QualityAutoPaused())
		for i := range 2 {
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().Len(state.Results, 1)
			s.Require().Equal(i == 1, state.Results[0].Schedulable)
			s.Require().Equal(i == 1, state.Results[0].QualityAction == "auto_resumed")
		}
		got, err = s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().True(got.Schedulable)
		s.Require().NotContains(got.Extra, domain.AccountAutoEnableSourceExtraKey)
		s.Require().NotContains(got.Extra, domain.AccountQualityPausedAtExtraKey)
		s.Require().Contains(got.Extra, domain.AccountQualityResumedAtExtraKey)
	}

	// 健康巡检和余额停调共用普通写入口，不得继承人工恢复权。
	for _, override := range []func() error{
		func() error { return bulkPause(false) },
		func() error { return s.repo.SetSchedulable(s.ctx, a.ID, false) },
		func() error {
			if err := s.repo.SetError(s.ctx, a.ID, "blocked"); err != nil {
				return err
			}
			return s.repo.ClearError(s.ctx, a.ID)
		},
	} {
		s.Require().NoError(bulkPause(true))
		s.Require().NoError(override())
		for range 2 {
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().Len(state.Results, 1)
			s.Require().False(state.Results[0].Schedulable)
			s.Require().Empty(state.Results[0].QualityAction)
		}
	}
}

func (s *AccountRepoSuite) TestQualityProbeBulkManualPauseUsesResultingStatus() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "manual-bulk-status", Platform: domain.PlatformOpenAI})
	disabled := false
	for _, status := range []string{domain.StatusError, domain.StatusActive} {
		_, err := s.repo.BulkUpdate(s.ctx, []int64{a.ID}, domain.AccountBulkUpdate{
			Status: &status, Schedulable: &disabled, ManualPause: true,
		})
		s.Require().NoError(err)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().False(got.Schedulable)
		s.Require().Equal(status == domain.StatusActive, got.ManuallyPaused(), "status=%s", status)
	}
}

func (s *AccountRepoSuite) TestQualityProbeManualRecoveryOptOutDuringRetest() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "manual-opt-out", Platform: domain.PlatformOpenAI})
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	settings, err := svc.GetSettings(s.ctx)
	s.Require().NoError(err)
	settings.AutoResumeManual, settings.RecoveryThreshold = true, 1
	_, err = svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
	probe.text = "4"
	probe.beforeAnswer = func() error {
		settings.AutoResumeManual = false
		_, err := svc.UpdateSettings(s.ctx, &settings)
		return err
	}
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Nil(probe.beforeAnswer)
	s.Require().NoError(probe.hookErr)
	s.Require().Len(state.Results, 1)
	s.Require().Equal("passed", state.Results[0].QualityAnswerOutcome)
	s.Require().Empty(state.Results[0].QualityAction)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(got.ManuallyPaused())
	s.Require().NotContains(got.Extra, domain.AccountQualityResumedAtExtraKey)
}

func (s *AccountRepoSuite) TestQualityProbeManualPauseDuringFirstRetestWins() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "manual-in-flight", Platform: domain.PlatformOpenAI})
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	settings, err := svc.GetSettings(s.ctx)
	s.Require().NoError(err)
	settings.AutoResumeManual, settings.RecoveryThreshold = true, 1
	_, err = svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	pause := func() error { return appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false) }
	s.Require().NoError(pause())
	probe.text, probe.beforeAnswer = "4", pause
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().NoError(probe.hookErr)
	s.Require().Len(state.Results, 1)
	s.Require().Empty(state.Results[0].QualityAction)
	s.Require().Zero(state.Results[0].QualityConsecutivePasses, "再次人工接管时本轮只记历史")
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(got.ManuallyPaused())
	s.Require().NotContains(got.Extra, domain.AccountQualityResumedAtExtraKey)
	s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 1)
}

func (s *AccountRepoSuite) TestQualityProbeManualPauseRecordsRecoveryWithoutEnabling() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "manual-pause", Platform: domain.PlatformOpenAI})
	s.Require().NoError(s.repo.SetSchedulableWithReason(s.ctx, a.ID, false, "maintenance"))
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	for i, answer := range []string{"3", "3", "4", "4"} {
		probe.text = answer
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		row := state.Results[0]
		s.Require().False(row.Schedulable)
		s.Require().Empty(row.QualityAction)
		s.Require().Equal([]string{"degraded", "degraded", "degraded", "healthy"}[i], row.QualityStatus)
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 4)
	s.Require().False(got.Schedulable)
	s.Require().False(got.QualityAutoPaused())
	s.Require().Equal("maintenance", got.SchedulingDisabledReason())
}

func (s *AccountRepoSuite) TestQualityProbeKeepsLastAvailableAccountInEachGroup() {
	first := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-shared", Platform: domain.PlatformOpenAI})
	second := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-last", Platform: domain.PlatformOpenAI})
	add := func(name string, groups ...int64) *domain.Account {
		a := mustCreateAccount(s.T(), s.client, &domain.Account{Name: name, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey})
		s.Require().NoError(s.repo.BindGroups(s.ctx, a.ID, groups))
		return a
	}
	a := add("shared", first.ID, second.ID)
	add("first-backup", first.ID)
	s.Require().NoError(s.client.Account.UpdateOneID(add("error", second.ID).ID).SetStatus(domain.StatusError).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(add("cooling", second.ID).ID).SetRateLimitResetAt(time.Now().Add(time.Hour)).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(add("other-platform", second.ID).ID).SetPlatform(domain.PlatformGemini).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(add("deleted", second.ID).ID).SetDeletedAt(time.Now()).Exec(s.ctx))
	s.Require().NoError(s.client.Account.UpdateOneID(add("expired", second.ID).ID).SetExpiresAt(time.Now().Add(-time.Hour)).SetAutoPauseOnExpired(true).Exec(s.ctx))
	// 第一批候选的配额均耗尽，下一批才有可恢复的替补。
	for range 16 {
		exhausted := add("exhausted", second.ID)
		s.Require().NoError(s.client.Account.UpdateOneID(exhausted.ID).SetExtra(map[string]any{"quota_limit": 1, "quota_used": 1}).Exec(s.ctx))
	}
	backup := add("second-backup", second.ID)
	s.Require().NoError(s.repo.SetSchedulable(s.ctx, backup.ID, false))

	svc, _ := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	for i, action := range []string{"", "kept_last_account", "auto_paused"} {
		if i == 2 {
			s.Require().NoError(s.repo.SetSchedulable(s.ctx, backup.ID, true))
		}
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		row := state.Results[0]
		s.Require().Equal(action, row.QualityAction)
		s.Require().Equal(i+1, row.QualityConsecutiveFailures)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], i+1)
		s.Require().Equal(i != 2, got.Schedulable)
		s.Require().Equal(got.Schedulable, row.Schedulable)
		s.Require().Equal(i == 2, got.QualityAutoPaused())
		var events int
		s.Require().NoError(scanSingleRow(s.ctx, s.repo.sql,
			"SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2",
			[]any{a.ID, domain.SchedulerOutboxEventAccountChanged}, &events))
		s.Require().Equal([]int{0, 0, 1}[i], events)
	}
}

func (s *AccountRepoSuite) TestQualityProbeConcurrentPausesKeepOneAccount() {
	// 两条独立连接都要读到初始绑定，不能使用套件中尚未提交的测试数据。
	client := testEntClient(s.T())
	group := mustCreateGroup(s.T(), client, &domain.Group{Name: "quality-concurrent", Platform: domain.PlatformOpenAI})
	first := mustCreateAccount(s.T(), client, &domain.Account{Name: "first", Platform: group.Platform})
	second := mustCreateAccount(s.T(), client, &domain.Account{Name: "second", Platform: group.Platform})
	s.T().Cleanup(func() {
		ctx := context.Background()
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE account_id IN ($1, $2)", first.ID, second.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM account_groups WHERE group_id = $1", group.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id IN ($1, $2)", first.ID, second.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM groups WHERE id = $1", group.ID)
	})
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	s.Require().NoError(repo.AddToGroup(ctx, first.ID, group.ID, 1))
	s.Require().NoError(repo.AddToGroup(ctx, second.ID, group.ID, 2))

	// 第一笔停调已写入但还没提交，第二笔必须等到提交后再判断分组余量。
	tx := testEntTx(s.T())
	var pid int
	s.Require().NoError(scanSingleRow(ctx, tx, "SELECT pg_backend_pid()", nil, &pid))
	pause := true
	updates := map[string]any{"account_quality_status": "degraded"}
	saved, err := repo.SaveQualityProbeResult(dbent.NewTxContext(ctx, tx), &appaccounts.QualityProbeTarget{Account: *first}, updates, &pause)
	s.Require().NoError(err)
	s.Require().Equal(appaccounts.QualityProbeSaved, saved)
	done := make(chan struct{})
	var secondResult appaccounts.QualityProbeSaveResult
	var secondErr error
	go func() {
		defer close(done)
		secondResult, secondErr = repo.SaveQualityProbeResult(ctx, &appaccounts.QualityProbeTarget{Account: *second}, updates, &pause)
	}()
	blocked := waitForBlockingPID(ctx, integrationDB, pid)
	s.Require().NoError(tx.Commit())
	<-done
	s.Require().NoError(blocked)
	s.Require().NoError(secondErr)
	s.Require().Equal(appaccounts.QualityProbeKeptLastAccount, secondResult)
	remaining, err := repo.ListSchedulableByGroupID(ctx, group.ID)
	s.Require().NoError(err)
	s.Require().Len(remaining, 1)
	s.Require().Equal(second.ID, remaining[0].ID)
	s.Require().Equal("degraded", remaining[0].Extra["account_quality_status"])
}

func (s *AccountRepoSuite) TestQualityProbePauseAndResume() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "quality-api-key", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		Extra: map[string]any{"other": "untouched"},
	})
	now := time.Now().UTC().Truncate(time.Second)
	until := now.Add(time.Hour)
	s.Require().NoError(s.client.Account.UpdateOneID(account.ID).
		SetRateLimitedAt(now).SetRateLimitResetAt(until).SetOverloadUntil(until).
		SetTempUnschedulableUntil(until).Exec(s.ctx))
	cache := &schedulerCacheRecorder{}
	s.repo.schedulerCache = cache

	for _, paused := range []bool{true, false} {
		changed, err := s.repo.setQualityProbePaused(s.ctx, account, paused)
		s.Require().NoError(err)
		s.Require().True(changed)
		changed, err = s.repo.setQualityProbePaused(s.ctx, account, paused)
		s.Require().NoError(err)
		s.Require().False(changed)
		got, err := s.repo.GetByID(s.ctx, account.ID)
		s.Require().NoError(err)
		s.Require().Equal(!paused, got.Schedulable)
		s.Require().Equal(paused, got.QualityAutoPaused())
		s.Require().Equal(paused, got.SchedulingDisabledReason() != "")
		s.Require().Equal("untouched", got.Extra["other"])
		s.Require().True(got.RateLimitedAt.Equal(now))
		s.Require().True(got.RateLimitResetAt.Equal(until))
		s.Require().True(got.OverloadUntil.Equal(until))
		s.Require().True(got.TempUnschedulableUntil.Equal(until))
		s.Require().False(got.IsSchedulable(), "恢复持久开关后，独立冷却仍应生效")
		s.Require().Equal(!paused, cache.accounts[account.ID].Schedulable)
	}
	s.Require().Len(cache.setAccounts, 2)
	var count int
	s.Require().NoError(scanSingleRow(s.ctx, s.repo.sql,
		"SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1 AND account_id = $2",
		[]any{domain.SchedulerOutboxEventAccountChanged, account.ID}, &count))
	s.Require().Equal(2, count)
}

func (s *AccountRepoSuite) TestQualityProbeSnapshotFollowsOuterTransaction() {
	cache := &schedulerCacheRecorder{}
	repo := newAccountRepositoryWithSQL(testEntClient(s.T()), integrationDB, cache)
	for _, commit := range []bool{false, true} {
		tx := testEntTx(s.T())
		ctx := dbent.NewTxContext(s.ctx, tx)
		a := mustCreateAccount(s.T(), tx.Client(), &domain.Account{
			Name: "quality-transaction", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		})
		pause := true
		updates := map[string]any{"account_quality_status": "degraded"}
		saved, err := repo.SaveQualityProbeResult(ctx, &appaccounts.QualityProbeTarget{Account: *a}, updates, &pause)
		s.Require().NoError(err)
		s.Require().Equal(appaccounts.QualityProbeSaved, saved)
		s.Require().Empty(cache.setAccounts, "提交前不能发布停调快照")
		if !commit {
			s.Require().NoError(tx.Rollback())
			s.Require().Empty(cache.setAccounts, "回滚后不能发布停调快照")
			continue
		}
		s.Require().NoError(tx.Commit())
		s.T().Cleanup(func() {
			_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE account_id = $1", a.ID)
			_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", a.ID)
		})
		s.Require().Len(cache.setAccounts, 1)
		s.Require().True(cache.accounts[a.ID].QualityAutoPaused())
		s.Require().Equal("degraded", cache.accounts[a.ID].Extra["account_quality_status"])
	}
}

func (s *AccountRepoSuite) TestQualityProbeManualResumeStartsFreshStreak() {
	for _, bulk := range []bool{false, true} {
		a := mustCreateAccount(s.T(), s.client, &domain.Account{
			Name: "quality-manual-resume", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		})
		settings := appaccounts.DefaultAccountQualitySettings()
		settings.ActionMode, settings.AccountScope, settings.AccountIDs = "auto_pause", "accounts", []int64{a.ID}
		settings.Stage2Enabled = false
		svc := appaccounts.NewAccountQualityMonitoringService(s.repo, NewSettingRepository(s.client), &fixtureQualityAnswer{text: "20"}, nil, nil, nil)
		_, err := svc.UpdateSettings(s.ctx, &settings)
		s.Require().NoError(err)
		for i := 0; i < settings.FailureThreshold; i++ {
			_, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
		}
		paused, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().True(paused.QualityAutoPaused())
		if bulk {
			enable := true
			_, err = s.repo.BulkUpdate(s.ctx, []int64{a.ID}, domain.AccountBulkUpdate{Schedulable: &enable})
		} else {
			err = s.repo.SetSchedulableWithReason(s.ctx, a.ID, true, "")
		}
		s.Require().NoError(err)
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		s.Require().Equal(1, state.Results[0].QualityConsecutiveFailures, "bulk=%t", bulk)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().True(got.Schedulable)
		s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], settings.FailureThreshold+1)
	}
}

func (s *AccountRepoSuite) TestQualityProbeManualResumeDuringRetestStartsFreshStreak() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "quality-in-flight-resume", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
	})
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	for _, action := range []string{"", "auto_paused"} {
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		s.Require().Equal(action, state.Results[0].QualityAction)
	}
	paused, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(paused.QualityAutoPaused())

	// 复测已读取停调快照，管理员在错答返回前恢复了调度。
	probe.text = "5"
	probe.beforeAnswer = func() error { return s.repo.SetSchedulableWithReason(s.ctx, a.ID, true, "") }
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Nil(probe.beforeAnswer)
	s.Require().NoError(probe.hookErr)
	s.Require().Len(state.Results, 1)
	s.Require().Equal("wrong", state.Results[0].QualityAnswerOutcome)
	s.Require().Zero(state.Results[0].QualityConsecutiveFailures, "人工恢复时计数重置，不能带回上轮失败次数")
	resumed, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(resumed.Schedulable)
	s.Require().False(resumed.QualityAutoPaused())

	probe.text = "6"
	state, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	s.Require().Equal(1, state.Results[0].QualityConsecutiveFailures)
	s.Require().Empty(state.Results[0].QualityAction)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(got.Schedulable)
	s.Require().False(got.QualityAutoPaused())
	history := got.Extra[domain.AccountQualityHistoryExtraKey].([]any)
	s.Require().Len(history, 4)
	retest := history[2].(map[string]any)
	s.Require().Equal("2 + 2?", retest["question"])
	s.Require().Equal("4", retest["expected_answer"])
	s.Require().Equal("5", retest["actual_answer"])
	s.Require().Equal("6", history[3].(map[string]any)["actual_answer"])
}

func (s *AccountRepoSuite) TestQualityProbeSuppressedPauseKeepsSavedStreak() {
	// 恢复时间由其他策略持有，允许记录判定但不能接管调度。
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "other-recovery", Platform: domain.PlatformOpenAI,
		Extra: map[string]any{domain.AccountAutoEnableAtExtraKey: time.Now().Add(time.Hour).Unix()},
	})
	svc, _ := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	for i := 1; i <= 2; i++ {
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		s.Require().Equal(i, state.Results[0].QualityConsecutiveFailures)
		s.Require().Empty(state.Results[0].QualityAction)
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(got.Schedulable)
	s.Require().EqualValues(2, got.Extra["account_quality_consecutive_failures"])
}

func (s *AccountRepoSuite) TestQualityProbeGroupRoundTripRestoresOriginalBindings() {
	first := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-first", Platform: domain.PlatformOpenAI})
	second := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-second", Platform: domain.PlatformOpenAI})
	target := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-degraded", Platform: domain.PlatformOpenAI})
	for name, original := range map[string][]int64{
		"multiple":          {second.ID, first.ID},
		"custom-priorities": {first.ID, second.ID},
		"ungrouped":         nil,
	} {
		s.Run(name, func() {
			a := mustCreateAccount(s.T(), s.client, &domain.Account{
				Name: "quality-groups-" + name, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
			})
			if name == "custom-priorities" {
				s.Require().NoError(s.repo.AddToGroup(s.ctx, a.ID, first.ID, 7))
				s.Require().NoError(s.repo.AddToGroup(s.ctx, a.ID, second.ID, 35))
			} else if len(original) > 0 {
				s.Require().NoError(s.repo.BindGroups(s.ctx, a.ID, original))
			}
			svc, probe := s.newQualityProbeForAccount(a.ID, "switch_group", &target.ID)
			for i, action := range []string{"", "switched_group", "", "restored_group"} {
				if i == 2 {
					probe.text = "4"
				}
				state, err := svc.RunNow(s.ctx, "manual")
				s.Require().NoError(err)
				s.Require().Len(state.Results, 1)
				s.Require().Equal(a.ID, state.Results[0].AccountID)
				s.Require().Equal(action, state.Results[0].QualityAction, "round=%d", i+1)
				got, err := s.repo.GetByID(s.ctx, a.ID)
				s.Require().NoError(err)
				s.Require().True(got.Schedulable)
				if i == 1 || i == 2 {
					s.Require().Equal([]int64{target.ID}, got.GroupIDs)
					s.Require().EqualValues(target.ID, got.Extra[domain.AccountQualityRoutingGroupExtraKey])
					// 空数组也要落库，才能区分原先未分组和没有迁移记录。
					saved := make([]any, 0, len(original))
					for _, groupID := range original {
						saved = append(saved, float64(groupID))
					}
					s.Require().Equal(saved, got.Extra[domain.AccountQualityOriginalGroupsExtraKey])
				} else {
					s.Require().Equal(original, got.GroupIDs)
					if name == "custom-priorities" {
						s.Require().Equal(7, got.AccountGroups[0].Priority)
						s.Require().Equal(35, got.AccountGroups[1].Priority)
					}
					s.Require().NotContains(got.Extra, domain.AccountQualityOriginalGroupsExtraKey)
					s.Require().NotContains(got.Extra, domain.AccountQualityRoutingGroupExtraKey)
					s.Require().NotContains(got.Extra, "account_quality_original_group_priorities")
				}
			}
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeInFlightReorderPreservesManualPriorities() {
	first := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "priority-first", Platform: domain.PlatformOpenAI})
	second := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "priority-second", Platform: domain.PlatformOpenAI})
	target := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "priority-target", Platform: domain.PlatformOpenAI})
	for _, reorder := range []bool{true, false} {
		a := mustCreateAccount(s.T(), s.client, &domain.Account{
			Name: "quality-priorities", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		})
		s.Require().NoError(s.repo.BindGroups(s.ctx, a.ID, []int64{first.ID, second.ID}))
		svc, probe := s.newQualityProbeForAccount(a.ID, "switch_group", &target.ID)
		_, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		probe.beforeAnswer = func() error {
			if reorder {
				return s.repo.BindGroups(s.ctx, a.ID, []int64{second.ID, first.ID})
			}
			_, err := s.repo.sql.ExecContext(s.ctx, "UPDATE account_groups SET priority = 35 WHERE account_id = $1 AND group_id = $2", a.ID, second.ID)
			return err
		}
		state, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
		s.Require().NoError(probe.hookErr)
		s.Require().Len(state.Results, 1)
		s.Require().Equal("manual_group_change_preserved", state.Results[0].QualityAction)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		if reorder {
			s.Require().Equal([]int64{second.ID, first.ID}, got.GroupIDs)
		} else {
			s.Require().Equal([]int64{first.ID, second.ID}, got.GroupIDs)
			s.Require().Equal(35, got.AccountGroups[1].Priority)
		}
		s.Require().NotContains(got.Extra, domain.AccountQualityRoutingGroupExtraKey)
	}
}

func (s *AccountRepoSuite) TestQualityProbeInFlightGroupChangePreservesManualBindings() {
	source := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-source", Platform: domain.PlatformOpenAI})
	target := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-target", Platform: domain.PlatformOpenAI})
	manual := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-manual", Platform: domain.PlatformOpenAI})
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "quality-in-flight-group", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
	})
	s.Require().NoError(s.repo.BindGroups(s.ctx, a.ID, []int64{source.ID}))
	svc, probe := s.newQualityProbeForAccount(a.ID, "switch_group", &target.ID)
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	s.Require().Equal(1, state.Results[0].QualityConsecutiveFailures)
	probe.beforeAnswer = func() error { return s.repo.BindGroups(s.ctx, a.ID, []int64{manual.ID}) }
	state, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Nil(probe.beforeAnswer)
	s.Require().NoError(probe.hookErr)
	s.Require().Len(state.Results, 1)
	s.Require().Equal(2, state.Results[0].QualityConsecutiveFailures)
	s.Require().Contains([]string{"", "manual_group_change_preserved"}, state.Results[0].QualityAction)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Equal([]int64{manual.ID}, got.GroupIDs)
	s.Require().NotContains(got.Extra, domain.AccountQualityOriginalGroupsExtraKey)
	s.Require().NotContains(got.Extra, domain.AccountQualityRoutingGroupExtraKey)
}

func (s *AccountRepoSuite) TestQualityProbePauseHonorsOtherOwners() {
	disable := false
	for name, takeover := range map[string]func(int64) error{
		"manual":  func(id int64) error { return s.repo.SetSchedulableWithReason(s.ctx, id, false, "") },
		"balance": func(id int64) error { return s.repo.SetSchedulable(s.ctx, id, false) },
		"bulk": func(id int64) error {
			_, err := s.repo.BulkUpdate(s.ctx, []int64{id}, domain.AccountBulkUpdate{Schedulable: &disable})
			return err
		},
		"quota": func(id int64) error {
			// 探针仍持有停调时熔断不得抢占。重新开启后新熔断才可接管。
			err := s.repo.SetSchedulableWithReasonAndAutoEnable(s.ctx, id, false,
				"late failure", domain.AccountAutoEnableSourceOpenAIOAuthFailure, nil)
			s.Require().ErrorIs(err, domain.ErrAccountPauseSuperseded)
			if err := appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, id, true); err != nil {
				return err
			}
			return s.repo.SetSchedulableWithReasonAndAutoEnable(s.ctx, id, false,
				"quota", domain.AccountAutoEnableSourceOpenAIOAuthFailure, nil)
		},
		"error-then-clear": func(id int64) error {
			if err := s.repo.SetError(s.ctx, id, "unavailable"); err != nil {
				return err
			}
			return s.repo.ClearError(s.ctx, id)
		},
		"expired": func(id int64) error {
			return s.client.Account.UpdateOneID(id).SetExpiresAt(time.Now().Add(-time.Hour)).Exec(s.ctx)
		},
		"inactive": func(id int64) error {
			return s.client.Account.UpdateOneID(id).SetStatus(domain.StatusDisabled).Exec(s.ctx)
		},
	} {
		s.Run(name, func() {
			account := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "quality-" + name, Platform: domain.PlatformOpenAI})
			changed, err := s.repo.setQualityProbePaused(s.ctx, account, true)
			s.Require().NoError(err)
			s.Require().True(changed)
			s.Require().NoError(takeover(account.ID))
			for _, paused := range []bool{false, true} {
				changed, err = s.repo.setQualityProbePaused(s.ctx, account, paused)
				s.Require().NoError(err)
				s.Require().False(changed)
			}
			got, err := s.repo.GetByID(s.ctx, account.ID)
			s.Require().NoError(err)
			s.Require().False(got.Schedulable)
			if name == "quota" {
				s.Require().Equal(domain.AccountAutoEnableSourceOpenAIOAuthFailure, got.Extra[domain.AccountAutoEnableSourceExtraKey])
			} else if name != "expired" && name != "inactive" {
				s.Require().Empty(got.SchedulingDisabledReason())
				s.Require().False(got.QualityAutoPaused())
			}
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeStaleEditPreservesOwnershipAndResults() {
	stale := mustCreateAccount(s.T(), s.client, &domain.Account{Name: "quality-edit", Platform: domain.PlatformOpenAI})
	changed, err := s.repo.setQualityProbePaused(s.ctx, stale, true)
	s.Require().NoError(err)
	s.Require().True(changed)
	s.Require().NoError(s.repo.UpdateExtra(s.ctx, stale.ID, map[string]any{
		domain.AccountQualityHistoryExtraKey:      []any{map[string]any{"answer_outcome": "wrong"}},
		domain.AccountQualityAnswerStreakExtraKey: map[string]any{"failures": 2},
	}))
	stale.Name = "after-pause"
	s.Require().NoError(s.repo.Update(s.ctx, stale))
	paused, err := s.repo.GetByID(s.ctx, stale.ID)
	s.Require().NoError(err)
	s.Require().True(paused.QualityAutoPaused())
	s.Require().Len(paused.Extra[domain.AccountQualityHistoryExtraKey], 1)
	s.Require().Contains(paused.Extra, domain.AccountQualityAnswerStreakExtraKey)

	s.Require().NoError(s.repo.SetSchedulableWithReason(s.ctx, stale.ID, false, "manual"))
	paused.Name = "after-manual-override"
	s.Require().NoError(s.repo.Update(s.ctx, paused))
	changed, err = s.repo.setQualityProbePaused(s.ctx, stale, false)
	s.Require().NoError(err)
	s.Require().False(changed)
	final, err := s.repo.GetByID(s.ctx, stale.ID)
	s.Require().NoError(err)
	s.Require().False(final.Schedulable)
	s.Require().Equal("manual", final.SchedulingDisabledReason())
}
