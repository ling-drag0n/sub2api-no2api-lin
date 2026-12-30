package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestQualityQuestionPresetsAndCompatibility(t *testing.T) {
	ctx := context.Background()
	store := &inspectionSettingRepoStub{values: map[string]string{
		domain.SettingKeyAccountQualitySettings: `{"stage1_enabled":true,"stage1_prompt":"old","stage1_answer":"ok","degraded_group_id":9}`,
	}}
	svc := NewAccountQualityMonitoringService(nil, store, nil, nil, nil, nil)
	overview, err := svc.GetOverview(ctx, AccountInspectionListFilter{Page: 1, PageSize: 25})
	require.NoError(t, err)
	require.Equal(t, "switch_group", overview.Settings.ActionMode)
	require.Equal(t, "oauth", overview.Settings.AccountScope)
	require.Equal(t, "custom", overview.Settings.QuestionPreset)
	require.Equal(t, "old", overview.Settings.Stage1Prompt)
	require.Equal(t, "ok", overview.Settings.Stage1Answer)
	require.Len(t, overview.QuestionPresets, 2)
	require.Equal(t, "21", overview.QuestionPresets[0].Answer)
	require.Contains(t, overview.QuestionPresets[1].Prompt, "Tibo")
	require.Equal(t, "True", overview.QuestionPresets[1].Answer)

	s := DefaultAccountQualitySettings()
	s.AccountScope, s.AccountIDs = "accounts", []int64{33, 7, 33}
	s.ActionMode, s.QuestionPreset = "auto_pause", "tibo"
	s.Stage1Prompt, s.Stage1Answer = "edited prompt", "False"
	saved, err := svc.UpdateSettings(ctx, &s)
	require.NoError(t, err)
	require.Equal(t, []int64{7, 33}, saved.AccountIDs)
	loaded, err := svc.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
	require.Equal(t, "edited prompt", loaded.Stage1Prompt)
	require.Equal(t, "False", loaded.Stage1Answer)
}

func TestQualityProbeSettingsFailClosed(t *testing.T) {
	for name, edit := range map[string]func(*AccountQualitySettings){
		"unknown scope":   func(s *AccountQualitySettings) { s.AccountScope = "everything" },
		"empty group":     func(s *AccountQualitySettings) { s.AccountScope = "group" },
		"empty selection": func(s *AccountQualitySettings) { s.AccountScope = "accounts" },
		"invalid id":      func(s *AccountQualitySettings) { s.AccountScope, s.AccountIDs = "accounts", []int64{1, -1} },
		"unknown mode":    func(s *AccountQualitySettings) { s.ActionMode = "disable" },
		"missing target":  func(s *AccountQualitySettings) { s.ActionMode = "switch_group" },
		"no text":         func(s *AccountQualitySettings) { s.ActionMode, s.Stage1Enabled = "auto_pause", false },
		"unknown preset":  func(s *AccountQualitySettings) { s.QuestionPreset = "new" },
		"no answer":       func(s *AccountQualitySettings) { s.QuestionPreset, s.Stage1Answer = "custom", " " },
		"no question":     func(s *AccountQualitySettings) { s.QuestionPreset, s.Stage1Prompt = "custom", "" },
	} {
		t.Run(name, func(t *testing.T) {
			s := DefaultAccountQualitySettings()
			edit(&s)
			svc := NewAccountQualityMonitoringService(nil, &inspectionSettingRepoStub{values: map[string]string{}}, nil, nil, nil, nil)
			_, err := svc.UpdateSettings(context.Background(), &s)
			require.Error(t, err)
		})
	}
}

func TestQualityProbeBooleanAndExactAnswers(t *testing.T) {
	for _, tc := range []struct{ preset, expected, answer, want string }{
		{"tibo", "True", "**True.**", "passed"},
		{"tibo", "True", "Answer: `TRUE`", "passed"},
		{"tibo", "True", "是。", "passed"},
		{"tibo", "True", "No", "wrong"},
		{"tibo", "False", "false", "passed"},
		{"tibo", "False", "Yes!", "wrong"},
		{"tibo", "True", "true or false", "uncertain"},
		{"tibo", "True", "I am unsure", "uncertain"},
		{"tibo", "edited", "Edited", "wrong"},
		{"custom", "True", "true", "wrong"},
		{"custom", "Hello", " Hello\n", "passed"},
		{"candy", "21", "21.", "wrong"},
		{"candy", "21", "  ", "uncertain"},
	} {
		s := AccountQualitySettings{QuestionPreset: tc.preset, Stage1Answer: tc.expected}
		require.Equal(t, tc.want, s.gradeQualityAnswer(tc.answer), "%q", tc.answer)
	}
}

