//go:build integration

package repository

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
)

func quotaPauseOAuth(name string, extra map[string]any) *domain.Account {
	return &domain.Account{
		Name:        name,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture", "refresh_token": "refresh", "chatgpt_account_id": "quota-fixture"},
		Extra:       extra,
	}
}

func (s *AccountRepoSuite) TestQuotaPausedListSummaryAndPagination() {
	prefix := "quota-pause-list-"
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	now := time.Now().UTC().Format(time.RFC3339)
	s.Require().NoError(NewSettingRepository(s.client).Set(s.ctx, domain.SettingKeyAccountInspectionSettings, `{"enabled":true}`))

	quota5h := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"quota-5h", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_reset_at":     future,
	}))
	quota7d := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"quota-7d", map[string]any{
		"codex_7d_used_percent": 100.0,
		"codex_7d_reset_at":     future,
	}))
	quotaDefault := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"quota-default", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_observed_at":  now,
	}))
	quotaCustom := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"quota-custom", map[string]any{
		"codex_5h_used_percent":   95.0,
		"codex_5h_reset_at":       future,
		"auto_pause_5h_threshold": 0.95,
	}))
	normal := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"normal", map[string]any{
		"codex_5h_used_percent": 99.9,
		"codex_5h_reset_at":     future,
	}))
	expired := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"expired", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_reset_at":     past,
	}))
	nearThreshold := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"near-threshold", map[string]any{
		"codex_7d_used_percent": 99.99,
		"codex_7d_reset_at":     future,
	}))
	exemptWindow := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"exempt-window", map[string]any{
		"codex_7d_used_percent":  100.0,
		"codex_7d_reset_at":      future,
		"auto_pause_7d_disabled": true,
	}))
	noEvidence := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"no-evidence", map[string]any{
		"codex_5h_used_percent": 100.0,
	}))
	full := map[string]any{"codex_5h_used_percent": 100.0, "codex_5h_reset_at": future}
	manual := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"manual", full))
	rateLimited := mustCreateAccount(s.T(), s.client, quotaPauseOAuth(prefix+"rate-limited", full))
	s.Require().NoError(s.repo.SetSchedulable(s.ctx, manual.ID, false))
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, rateLimited.ID, time.Now().Add(time.Hour)))

	list := func(status string) []domain.Account {
		rows, err := s.repo.ListAllWithFilters(s.ctx, "openai", "oauth", status, prefix, 0, "")
		s.Require().NoError(err)
		return rows
	}
	quotaPaused := list("quota_paused")
	s.Require().ElementsMatch([]int64{quota5h.ID, quota7d.ID, quotaDefault.ID, quotaCustom.ID}, quotaPauseAccountIDs(quotaPaused))
	active := list(domain.StatusActive)
	s.Require().ElementsMatch([]int64{normal.ID, expired.ID, nearThreshold.ID, exemptWindow.ID, noEvidence.ID}, quotaPauseAccountIDs(active))
	s.Require().ElementsMatch([]int64{manual.ID}, quotaPauseAccountIDs(list("unschedulable")))
	s.Require().ElementsMatch([]int64{rateLimited.ID}, quotaPauseAccountIDs(list("rate_limited")))

	page1, result, err := s.repo.ListWithFilters(
		s.ctx,
		pagination.PaginationParams{Page: 1, PageSize: 2, SortBy: "name", SortOrder: "asc"},
		"openai", "oauth", "quota_paused", prefix, 0, "",
	)
	s.Require().NoError(err)
	s.Require().Equal(int64(4), result.Total)
	s.Require().Len(page1, 2)

	page2, result, err := s.repo.ListWithFilters(
		s.ctx,
		pagination.PaginationParams{Page: 2, PageSize: 2, SortBy: "name", SortOrder: "asc"},
		"openai", "oauth", "quota_paused", prefix, 0, "",
	)
	s.Require().NoError(err)
	s.Require().Equal(int64(4), result.Total)
	s.Require().Len(page2, 2)
	s.Require().NotEqual(page1[0].ID, page2[0].ID)
	s.Require().ElementsMatch(quotaPauseAccountIDs(quotaPaused), append(quotaPauseAccountIDs(page1), quotaPauseAccountIDs(page2)...))

	summary, err := s.repo.GetAccountStatusSummary(s.ctx, domain.AccountStatusSummaryFilter{
		Platform:    "openai",
		AccountType: "oauth",
		Search:      prefix,
	})
	s.Require().NoError(err)
	s.Require().Equal(int64(11), summary.Total)
	s.Require().Equal(int64(5), summary.Active)
	s.Require().Equal(int64(1), summary.RateLimited)
	s.Require().Zero(summary.TempUnschedulable)
	s.Require().Zero(summary.Error)
	s.Require().Equal(int64(1), summary.Unschedulable)
	s.Require().Zero(summary.Inactive)
	s.Require().Equal(int64(4), summary.QuotaPaused)
	s.Require().NotNil(summary.QuotaPauseUntil)
	s.Require().Equal(future, summary.QuotaPauseUntil.Format(time.RFC3339))

	empty, err := s.repo.ListAllWithFilters(s.ctx, "openai", "oauth", "quota_paused", prefix+"normal", 0, "")
	s.Require().NoError(err)
	s.Require().Empty(empty)
}

