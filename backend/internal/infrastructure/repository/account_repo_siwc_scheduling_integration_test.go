//go:build integration

package repository

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/codexsimulation"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
)

func (s *AccountRepoSuite) TestCodexPrewarm429SchedulingExcludesSIWCFromAllQueries() {
	previousGlobal := codexsimulation.PrewarmContinuationEnabled()
	codexsimulation.SetPrewarmContinuationEnabled(false)
	s.T().Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(previousGlobal) })

	future := time.Now().Add(time.Hour)
	group := mustCreateGroup(s.T(), s.client, &service.Group{
		Name:     "g-siwc-codex-429-scheduling",
		Platform: service.PlatformOpenAI,
	})

	type fixture struct {
		name        string
		accountType string
		credentials map[string]any
		extra       map[string]any
	}
	fixtures := []fixture{
		{
			name:        "siwc-lower",
			accountType: service.AccountTypeOAuth,
			credentials: map[string]any{"auth_mode": "siwc"},
			extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		},
		{
			name:        "siwc-trimmed-upper",
			accountType: service.AccountTypeOAuth,
			credentials: map[string]any{"auth_mode": " SIWC "},
			extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		},
		{
			name:        "oauth-missing-auth-mode",
			accountType: service.AccountTypeOAuth,
			credentials: map[string]any{"access_token": "oauth"},
			extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		},
		{
			name:        "oauth-normal",
			accountType: service.AccountTypeOAuth,
			credentials: map[string]any{"auth_mode": "oauth"},
			extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		},
		{
			name:        "apikey-with-flag",
			accountType: service.AccountTypeAPIKey,
			credentials: map[string]any{"auth_mode": "siwc", "api_key": "fixture"},
			extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		},
	}

	expected := make(map[int64]bool, len(fixtures))
	accounts := make([]*service.Account, 0, len(fixtures))
	for _, tc := range fixtures {
		account := mustCreateAccount(s.T(), s.client, &service.Account{
			Name:        tc.name,
			Platform:    service.PlatformOpenAI,
			Type:        tc.accountType,
			Credentials: tc.credentials,
			Extra:       tc.extra,
		})
		mustBindAccountToGroup(s.T(), s.client, account.ID, group.ID, 1)
		s.Require().NoError(s.client.Account.UpdateOneID(account.ID).
			SetRateLimitResetAt(future).
			Exec(s.ctx))

		loaded, err := s.repo.GetByID(s.ctx, account.ID)
		s.Require().NoError(err, tc.name)
		expected[account.ID] = loaded.IsCodexPrewarmContinuationEnabled()
		accounts = append(accounts, account)
	}

	assertIDs := func(label string, got []service.Account) {
		s.T().Helper()
		gotIDs := idsOfAccounts(got)
		for _, account := range accounts {
			if expected[account.ID] {
				s.Contains(gotIDs, account.ID, "%s: enabled account %s must remain schedulable", label, account.Name)
			} else {
				s.NotContains(gotIDs, account.ID, "%s: disabled account %s must remain blocked", label, account.Name)
			}
		}
	}

	all, err := s.repo.ListSchedulable(s.ctx)
	s.Require().NoError(err)
	assertIDs("all", all)
	byGroup, err := s.repo.ListSchedulableByGroupID(s.ctx, group.ID)
	s.Require().NoError(err)
	assertIDs("group", byGroup)
	byPlatform, err := s.repo.ListSchedulableByPlatform(s.ctx, service.PlatformOpenAI)
	s.Require().NoError(err)
	assertIDs("platform", byPlatform)
	byPlatforms, err := s.repo.ListSchedulableByPlatforms(s.ctx, []string{service.PlatformOpenAI})
	s.Require().NoError(err)
	assertIDs("platforms", byPlatforms)

	capacity, err := s.repo.ListSchedulableCapacityByGroupIDs(s.ctx, []int64{group.ID})
	s.Require().NoError(err)
	capacityIDs := make([]int64, 0, len(capacity))
	for _, row := range capacity {
		capacityIDs = append(capacityIDs, row.AccountID)
	}
	for _, account := range accounts {
		if expected[account.ID] {
			s.Contains(capacityIDs, account.ID, "capacity must include enabled account %s", account.Name)
		} else {
			s.NotContains(capacityIDs, account.ID, "capacity must exclude SIWC/APIKey account %s", account.Name)
		}
	}
}