func TestQualityProbeHistoryShowsEditedPresetText(t *testing.T) {
	s := DefaultAccountQualitySettings()
	entry := map[string]any{}
	s.recordAnswer(entry, "passed", "21")
	require.NotContains(t, entry, "question")
	s.Stage1Prompt, s.Stage1Answer = qualityTiboPrompt, "True"
	s.recordAnswer(entry, "passed", "True")
	require.Equal(t, qualityTiboPrompt, entry["question"])
}

func TestQualityProbeSIWCUsagePauseRequiresAutoPause(t *testing.T) {
	s := DefaultAccountQualitySettings()
	a := domain.Account{
		ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountPauseSourceSIWCUsageLimit},
	}
	require.False(t, s.probeEligible(&a))
	s.ActionMode = qualityActionGroup
	require.False(t, s.probeEligible(&a))
	s.ActionMode = qualityActionPause
	require.True(t, s.probeEligible(&a))
	s.ActionMode = qualityActionRecord
	a.Schedulable = true
	require.True(t, s.probeEligible(&a))
	a.Schedulable = false
	a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceManual
	require.True(t, s.probeEligible(&a))
}

func TestQualityProbeSIWCUsageRecovery(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	a := &repo.accounts[0]
	a.Schedulable = false
	a.Credentials = map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC}
	a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountPauseSourceSIWCUsageLimit
	settings.RecoveryThreshold, settings.Stage2Enabled = 2, true
	// 共享额度复测只发文字题。答错或没有有效答卷都要重新累计。
	probe.responses = []string{"21", "20", "21", "", "21", "21", "21"}
	for i, passes := range []int{1, 0, 1, 0, 1, 1, 2} {
		switch i {
		case 5:
			// 换授权后重新计数。
			a.Credentials["_oauth_granted_at"] = int64(100)
		case 6:
			// 日常刷新不改变授权归属。
			a.Credentials["_token_version"] = int64(101)
		}
		state, err := svc.executeRun(t.Context(), "scheduled", nil, settings)
		require.NoError(t, err)
		require.Len(t, state.Results, 1)
		row := state.Results[0]
		require.Equal(t, "skipped", row.QualityStage2Status)
		require.Equal(t, passes, row.QualityConsecutivePasses, "round %d", i+1)
		require.Equal(t, passes == settings.RecoveryThreshold, a.Schedulable)
		require.Equal(t, a.Schedulable, row.QualityAction == "auto_resumed")
	}
	require.Equal(t, []bool{false}, repo.actions)
}

func TestQualityProbeWaitsForCooldownButNotManualPause(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	settings := DefaultAccountQualitySettings()
	settings.Model = "gpt-5.4"
	account := domain.Account{ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: false}
	require.Len(t, settings.probeQueue([]domain.Account{account}, now), 1)
	for _, field := range []**time.Time{&account.RateLimitResetAt, &account.OverloadUntil, &account.TempUnschedulableUntil} {
		*field = &future
		require.Empty(t, settings.probeQueue([]domain.Account{account}, now))
		require.Len(t, settings.probeQueue([]domain.Account{account}, future), 1)
		*field = nil
	}
	account.Extra = map[string]any{domain.ModelRateLimitsKey: map[string]any{
		settings.Model: map[string]any{"rate_limit_reset_at": future.Format(time.RFC3339)},
	}}
	require.Empty(t, settings.probeQueue([]domain.Account{account}, now))
	require.Len(t, settings.probeQueue([]domain.Account{account}, future), 1, "模型限流到期即重新入队")
	settings.Model = "gpt-5.3-codex"
	require.Len(t, settings.probeQueue([]domain.Account{account}, now), 1, "只跳过被限流的模型")
}

func TestQualityProbeGroupSwitchCannotUseFailedDrawing(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	target := int64(20)
	settings.ActionMode, settings.Stage2Enabled = qualityActionGroup, true
	settings.DegradedGroupID, settings.FailureThreshold = &target, 1
	svc.groupRepo = qualityGroupRepoStub{group: &domain.Group{ID: target, Platform: domain.PlatformOpenAI, Status: domain.StatusActive}}
	probe.results = []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "20"},
		{Status: "failed", ErrorMessage: "API returned 429"},
	}
	state, err := svc.executeRun(t.Context(), "manual", nil, settings)
	require.NoError(t, err)
	row := state.Results[0]
	require.Equal(t, "wrong", row.QualityAnswerOutcome, "保留实际答题结果")
	require.Equal(t, "error", row.QualityStatus, "综合判定缺少绘图结果")
	require.Zero(t, row.QualityConsecutiveFailures)
	require.Empty(t, repo.groups)
}

