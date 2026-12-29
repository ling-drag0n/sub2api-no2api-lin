//go:build integration

package repository

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
)

func (s *APIKeyRepoSuite) TestGroupVersionProtectsConcurrentRoutingEdits() {
	user := s.mustCreateUser("group-version@test.com")
	primary := s.mustCreateGroup("group-version-primary")
	fallback := s.mustCreateGroup("group-version-fallback")
	limit := 1.5
	key := &domain.APIKey{UserID: user.ID, Name: "original", Key: "sk-group-version", Status: domain.StatusActive}
	key.SetGroupBindings([]domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: primary.ID}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: fallback.ID, MaxRateMultiplier: &limit}},
	})
	s.Require().NoError(s.repo.Create(s.ctx, key))
	stale, err := s.repo.GetByID(s.ctx, key.ID)
	s.Require().NoError(err)
	s.Require().Equal(fallback.Name, stale.GroupBindings[1].DisplayName)
	s.Require().Nil(stale.GroupBindings[1].Group)
	s.Require().NoError(stale.ExpectGroupVersion(nil))
	list, _, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{Page: 1, PageSize: 10}, domain.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Len(list, 1)
	s.Require().Equal(fallback.Name, list[0].GroupBindings[1].DisplayName)
	s.Require().Equal(stale.GroupVersion(), list[0].GroupVersion())

	// 改名和用量变化不应阻塞当前分组编辑。
	s.Require().NoError(s.client.APIKey.UpdateOneID(key.ID).SetName("renamed").SetQuotaUsed(3).Exec(s.ctx))
	s.Require().NoError(key.ExpectGroupVersion(nil))
	key.AssignGroup(fallback)
	fields := domain.APIKeyUpdateFields{GroupID: true, GroupBindings: true}
	s.Require().NoError(s.repo.Update(s.ctx, key, fields))

	stale.AssignGroup(nil)
	stale.Name = "stale"
	fields.Name, fields.QuotaUsed = true, true
	s.Require().ErrorIs(s.repo.Update(s.ctx, stale, fields), domain.ErrAPIKeyGroupConflict)
	got, err := s.repo.GetByID(s.ctx, key.ID)
	s.Require().NoError(err)
	s.Require().Equal("renamed", got.Name)
	s.Require().Equal(3.0, got.QuotaUsed)
	s.Require().Equal(key.GroupVersion(), got.GroupVersion())
	s.Require().Equal(fallback.ID, *got.GroupID)
	s.Require().Equal(limit, *got.GroupBindings[0].MaxRateMultiplier)
}