func (s *AccountRepoSuite) TestCodexPrewarm429GlobalForceStillExcludesSIWC() {
	previousGlobal := codexsimulation.PrewarmContinuationEnabled()
	codexsimulation.SetPrewarmContinuationEnabled(true)
	s.T().Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(previousGlobal) })

	future := time.Now().Add(time.Hour)
	group := mustCreateGroup(s.T(), s.client, &service.Group{
		Name:     "g-siwc-codex-global-force",
		Platform: service.PlatformOpenAI,
	})
	create := func(name string, accountType string, credentials map[string]any) *service.Account {
		account := mustCreateAccount(s.T(), s.client, &service.Account{
			Name:        name,
			Platform:    service.PlatformOpenAI,
			Type:        accountType,
			Credentials: credentials,
		})
		mustBindAccountToGroup(s.T(), s.client, account.ID, group.ID, 1)
		s.Require().NoError(s.client.Account.UpdateOneID(account.ID).
			SetRateLimitResetAt(future).
			Exec(s.ctx))
		return account
	}

	siwc := create("siwc-global-force", service.AccountTypeOAuth, map[string]any{"auth_mode": "siwc"})
	oauth := create("oauth-global-force", service.AccountTypeOAuth, map[string]any{"auth_mode": "oauth"})
	apiKey := create("apikey-global-force", service.AccountTypeAPIKey, map[string]any{"auth_mode": "siwc", "api_key": "fixture"})

	got, err := s.repo.ListSchedulableByGroupID(s.ctx, group.ID)
	s.Require().NoError(err)
	gotIDs := idsOfAccounts(got)
	s.NotContains(gotIDs, siwc.ID, "global force must not make SIWC schedulable")
	s.Contains(gotIDs, oauth.ID, "global force must keep ordinary OAuth schedulable")
	s.NotContains(gotIDs, apiKey.ID, "global force must not make APIKey schedulable")
}

func (s *GroupRepoSuite) TestCodexPrewarm429SIWCRemainsHardBlockedInGroupCounts() {
	previousGlobal := codexsimulation.PrewarmContinuationEnabled()
	codexsimulation.SetPrewarmContinuationEnabled(true)
	s.T().Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(previousGlobal) })

	future := time.Now().Add(time.Hour)
	g := &service.Group{
		Name:             "g-siwc-codex-hard-block",
		Platform:         service.PlatformOpenAI,
		RateMultiplier:   1,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
	}
	s.Require().NoError(s.repo.Create(s.ctx, g))
	client := s.tx.Client()
	create := func(name string, credentials map[string]any) *service.Account {
		account := mustCreateAccount(s.T(), client, &service.Account{
			Name:        name,
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Credentials: credentials,
			Extra:       map[string]any{service.CodexPrewarmContinuationExtraKey: true},
		})
		mustBindAccountToGroup(s.T(), client, account.ID, g.ID, 1)
		_, err := client.Account.UpdateOneID(account.ID).
			SetTempUnschedulableUntil(future).
			SetTempUnschedulableReason(`{"status_code":429,"error_message":"limited"}`).
			Save(s.ctx)
		s.Require().NoError(err)
		return account
	}

	siwc := create("siwc-hard-429", map[string]any{"auth_mode": " SIWC "})
	oauth := create("oauth-soft-429", map[string]any{"auth_mode": "oauth"})

	total, active, err := s.repo.GetAccountCount(s.ctx, g.ID)
	s.Require().NoError(err)
	s.Equal(int64(2), total)
	s.Equal(int64(1), active, "SIWC 429 must not enter active group capacity")

	groups, _, err := s.repo.ListWithFilters(
		s.ctx,
		pagination.PaginationParams{Page: 1, PageSize: 20},
		service.PlatformOpenAI,
		service.StatusActive,
		g.Name,
		nil,
	)
	s.Require().NoError(err)
	s.Require().Len(groups, 1)
	s.Equal(int64(1), groups[0].ActiveAccountCount)
	s.Equal(int64(1), groups[0].RateLimitedAccountCount)

	accountRepo := newAccountRepositoryWithSQL(client, s.tx, nil)
	tempBlocked, _, err := accountRepo.ListWithFilters(
		s.ctx,
		pagination.PaginationParams{Page: 1, PageSize: 20},
		service.PlatformOpenAI,
		service.AccountTypeOAuth,
		"temp_unschedulable",
		"",
		g.ID,
		"",
	)
	s.Require().NoError(err)
	s.Require().Len(tempBlocked, 1)
	s.Equal(siwc.ID, tempBlocked[0].ID, "SIWC 429 must remain in the hard temp-unschedulable bucket")

	capacity, err := accountRepo.ListSchedulableCapacityByGroupIDs(s.ctx, []int64{g.ID})
	s.Require().NoError(err)
	s.Require().Len(capacity, 1)
	s.Equal(oauth.ID, capacity[0].AccountID)
	s.NotEqual(siwc.ID, capacity[0].AccountID)
}