func TestQualityProbeScopesAndPauseOwnership(t *testing.T) {
	group := int64(8)
	a := domain.Account{ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive, Schedulable: true, GroupIDs: []int64{8}}
	s := DefaultAccountQualitySettings()
	require.False(t, s.probeEligible(&a))
	s.AccountScope = "all"
	require.True(t, s.probeEligible(&a))
	s.AccountScope, s.AccountIDs = "accounts", []int64{5}
	require.False(t, s.probeEligible(&a))
	s.AccountIDs = []int64{7}
	require.True(t, s.probeEligible(&a))
	s.AccountScope, s.SourceGroupID = "group", &group
	require.True(t, s.probeEligible(&a))
	group = 9
	require.False(t, s.probeEligible(&a))
	group = 8
	a.Schedulable = false
	a.Extra = map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceQualityProbe}
	require.True(t, s.probeEligible(&a))
	s.ActionMode = "auto_pause"
	require.True(t, s.probeEligible(&a))
	a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceOpenAIOAuthFailure
	require.True(t, s.probeEligible(&a))
	delete(a.Extra, domain.AccountAutoEnableSourceExtraKey)
	require.True(t, s.probeEligible(&a))
	a.Status = domain.StatusError
	require.False(t, s.probeEligible(&a))
	a.Status = domain.StatusActive
	past := time.Now().Add(-time.Hour)
	a.ExpiresAt = &past
	require.False(t, s.probeEligible(&a))
}

type qualityPauseRepoStub struct {
	*qualityRepoStub
	actions []bool
	err     error
}

func (r *qualityPauseRepoStub) SaveQualityProbeResult(ctx context.Context, target *QualityProbeTarget, updates map[string]any, pause *bool) (QualityProbeSaveResult, error) {
	observed := &target.Account
	if r.err != nil {
		return QualityProbeSkipped, r.err
	}
	a := &r.accounts[0]
	if a.ID != observed.ID || a.Schedulable != observed.Schedulable || a.Extra[domain.AccountAutoEnableSourceExtraKey] != observed.Extra[domain.AccountAutoEnableSourceExtraKey] {
		return QualityProbeSkipped, nil
	}
	if err := r.UpdateExtra(ctx, a.ID, updates); err != nil {
		return QualityProbeSkipped, err
	}
	if pause == nil {
		return QualityProbeSaved, nil
	}
	r.actions = append(r.actions, *pause)
	a.Schedulable = !*pause
	if *pause {
		a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceQualityProbe
	} else {
		delete(a.Extra, domain.AccountAutoEnableSourceExtraKey)
	}
	return QualityProbeSaved, nil
}

func newProbeFixture() (*AccountQualityMonitoringService, *qualityPauseRepoStub, *qualityStageProbeStub, AccountQualitySettings) {
	a := domain.Account{ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Extra: map[string]any{}}
	repo := &qualityPauseRepoStub{qualityRepoStub: &qualityRepoStub{
		accounts: []domain.Account{a}, extra: map[int64]map[string]any{7: a.Extra}, groups: map[int64][]int64{},
	}}
	probe := &qualityStageProbeStub{}
	svc := NewAccountQualityMonitoringService(repo, nil, probe, nil, nil, nil)
	s := DefaultAccountQualitySettings()
	s.ActionMode, s.Stage2Enabled = "auto_pause", false
	return svc, repo, probe, s
}

func TestQualityProbePausedAccountsOnlyRecord(t *testing.T) {
	source, target := int64(10), int64(20)
	for _, tc := range []struct {
		name, mode, owner, answer, outcome string
		group                              int64
	}{
		{"record", qualityActionRecord, domain.AccountAutoEnableSourceQualityProbe, "21", "passed", source},
		{"no takeover", qualityActionPause, "", "20", "wrong", source},
		{"manual pause", qualityActionPause, "", "21", "passed", source},
		{"other policy", qualityActionPause, domain.AccountAutoEnableSourceOpenAIOAuthFailure, "21", "passed", source},
		{"no switch", qualityActionGroup, "", "20", "wrong", source},
		{"no restore", qualityActionGroup, "", "21", "passed", target},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, probe, settings := newProbeFixture()
			a := &repo.accounts[0]
			a.Schedulable, a.GroupIDs = false, []int64{tc.group}
			if tc.owner != "" {
				a.Extra[domain.AccountAutoEnableSourceExtraKey] = tc.owner
			}
			settings.ActionMode = tc.mode
			settings.FailureThreshold, settings.RecoveryThreshold = 2, 2
			if tc.mode == qualityActionGroup {
				settings.SourceGroupID, settings.DegradedGroupID = &source, &target
				svc.groupRepo = qualityGroupRepoStub{group: &domain.Group{ID: target, Platform: domain.PlatformOpenAI, Status: domain.StatusActive}}
			}
			probe.responses = []string{tc.answer, tc.answer}
			for i := range 2 {
				state, err := svc.executeRun(t.Context(), "manual", nil, settings)
				require.NoError(t, err)
				require.Len(t, state.Results, 1)
				row := state.Results[0]
				require.Equal(t, tc.outcome, row.QualityAnswerOutcome)
				if tc.outcome == "passed" {
					require.Equal(t, i+1, row.QualityConsecutivePasses)
				} else {
					require.Equal(t, i+1, row.QualityConsecutiveFailures)
				}
				require.False(t, row.Schedulable)
				require.Empty(t, row.QualityAction)
			}
			require.Len(t, repo.extra[a.ID][accountQualityHistoryExtraKey], 2)
			require.False(t, a.Schedulable)
			owner, _ := a.Extra[domain.AccountAutoEnableSourceExtraKey].(string)
			require.Equal(t, tc.owner, owner)
			require.Empty(t, repo.actions)
			require.Empty(t, repo.groups)
		})
	}
}

