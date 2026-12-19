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
		history := got.Extra[domain.AccountQualityHistoryExtraKey].([]any)
		s.Require().Len(history, i+1)
		s.Require().Equal(answer, history[i].(map[string]any)["actual_answer"])
	}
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
		changed, err := s.repo.SetQualityProbePaused(s.ctx, account.ID, paused)
		s.Require().NoError(err)
		s.Require().True(changed)
		changed, err = s.repo.SetQualityProbePaused(s.ctx, account.ID, paused)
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
		saved, err := repo.SaveQualityProbeResult(ctx, a, updates, &pause)
		s.Require().NoError(err)
		s.Require().True(saved)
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
			changed, err := s.repo.SetQualityProbePaused(s.ctx, account.ID, true)
			s.Require().NoError(err)
			s.Require().True(changed)
			s.Require().NoError(takeover(account.ID))
			for _, paused := range []bool{false, true} {
				changed, err = s.repo.SetQualityProbePaused(s.ctx, account.ID, paused)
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
	changed, err := s.repo.SetQualityProbePaused(s.ctx, stale.ID, true)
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
	changed, err = s.repo.SetQualityProbePaused(s.ctx, stale.ID, false)
	s.Require().NoError(err)
	s.Require().False(changed)
	final, err := s.repo.GetByID(s.ctx, stale.ID)
	s.Require().NoError(err)
	s.Require().False(final.Schedulable)
	s.Require().Equal("manual", final.SchedulingDisabledReason())
}