func (s *AccountRepoSuite) TestQualityProbeIgnoresQuotaPausedOAuthBackupUntilRecovered() {
	group := mustCreateGroup(s.T(), s.client, &domain.Group{
		Name:     "quota-pause-quality-group",
		Platform: domain.PlatformOpenAI,
	})
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	s.Require().NoError(NewSettingRepository(s.client).Set(s.ctx, domain.SettingKeyAccountInspectionSettings, `{"enabled":true}`))
	current := s.newProbeOAuthAccount("quota-pause-quality-current")
	quotaPausedBackup := mustCreateAccount(s.T(), s.client, quotaPauseOAuth("quota-pause-quality-backup", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_reset_at":     future,
	}))
	manualBackup := mustCreateAccount(s.T(), s.client, quotaPauseOAuth("quota-pause-quality-manual", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_reset_at":     future,
	}))
	rateLimitedBackup := mustCreateAccount(s.T(), s.client, quotaPauseOAuth("quota-pause-quality-rate-limited", map[string]any{
		"codex_5h_used_percent": 100.0,
		"codex_5h_reset_at":     future,
	}))
	for _, account := range []*domain.Account{current, quotaPausedBackup, manualBackup, rateLimitedBackup} {
		mustBindAccountToGroup(s.T(), s.client, account.ID, group.ID, int(account.ID))
	}
	s.Require().NoError(s.repo.SetSchedulable(s.ctx, manualBackup.ID, false))
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, rateLimitedBackup.ID, time.Now().Add(time.Hour)))

	svc, probe := s.newQualityProbeForAccount(current.ID, "auto_pause", nil)
	probe.text = "3"
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	s.Require().Empty(state.Results[0].QualityAction)

	state, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	s.Require().Equal("kept_last_account", state.Results[0].QualityAction)
	got, err := s.repo.GetByID(s.ctx, current.ID)
	s.Require().NoError(err)
	s.Require().True(got.Schedulable, "a quota-paused OAuth account is not a usable backup")
	s.Require().False(got.QualityAutoPaused())

	s.Require().NoError(s.client.Account.UpdateOneID(quotaPausedBackup.ID).SetExtra(map[string]any{
		"codex_5h_used_percent": 99.0,
		"codex_5h_reset_at":     future,
	}).Exec(s.ctx))
	state, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	s.Require().Equal("auto_paused", state.Results[0].QualityAction)
	got, err = s.repo.GetByID(s.ctx, current.ID)
	s.Require().NoError(err)
	s.Require().False(got.Schedulable, "a recovered OAuth backup should permit pausing the current account")
	s.Require().True(got.QualityAutoPaused())
}

func quotaPauseAccountIDs(accounts []domain.Account) []int64 {
	ids := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		ids = append(ids, account.ID)
	}
	return ids
}