func TestQualityProbeManualResumeRequiresOptInAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		optIn, want  bool
	}{
		{"default off", domain.AccountAutoEnableSourceManual, false, false},
		{"manual opt-in", domain.AccountAutoEnableSourceManual, true, true},
		{"unknown legacy pause", "", true, false},
		{"other policy", domain.AccountAutoEnableSourceOpenAIOAuthFailure, true, false},
		{"probe still recovers", domain.AccountAutoEnableSourceQualityProbe, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, probe, settings := newProbeFixture()
			a := &repo.accounts[0]
			a.Schedulable = false
			if tc.source != "" {
				a.Extra[domain.AccountAutoEnableSourceExtraKey] = tc.source
			}
			settings.AutoResumeManual = tc.optIn
			settings.RecoveryThreshold = 2
			probe.responses = []string{"21", "20", "21", "21"}
			for i := range 4 {
				state, err := svc.executeRun(t.Context(), "scheduled", nil, settings)
				require.NoError(t, err)
				require.Len(t, state.Results, 1)
				resumed := tc.want && i == 3
				require.Equal(t, resumed, a.Schedulable)
				require.Equal(t, resumed, state.Results[0].QualityAction == "auto_resumed")
			}
		})
	}
}

func TestQualityProbeManualResumeSettingOnlyAppliesToAutoPause(t *testing.T) {
	svc, _, _, settings := newProbeFixture()
	svc.settingRepo = &inspectionSettingRepoStub{values: map[string]string{}}
	require.False(t, settings.AutoResumeManual)
	for _, mode := range []string{qualityActionPause, qualityActionRecord} {
		settings.ActionMode, settings.AutoResumeManual = mode, true
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		saved, err := svc.GetSettings(t.Context())
		require.NoError(t, err)
		require.Equal(t, mode == qualityActionPause, saved.AutoResumeManual)
	}
}

func TestQualityProbeOptInStartsFreshOnlyForManualPause(t *testing.T) {
	for _, manual := range []bool{false, true} {
		svc, repo, probe, settings := newProbeFixture()
		a := &repo.accounts[0]
		if manual {
			a.Schedulable = false
			a.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceManual
		}
		probe.responses = []string{"21", "21", "21"}
		for i := range 3 {
			settings.AutoResumeManual = i > 0
			state, err := svc.executeRun(t.Context(), "scheduled", nil, settings)
			require.NoError(t, err)
			require.Len(t, state.Results, 1)
			row := state.Results[0]
			if manual {
				require.Equal(t, []int{1, 1, 2}[i], row.QualityConsecutivePasses)
				require.Equal(t, i == 2, a.Schedulable)
			} else {
				require.Equal(t, i+1, row.QualityConsecutivePasses)
				require.True(t, a.Schedulable)
			}
		}
	}
}

func TestQualityProbeScheduledRunRetestsManualPause(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	svc.settingRepo = &inspectionSettingRepoStub{values: map[string]string{}}
	repo.accounts[0].Schedulable = false
	settings.Enabled, settings.AccountScope = true, "all"
	settings.QuestionPreset, settings.Stage1Prompt, settings.Stage1Answer = "tibo", qualityTiboPrompt, "True"
	probe.responses = []string{"True"}
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)

	svc.runDue()
	svc.runDue() // 同一周期内的下次 tick 不应重复发题。
	state, err := svc.loadState(t.Context())
	require.NoError(t, err)
	require.Equal(t, "scheduled", state.Trigger)
	require.Equal(t, []string{qualityTiboPrompt}, probe.prompts)
	require.Len(t, state.Results, 1)
	require.Equal(t, "passed", state.Results[0].QualityAnswerOutcome)
	require.False(t, state.Results[0].Schedulable)
	require.Empty(t, repo.actions)
}

