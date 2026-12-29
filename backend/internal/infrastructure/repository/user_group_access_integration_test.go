//go:build integration

package repository

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *UserRepoSuite) TestGroupAccessRejectsStaleEdits() {
	first := s.mustCreateGroup("access-first")
	next := s.mustCreateGroup("access-next")
	owner := s.mustCreateUser(&domain.User{AllowedGroups: []int64{first.ID}})
	fields := domain.UserUpdateFields{
		AllowedGroups: true, RestrictPublicGroups: true,
		ExpectedGroupAccess: &domain.UserGroupAccess{AllowedGroups: []int64{first.ID}},
	}
	// 在读取用户之后，另一次 Key 改组已经自动授予新组。
	s.Require().NoError(s.repo.AddGroupToAllowedGroups(s.ctx, owner.ID, next.ID))
	owner.AllowedGroups = nil
	owner.RestrictPublicGroups = true
	s.Require().ErrorIs(s.repo.Update(s.ctx, owner, fields), domain.ErrGroupAccessChanged)
	got, err := s.repo.GetByID(s.ctx, owner.ID)
	s.Require().NoError(err)
	s.Require().False(got.RestrictPublicGroups)
	s.Require().ElementsMatch([]int64{first.ID, next.ID}, got.AllowedGroups)

	// 顺序不影响授权。只改变公开限制也必须让旧窗口失效。
	fields.ExpectedGroupAccess.AllowedGroups = []int64{next.ID, first.ID}
	fields.AllowedGroups = false
	s.Require().NoError(s.repo.Update(s.ctx, owner, fields))
	fields.AllowedGroups = true
	s.Require().ErrorIs(s.repo.Update(s.ctx, owner, fields), domain.ErrGroupAccessChanged)
	fields.ExpectedGroupAccess.RestrictPublicGroups = true
	s.Require().NoError(s.repo.Update(s.ctx, owner, fields))
	got, err = s.repo.GetByID(s.ctx, owner.ID)
	s.Require().NoError(err)
	s.Require().True(got.RestrictPublicGroups)
	s.Require().Empty(got.AllowedGroups)
}
