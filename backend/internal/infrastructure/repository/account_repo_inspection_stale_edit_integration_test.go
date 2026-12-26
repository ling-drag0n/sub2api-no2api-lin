//go:build integration

package repository

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *AccountRepoSuite) TestResumeAccountAfterInspectionStaleEditCannotBypassRecovery() {
	account := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "inspection-stale-before-recovery", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true,
	})
	stale, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	off := false
	_, err = s.repo.BulkUpdate(s.ctx, []int64{account.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	stale.Name = "ordinary edit after inspection pause"
	s.Require().NoError(s.repo.Update(s.ctx, stale))
	got, err := s.repo.GetByID(s.ctx, account.ID)
	s.Require().NoError(err)
	s.Require().False(got.Schedulable)
	s.Require().True(got.InspectionAutoPaused())
	s.Require().NotEmpty(got.Extra[domain.AccountInspectionPausedAtExtraKey])
}