func TestQualityHistoryPreservesAnswersAcrossOperationalErrors(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	settings.ActionMode = qualityActionRecord
	for i := range 24 {
		answer := "21"
		if i == 0 {
			answer = "20"
		}
		probe.results = append(probe.results, &domain.ScheduledTestResult{Status: "success", ResponseText: answer})
	}
	for range 30 {
		probe.results = append(probe.results, &domain.ScheduledTestResult{Status: "failed", ErrorMessage: "API returned 401"})
	}
	probe.results = append(probe.results, &domain.ScheduledTestResult{Status: "success", ResponseText: "21"})
	a := &repo.accounts[0]
	for range 54 {
		_, err := svc.executeRun(t.Context(), "manual", nil, settings)
		require.NoError(t, err)
		raw, err := json.Marshal(a.Extra)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &a.Extra))
	}
	history, ok := a.Extra[accountQualityHistoryExtraKey].([]any)
	require.True(t, ok)
	require.Len(t, history, 48)
	first, ok := history[0].(map[string]any)
	require.True(t, ok)
	last, ok := history[23].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "wrong", first["answer_outcome"])
	require.Equal(t, "passed", last["answer_outcome"])
	require.True(t, qualityAccount401Error(*a))
	_, err := svc.executeRun(t.Context(), "manual", nil, settings)
	require.NoError(t, err)
	updated, ok := a.Extra[accountQualityHistoryExtraKey].([]map[string]any)
	require.True(t, ok)
	require.Len(t, updated, 47)
	require.Equal(t, "passed", updated[0]["answer_outcome"])
	require.Equal(t, "passed", updated[len(updated)-1]["answer_outcome"])
	require.False(t, qualityAccount401Error(*a))
}

func TestQualityProbePauseAndRecoverAcrossRounds(t *testing.T) {
	svc, repo, probe, s := newProbeFixture()
	s.MinReasoningTokens = 100
	low := int64(3)
	probe.results = []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "20"},
		{Status: "failed", ErrorMessage: "429"},
		{Status: "success", ResponseText: "22"},
		{Status: "success", ResponseText: "21", ReasoningTokens: &low},
		{Status: "success", ResponseText: ""},
		{Status: "success", ResponseText: "21", ReasoningTokens: &low},
	}
	for i, tc := range []struct {
		outcome, action string
		paused          bool
		fail, pass      int
	}{
		{"wrong", "", false, 1, 0},
		{"error", "", false, 1, 0},
		{"wrong", "auto_paused", true, 2, 0},
		{"passed", "", true, 0, 1},
		{"uncertain", "", true, 0, 1},
		{"passed", "auto_resumed", false, 0, 2},
	} {
		state, err := svc.executeRun(context.Background(), "manual", nil, s)
		require.NoError(t, err)
		require.Len(t, state.Results, 1, "round %d", i)
		row := state.Results[0]
		require.Equal(t, tc.outcome, row.QualityAnswerOutcome)
		require.Equal(t, tc.action, row.QualityAction)
		require.Equal(t, tc.fail, row.QualityConsecutiveFailures)
		require.Equal(t, tc.pass, row.QualityConsecutivePasses)
		require.Equal(t, tc.paused, repo.accounts[0].QualityAutoPaused())
		require.Equal(t, !tc.paused, row.Schedulable)
		// 模拟下一轮从 PostgreSQL JSONB 重新解码，而非复用本轮 Go 类型。
		raw, err := json.Marshal(repo.extra[7])
		require.NoError(t, err)
		var extra map[string]any
		require.NoError(t, json.Unmarshal(raw, &extra))
		repo.extra[7], repo.accounts[0].Extra = extra, extra
		history, ok := extra[accountQualityHistoryExtraKey].([]any)
		require.True(t, ok)
		require.Len(t, history, i+1)
		last, ok := history[i].(map[string]any)
		require.True(t, ok)
		require.Equal(t, tc.outcome, last["answer_outcome"])
		if i == 3 {
			require.Equal(t, "wrong", last["stage1_status"])
			require.Equal(t, "21", last["actual_answer"])
			require.Equal(t, "21", last["expected_answer"])
		}
	}
	require.Equal(t, []bool{true, false}, repo.actions)
	require.Empty(t, repo.groups)
}

func TestQualityProbeQuestionChangeAndSVGDoNotCauseFalsePause(t *testing.T) {
	svc, repo, probe, s := newProbeFixture()
	probe.responses = []string{"wrong", "wrong", "ok", "<html><body><svg></svg></body></html>"}
	run := func() appsettings.AccountInspectionAccountResult {
		state, err := svc.executeRun(context.Background(), "manual", nil, s)
		require.NoError(t, err)
		return state.Results[0]
	}
	require.Equal(t, 1, run().QualityConsecutiveFailures)
	s.QuestionPreset, s.Stage1Prompt, s.Stage1Answer = "custom", "test", "ok"
	require.Equal(t, 1, run().QualityConsecutiveFailures)
	s.Stage2Enabled, s.FailureThreshold = true, 1
	row := run()
	require.Equal(t, "passed", row.QualityAnswerOutcome)
	require.Equal(t, 0, row.QualityConsecutiveFailures)
	require.Empty(t, repo.actions)
	history, ok := repo.extra[7][accountQualityHistoryExtraKey].([]map[string]any)
	require.True(t, ok)
	require.Len(t, history, 3)
	last := history[2]
	require.Equal(t, "test", last["question"])
	require.Equal(t, "ok", last["actual_answer"])
}

