//go:build integration

package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionRestoresOnlyInspectionOwnedPause() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-recovery-cas", Platform: domain.PlatformOpenAI,
		Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "observed"},
		Extra:       map[string]any{"unrelated": "keep"},
	})
	off := false
	_, err := s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	observed, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	resumedAt := time.Now().UTC()
	var beforeOutbox int
	s.Require().NoError(scanSingleRow(s.ctx, s.repo.sql,
		"SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1 AND account_id = $2",
		[]any{domain.SchedulerOutboxEventAccountChanged, account.ID}, &beforeOutbox))

	resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, resumedAt)
	s.Require().NoError(err)
	s.Require().True(resumed)
	got, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().True(got.Schedulable)
	s.Require().Equal("keep", got.Extra["unrelated"])
	s.Require().Empty(got.Extra[domain.AccountAutoEnableSourceExtraKey])
	s.Require().Empty(got.Extra[domain.AccountSchedulingDisabledReasonExtraKey])
	s.Require().NotEmpty(got.Extra[domain.AccountInspectionPausedAtExtraKey])
	s.Require().NotEmpty(got.Extra[domain.AccountInspectionResumedAtExtraKey])

	var outboxCount int
	s.Require().NoError(scanSingleRow(s.ctx, s.repo.sql,
		"SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1 AND account_id = $2",
		[]any{domain.SchedulerOutboxEventAccountChanged, account.ID}, &outboxCount))
	s.Require().Equal(beforeOutbox+1, outboxCount)
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionSkipsConcurrentIdentityOrOwnerChanges() {
	for _, tc := range []struct {
		name   string
		mutate func(*domain.Account)
	}{
		{name: "credentials", mutate: func(a *domain.Account) {
			s.Require().NoError(s.repo.UpdateCredentials(s.ctx, a.ID, map[string]any{"access_token": "fresh"}))
		}},
		{name: "proxy", mutate: func(a *domain.Account) {
			proxy := mustCreateProxy(s.T(), s.client, &domain.Proxy{Name: fmt.Sprintf("inspection-recovery-proxy-%d", a.ID)})
			s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetProxyID(proxy.ID).Exec(s.ctx))
		}},
		{name: "manual owner", mutate: func(a *domain.Account) {
			s.Require().NoError(s.repo.SetSchedulableWithReason(s.ctx, a.ID, false, "manual"))
		}},
		{name: "oauth circuit owner", mutate: func(a *domain.Account) {
			extra := map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceOpenAIOAuthFailure}
			s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetExtra(extra).Exec(s.ctx))
		}},
		{name: "quality owner", mutate: func(a *domain.Account) {
			extra := map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceQualityProbe}
			s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetExtra(extra).Exec(s.ctx))
		}},
	} {
		s.Run(tc.name, func() {
			account := mustCreateAccount(s.T(), s.client, &domain.Account{
				Name: "inspection-recovery-" + tc.name, Platform: domain.PlatformOpenAI,
				Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "observed"},
			})
			off := false
			_, err := s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
			s.Require().NoError(err)
			observed, err := s.repo.GetByID(s.ctx, account.ID)
			s.Require().NoError(err)
			tc.mutate(observed)

			resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, time.Now().UTC())
			s.Require().NoError(err)
			s.Require().False(resumed)
			got, err := s.repo.GetByID(s.ctx, account.ID)
			s.Require().NoError(err)
			s.Require().False(got.Schedulable)
		})
	}
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionSkipsExpiredAccount() {
	expires := time.Now().UTC().Add(-time.Minute)
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-recovery-expired", Platform: domain.PlatformOpenAI,
		Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true,
		AutoPauseOnExpired: true, ExpiresAt: &expires,
		Credentials: map[string]any{"access_token": "observed"},
	})
	s.Require().NoError(s.client.Account.UpdateOneID(account.ID).SetAutoPauseOnExpired(true).SetExpiresAt(expires).Exec(s.ctx))
	off := false
	_, err := s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	observed, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, time.Now().UTC())
	s.Require().NoError(err)
	s.Require().False(resumed)
	got, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().False(got.Schedulable)
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionLegacyMissingTimestamp() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-recovery-legacy", Platform: domain.PlatformOpenAI,
		Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: false,
		Credentials: map[string]any{"access_token": "observed"},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceInspection},
	})
	s.Require().NoError(s.client.Account.UpdateOneID(account.ID).SetSchedulable(false).Exec(s.ctx))
	observed, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, time.Now().UTC())
	s.Require().NoError(err)
	s.Require().True(resumed)
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionLegacyTargetDoesNotClaimNewPause() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-recovery-legacy-race", Platform: domain.PlatformOpenAI,
		Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: false,
		Credentials: map[string]any{"access_token": "observed"},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceInspection},
	})
	s.Require().NoError(s.client.Account.UpdateOneID(account.ID).SetSchedulable(false).Exec(s.ctx))
	observed, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().NoError(s.client.Account.UpdateOneID(account.ID).SetSchedulable(true).Exec(s.ctx))
	newPause := false
	_, err = s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &newPause, InspectionPause: true})
	s.Require().NoError(err)
	resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, time.Now().UTC())
	s.Require().NoError(err)
	s.Require().False(resumed)
	got, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().False(got.Schedulable)
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionUsesDetachedSnapshotSync() {
	client := testEntClient(s.T())
	account := mustCreateAccount(s.T(), client, &domain.Account{
		Name: "inspection-recovery-sync", Platform: domain.PlatformOpenAI,
		Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "observed"},
	})
	s.T().Cleanup(func() {
		// 停调写批量事件，恢复写单账号事件；两者都只清理本次夹具。
		_, err := integrationDB.ExecContext(context.Background(), `
			DELETE FROM scheduler_outbox WHERE account_id = $2 OR
			(event_type = $1 AND payload->'account_ids' = jsonb_build_array($2::bigint))`,
			domain.SchedulerOutboxEventAccountBulkChanged, account.ID)
		s.Require().NoError(err)
		_, err = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", account.ID)
		s.Require().NoError(err)
	})
	cache := &schedulerCacheRecorder{}
	repo := newAccountRepositoryWithSQL(client, integrationDB, cache)
	off := false
	_, err := repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	observed, err := repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	cache.setAccounts = nil
	resumed, err := repo.ResumeAccountAfterInspection(context.Background(), observed, time.Now().UTC())
	s.Require().NoError(err)
	s.Require().True(resumed)
	s.Require().Len(cache.setAccounts, 1)
	s.Require().True(cache.accounts[account.ID].Schedulable)
}

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionKeepsRecoveryBoundaryDuringStaleEdit() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-recovery-stale-edit", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "observed"},
	})
	stale, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	off := false
	_, err = s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	observed, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	resumed, err := s.repo.ResumeAccountAfterInspection(s.ctx, observed, time.Now().UTC())
	s.Require().NoError(err)
	s.Require().True(resumed)
	stale.Name = "edited after recovery"
	s.Require().NoError(s.repo.Update(s.ctx, stale))
	got, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().NotEmpty(got.Extra[domain.AccountInspectionResumedAtExtraKey])
	s.Require().NotEmpty(got.Extra[domain.AccountInspectionPausedAtExtraKey])
	s.Require().True(got.Schedulable)
}
