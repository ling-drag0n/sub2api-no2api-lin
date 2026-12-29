//go:build integration

package repository

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *APIKeyRepoSuite) mustCreateReplacementGroup(name string) int64 {
	s.T().Helper()
	g, err := s.client.Group.Create().SetName(name).SetStatus(domain.StatusActive).
		SetIsExclusive(true).SetPlatform(domain.PlatformOpenAI).
		SetSubscriptionType(domain.SubscriptionTypeStandard).Save(s.ctx)
	s.Require().NoError(err)
	return g.ID
}

func (s *APIKeyRepoSuite) TestUpdateGroupIDByUserAndGroup_PreservesOrderAndCeilings() {
	user := s.mustCreateUser("replace-groups@test.com")
	other := s.mustCreateUser("replace-other@test.com")
	old := s.mustCreateReplacementGroup("replace-old")
	target := s.mustCreateReplacementGroup("replace-target")
	fallback := s.mustCreateReplacementGroup("replace-fallback")
	s.Require().NoError(s.client.Group.UpdateOneID(old).SetStatus(domain.StatusDisabled).Exec(s.ctx))

	type binding = domain.APIKeyGroupBinding
	low, high, otherLimit := 1.5, 2.5, 3.5
	keep := binding{GroupID: fallback, MaxRateMultiplier: &otherLimit}
	replaced := binding{GroupID: target, MaxRateMultiplier: &low}
	cases := []struct {
		name    string
		primary int64
		before  []binding
		after   []binding
	}{
		{"old-first", old, []binding{{GroupID: old}, keep, replaced}, []binding{replaced, keep}},
		{"target-first", target, []binding{{GroupID: target, MaxRateMultiplier: &high}, keep, {GroupID: old, MaxRateMultiplier: &low}}, []binding{replaced, keep}},
		{"first-stricter", old, []binding{{GroupID: old, MaxRateMultiplier: &low}, {GroupID: target, MaxRateMultiplier: &high}}, []binding{replaced}},
		{"fallback-only", fallback, []binding{keep, {GroupID: old, MaxRateMultiplier: &low}}, []binding{keep, replaced}},
		{"legacy", old, []binding{}, []binding{{GroupID: target}}},
	}
	ids := make([]int64, len(cases))
	for i, tc := range cases {
		key, err := s.client.APIKey.Create().SetUserID(user.ID).SetKey("sk-replace-" + tc.name).
			SetName(tc.name).SetGroupID(tc.primary).SetGroupBindings(tc.before).Save(s.ctx)
		s.Require().NoError(err, tc.name)
		ids[i] = key.ID
	}
	otherKey := s.mustCreateApiKey(other.ID, "sk-replace-other", "other", &old)
	deleted := s.mustCreateApiKey(user.ID, "sk-replace-deleted", "deleted", &old)
	s.Require().NoError(s.repo.Delete(s.ctx, deleted.ID))

	count, err := s.repo.UpdateGroupIDByUserAndGroup(s.ctx, user.ID, old, target)
	s.Require().NoError(err)
	s.Require().Equal(int64(len(cases)), count)
	for i, tc := range cases {
		key, err := s.client.APIKey.Get(s.ctx, ids[i])
		s.Require().NoError(err, tc.name)
		s.Require().Equal(&tc.after[0].GroupID, key.GroupID, tc.name)
		s.Require().Equal(tc.after, key.GroupBindings, tc.name)
	}
	untouched, err := s.client.APIKey.Get(s.ctx, otherKey.ID)
	s.Require().NoError(err)
	s.Require().Equal(&old, untouched.GroupID)
	count, err = s.repo.UpdateGroupIDByUserAndGroup(s.ctx, user.ID, old, target)
	s.Require().NoError(err)
	s.Require().Zero(count)
}