func TestQualityAutoPauseUsesTextAnswerWhenDrawingMismatches(t *testing.T) {
	svc, repo, probe, s := newProbeFixture()
	s.Stage2Enabled = true
	s.FailureThreshold = 1
	probe.results = []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "21"},
		{Status: "success", ResponseText: "<svg/>"},
	}

	state, err := svc.executeRun(context.Background(), "manual", nil, s)
	require.NoError(t, err)
	require.Len(t, state.Results, 1)
	row := state.Results[0]
	require.Equal(t, "passed", row.QualityAnswerOutcome)
	require.Equal(t, "passed", row.QualityStage1Status)
	require.Equal(t, "wrong", row.QualityStage2Status)
	require.Equal(t, "healthy", row.QualityStatus)
	require.Zero(t, row.QualityConsecutiveFailures)
	require.Empty(t, repo.actions, "drawing evidence must not pause a text-correct account")
	require.True(t, repo.accounts[0].Schedulable)
}

func TestQualitySwitchGroupKeepsDrawingInCombinedVerdict(t *testing.T) {
	targetID := int64(20)
	account := domain.Account{
		ID:          8,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Extra:       map[string]any{},
		GroupIDs:    []int64{10},
	}
	repo := &qualityRepoStub{groups: map[int64][]int64{}, extra: map[int64]map[string]any{account.ID: account.Extra}}
	probe := &qualityStageProbeStub{results: []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "21"},
		{Status: "success", ResponseText: "<svg/>"},
	}}
	svc := &AccountQualityMonitoringService{
		accountRepo:    repo,
		accountTestSvc: probe,
		groupRepo:      qualityGroupRepoStub{group: &domain.Group{ID: targetID, Platform: domain.PlatformOpenAI, Status: domain.StatusActive}},
	}
	settings := DefaultAccountQualitySettings()
	settings.ActionMode = qualityActionGroup
	settings.Stage2Enabled = true
	settings.DegradedGroupID = &targetID
	settings.FailureThreshold = 1
	rows := []appsettings.AccountInspectionAccountResult{neutralAccountInspectionResult(&account, time.Now().UTC())}

	require.NoError(t, svc.runQualityMonitoring(context.Background(), []domain.Account{account}, rows, settings, time.Now().UTC()))
	require.Equal(t, "passed", rows[0].QualityAnswerOutcome, "answer history remains independent from the combined verdict")
	require.Equal(t, "degraded", rows[0].QualityStatus)
	require.Equal(t, "switched_group", rows[0].QualityAction)
	require.Equal(t, []int64{targetID}, repo.groups[account.ID])
}

func TestQualitySwitchGroupRecordsOtherPlatformsWithoutRouting(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	target := int64(20)
	svc.groupRepo = qualityGroupRepoStub{group: &domain.Group{ID: target, Platform: domain.PlatformGemini, Status: domain.StatusActive}}
	settings.ActionMode, settings.AccountScope = qualityActionGroup, "all"
	settings.DegradedGroupID, settings.FailureThreshold = &target, 1
	probe.responses = []string{"20"}

	state, err := svc.executeRun(t.Context(), "manual", nil, settings)
	require.NoError(t, err)
	require.Len(t, state.Results, 1)
	require.Equal(t, "wrong", state.Results[0].QualityAnswerOutcome)
	require.Equal(t, "group_platform_skipped", state.Results[0].QualityAction)
	require.NotContains(t, state.Results[0].QualityError, "group")
	require.Len(t, repo.extra[7][accountQualityHistoryExtraKey], 1)
	require.Empty(t, repo.groups)
	require.Empty(t, repo.actions)
}

func TestQualityProbeRemappedModelStartsFreshStreak(t *testing.T) {
	svc, repo, probe, s := newProbeFixture()
	s.Model, s.AccountScope = "chat", "all"
	repo.accounts[0].Type = domain.AccountTypeAPIKey
	probe.responses = []string{"wrong", "wrong"}
	for _, model := range []string{"first-model", "other-model"} {
		repo.accounts[0].Credentials = map[string]any{"model_mapping": map[string]any{"chat": model}}
		state, err := svc.executeRun(context.Background(), "manual", nil, s)
		require.NoError(t, err)
		require.Len(t, state.Results, 1)
		require.Equal(t, 1, state.Results[0].QualityConsecutiveFailures)
		require.Empty(t, repo.actions)
	}
}

func TestQualityProbeQueueKeepsAccountOrderAndModelMapping(t *testing.T) {
	settings := DefaultAccountQualitySettings()
	settings.AccountScope, settings.Model = "all", "gemini-2.5-flash"
	settings.MaxConcurrent, settings.Stage2Enabled = 1, false
	account := func(id int64, kind, mapped string) domain.Account {
		return domain.Account{
			ID: id, Platform: domain.PlatformGemini, Type: kind, Status: domain.StatusActive, Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{settings.Model: mapped}},
		}
	}
	repo := &qualityRepoStub{extra: map[int64]map[string]any{}, accounts: []domain.Account{
		{ID: 1, Status: domain.StatusDisabled},
		account(8, domain.AccountTypeAPIKey, "gemini-2.5-pro"),
		account(3, domain.AccountTypeAPIKey, "gemini-3-pro-image-preview"),
		account(2, domain.AccountTypeOAuth, "ignored-by-gemini-oauth"),
	}}
	probe := &qualityStageProbeStub{responses: []string{"21", "20"}}
	store := &qualityConversationStore{}
	svc := NewAccountQualityMonitoringService(repo, nil, probe, nil, store, nil)
	state, err := svc.executeRun(t.Context(), "manual", nil, settings)
	require.NoError(t, err)
	require.Len(t, probe.prompts, 2)
	require.Len(t, store.runs, 2)
	require.Len(t, state.Results, 2)
	require.Equal(t, 2, state.Progress.Total)
	require.Equal(t, 2, state.Progress.Completed)
	for i, want := range []struct {
		id     int64
		mapped string
	}{{8, "gemini-2.5-pro"}, {2, settings.Model}} {
		require.Equal(t, want.id, state.Results[i].AccountID)
		require.Equal(t, want.id, store.runs[i].AccountID)
		runtime := store.runs[i].Details.Runtime
		require.Equal(t, settings.Model, runtime.RequestedModel)
		require.Equal(t, want.mapped, runtime.MappedModel)
		require.Equal(t, settings.streakKey(&QualityProbeTarget{MappedModel: want.mapped}), qualityStreakKey(repo.extra[want.id]))
	}
}

func TestQualityProbeManualOverrideAndWriteFailure(t *testing.T) {
	svc, repo, probe, s := newProbeFixture()
	s.RecoveryThreshold, s.FailureThreshold = 1, 1
	probe.responses = []string{"wrong", "21", "wrong"}
	_, err := svc.executeRun(context.Background(), "manual", nil, s)
	require.NoError(t, err)
	stale := repo.accounts[0]
	stale.Extra = map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceQualityProbe}
	delete(repo.accounts[0].Extra, domain.AccountAutoEnableSourceExtraKey)
	rows := []appsettings.AccountInspectionAccountResult{{}}
	require.NoError(t, svc.runQualityMonitoring(context.Background(), []domain.Account{stale}, rows, s, time.Now()))
	require.Empty(t, rows[0].QualityAction)
	require.Zero(t, rows[0].QualityConsecutivePasses)
	require.False(t, repo.accounts[0].Schedulable)
	require.Equal(t, []bool{true}, repo.actions)
	repo.accounts[0].Schedulable = true
	repo.err = errors.New("pause write failed")
	state := &appsettings.AccountQualityRunState{}
	_, err = svc.executeRun(context.Background(), "manual", state, s)
	require.ErrorIs(t, err, repo.err)
	require.Len(t, state.Results, 1)
	require.Equal(t, 1, state.Results[0].QualityConsecutiveFailures, "写入失败不发布新的计数")
	require.True(t, repo.accounts[0].Schedulable)
}

func TestQualityProbeFailedWriteDoesNotSeedNextRound(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	svc.settingRepo = &inspectionSettingRepoStub{values: map[string]string{}}
	settings.RecoveryThreshold = 2
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)

	probe.responses = []string{"wrong", "21"}
	repo.err = errors.New("save failed")
	_, err = svc.RunNow(t.Context(), "manual")
	require.ErrorIs(t, err, repo.err)
	require.Empty(t, repo.accounts[0].Extra)

	repo.err = nil
	state, err := svc.RunNow(t.Context(), "manual")
	require.NoError(t, err)
	require.Len(t, state.Results, 1)
	require.Equal(t, "healthy", state.Results[0].QualityStatus, "运行报告不能替代账号已保存的判定")
	require.Equal(t, 1, state.Results[0].QualityConsecutivePasses)
	require.Equal(t, "healthy", repo.extra[7][accountQualityStatusExtraKey])
}

func TestQualityRecoveryKeepsDegradedUntilThresholdAfterError(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	settings.FailureThreshold, settings.RecoveryThreshold = 1, 2
	probe.results = []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "20"},
		{Status: "failed", ErrorMessage: "timeout"},
		{Status: "success", ResponseText: "21"},
		{Status: "success", ResponseText: "21"},
	}
	for i, want := range []string{"degraded", "error", "degraded", "healthy"} {
		state, err := svc.executeRun(context.Background(), "manual", nil, settings)
		require.NoError(t, err)
		require.Len(t, state.Results, 1)
		require.Equal(t, want, state.Results[0].QualityStatus, "round %d", i)
		require.Equal(t, i < 3, repo.accounts[0].QualityAutoPaused())
		if i == 2 {
			require.Equal(t, "degraded", repo.extra[7][accountQualityStatusExtraKey])
			require.Equal(t, 1, state.Results[0].QualityConsecutivePasses)
		}
	}
}