func (s *APIKeyRepoSuite) TestUpdateGroupIDByUserAndGroup_RejectsEntireBatch() {
	user := s.mustCreateUser("replace-invalid@test.com")
	old := s.mustCreateReplacementGroup("replace-invalid-old")
	target := s.mustCreateReplacementGroup("replace-invalid-target")
	cross := s.mustCreateReplacementGroup("replace-cross")
	sub := s.mustCreateReplacementGroup("replace-sub")
	s.Require().NoError(s.client.Group.UpdateOneID(cross).SetPlatform(domain.PlatformAnthropic).Exec(s.ctx))
	s.Require().NoError(s.client.Group.UpdateOneID(sub).SetSubscriptionType(domain.SubscriptionTypeSubscription).Exec(s.ctx))

	// 复用外部事务时，后续 Key 校验失败也不能让前一个合法 Key 被部分迁移。
	valid := s.mustCreateApiKey(user.ID, "sk-replace-valid", "valid", &old)
	invalid := s.mustCreateApiKey(user.ID, "sk-replace-invalid", "invalid", &old)
	zero := 0.0
	type binding = domain.APIKeyGroupBinding
	for _, tc := range []struct {
		name     string
		primary  *int64
		bindings []binding
		wantErr  error
	}{
		{"cross-platform", &old, []binding{{GroupID: old}, {GroupID: cross}}, domain.ErrAPIKeyGroupBindingsInvalid},
		{"subscription", &old, []binding{{GroupID: old}, {GroupID: sub}}, domain.ErrAPIKeyGroupBindingsInvalid},
		{"missing", &old, []binding{{GroupID: old}, {GroupID: 1 << 60}}, domain.ErrGroupNotFound},
		{"invalid-limit", &old, []binding{{GroupID: old, MaxRateMultiplier: &zero}}, domain.ErrAPIKeyGroupBindingsInvalid},
		{"primary-conflict", &target, []binding{{GroupID: old}}, domain.ErrAPIKeyGroupBindingsInvalid},
		{"unbound", nil, []binding{{GroupID: old}}, domain.ErrAPIKeyGroupBindingsInvalid},
	} {
		update := s.client.APIKey.UpdateOneID(invalid.ID).SetGroupBindings(tc.bindings)
		if tc.primary == nil {
			update.ClearGroupID()
		} else {
			update.SetGroupID(*tc.primary)
		}
		s.Require().NoError(update.Exec(s.ctx), tc.name)
		count, err := s.repo.UpdateGroupIDByUserAndGroup(s.ctx, user.ID, old, target)
		s.Require().ErrorIs(err, tc.wantErr, tc.name)
		s.Require().Zero(count, tc.name)
		first, err := s.client.APIKey.Get(s.ctx, valid.ID)
		s.Require().NoError(err)
		s.Require().Equal(&old, first.GroupID, tc.name)
		s.Require().Equal([]binding{{GroupID: old}}, first.GroupBindings, tc.name)
		last, err := s.client.APIKey.Get(s.ctx, invalid.ID)
		s.Require().NoError(err)
		s.Require().Equal(tc.primary, last.GroupID, tc.name)
		s.Require().Equal(tc.bindings, last.GroupBindings, tc.name)
	}
}

func (s *APIKeyRepoSuite) TestUpdateGroupIDByUserAndGroup_RejectsInvalidGroupsWithoutKeys() {
	user := s.mustCreateUser("replace-empty@test.com")
	old := s.mustCreateReplacementGroup("replace-empty-old")
	target := s.mustCreateReplacementGroup("replace-empty-target")
	public := s.mustCreateGroup("replace-empty-public")
	s.Require().NoError(s.client.Group.UpdateOneID(public.ID).SetPlatform(domain.PlatformOpenAI).Exec(s.ctx))
	check := func(from, to int64, want error) {
		s.T().Helper()
		count, err := s.repo.UpdateGroupIDByUserAndGroup(s.ctx, user.ID, from, to)
		s.Require().ErrorIs(err, want)
		s.Require().Zero(count)
	}
	check(old, old, domain.ErrAPIKeyGroupBindingsInvalid)
	check(0, target, domain.ErrAPIKeyGroupBindingsInvalid)
	check(old, -1, domain.ErrAPIKeyGroupBindingsInvalid)
	check(old, 1<<60, domain.ErrGroupNotFound)
	check(public.ID, target, domain.ErrAPIKeyGroupBindingsInvalid)
	check(old, public.ID, domain.ErrAPIKeyGroupBindingsInvalid)
	s.Require().NoError(s.client.Group.UpdateOneID(target).SetStatus(domain.StatusDisabled).Exec(s.ctx))
	check(old, target, domain.ErrAPIKeyGroupBindingsInvalid)
	s.Require().NoError(s.client.Group.UpdateOneID(target).SetStatus(domain.StatusActive).SetPlatform(domain.PlatformAnthropic).Exec(s.ctx))
	check(old, target, domain.ErrAPIKeyGroupBindingsInvalid)
	s.Require().NoError(s.client.Group.UpdateOneID(target).SetPlatform(domain.PlatformOpenAI).SetSubscriptionType(domain.SubscriptionTypeSubscription).Exec(s.ctx))
	check(old, target, domain.ErrAPIKeyGroupBindingsInvalid)
	check(target, old, domain.ErrAPIKeyGroupBindingsInvalid)
}