func TestQualityAutoPausePersistsOnlyAnswerVerdict(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	settings.MinReasoningTokens, settings.Stage2Enabled = 100, true
	low := int64(2)
	probe.results = []*domain.ScheduledTestResult{
		{Status: "success", ResponseText: "21", ReasoningTokens: &low},
		{Status: "failed", ErrorMessage: "timeout"},
	}
	state, err := svc.executeRun(context.Background(), "manual", nil, settings)
	require.NoError(t, err)
	row := state.Results[0]
	require.Equal(t, "wrong", row.QualityStage1Status)
	require.Equal(t, "error", row.QualityStage2Status)
	require.Equal(t, "passed", row.QualityAnswerOutcome)
	require.Equal(t, "healthy", row.QualityStatus)
	require.Equal(t, "healthy", repo.extra[7][accountQualityStatusExtraKey])
	require.Equal(t, 1, repo.extra[7][accountQualityPassesExtraKey])
	require.Zero(t, repo.extra[7][accountQualityFailuresExtraKey])
	require.Empty(t, repo.actions)
}

func TestQualitySwitchGroupStartsFreshWhenPolicyChanges(t *testing.T) {
	for name, change := range map[string]func(*AccountQualitySettings){
		"question": func(s *AccountQualitySettings) { s.Stage1Prompt = "another question" },
		"answer":   func(s *AccountQualitySettings) { s.Stage1Answer = "ok" },
		"model":    func(s *AccountQualitySettings) { s.Model = "gpt-5.4" },
		"target":   func(s *AccountQualitySettings) { id := int64(30); s.DegradedGroupID = &id },
		"tokens":   func(s *AccountQualitySettings) { s.MinReasoningTokens = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			svc, repo, probe, settings := newProbeFixture()
			target := int64(20)
			settings.ActionMode, settings.DegradedGroupID = qualityActionGroup, &target
			repo.accounts[0].GroupIDs = []int64{10}
			probe.responses = []string{"wrong", "wrong", "wrong"}
			for i, want := range []int{1, 1, 2} {
				if i == 1 {
					change(&settings)
				}
				svc.groupRepo = qualityGroupRepoStub{group: &domain.Group{ID: *settings.DegradedGroupID, Platform: domain.PlatformOpenAI, Status: domain.StatusActive}}
				state, err := svc.executeRun(context.Background(), "manual", nil, settings)
				require.NoError(t, err)
				require.Len(t, state.Results, 1)
				require.Equal(t, want, state.Results[0].QualityConsecutiveFailures)
				if i < 2 {
					require.Empty(t, repo.groups)
				}
			}
			require.Equal(t, []int64{*settings.DegradedGroupID}, repo.groups[7])
		})
	}
}

func TestQualityRecordFailuresDoNotTriggerNewGroupPolicy(t *testing.T) {
	svc, repo, probe, settings := newProbeFixture()
	target := int64(20)
	svc.groupRepo = qualityGroupRepoStub{group: &domain.Group{ID: target, Platform: domain.PlatformOpenAI, Status: domain.StatusActive}}
	settings.ActionMode = qualityActionRecord
	probe.responses = []string{"wrong", "wrong"}
	_, err := svc.executeRun(context.Background(), "manual", nil, settings)
	require.NoError(t, err)
	settings.ActionMode, settings.DegradedGroupID = qualityActionGroup, &target
	state, err := svc.executeRun(context.Background(), "manual", nil, settings)
	require.NoError(t, err)
	require.Equal(t, 1, state.Results[0].QualityConsecutiveFailures)
	require.Empty(t, repo.groups)
}

func TestQualityInFlightRunHonorsSavedRecordOnly(t *testing.T) {
	svc, repo, _, settings := newProbeFixture()
	svc.settingRepo = &inspectionSettingRepoStub{values: map[string]string{}}
	probe := &blockingQualityProbeStub{started: make(chan struct{}), release: make(chan struct{})}
	svc.accountTestSvc = probe
	settings.FailureThreshold, settings.Stage1Answer = 1, "22"
	ctx := context.Background()
	_, err := svc.UpdateSettings(ctx, &settings)
	require.NoError(t, err)
	_, err = svc.StartNow(ctx, "manual")
	require.NoError(t, err)
	select {
	case <-probe.started:
	case <-time.After(3 * time.Second):
		close(probe.release)
		t.Fatal("probe did not start")
	}
	settings.ActionMode = qualityActionRecord
	_, err = svc.UpdateSettings(ctx, &settings)
	close(probe.release)
	svc.runWG.Wait()
	require.NoError(t, err)
	require.True(t, repo.accounts[0].Schedulable)
	require.Empty(t, repo.actions)
	require.Len(t, repo.extra[7][accountQualityHistoryExtraKey], 1)
}
