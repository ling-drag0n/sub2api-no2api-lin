//go:build integration

package repository

import (
	"context"
	"maps"
	"slices"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

func (s *AccountRepoSuite) TestCodexUsageFollowsCredentialOwner() {
	used, short, long, reset := 93.0, 300, 10080, 7200
	observed := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent: &used, PrimaryResetAfterSeconds: &reset, PrimaryWindowMinutes: &short,
		SecondaryUsedPercent: &used, SecondaryResetAfterSeconds: &reset, SecondaryWindowMinutes: &long,
		PrimaryOverSecondaryPercent: &used,
	}, time.Now())
	observed["codex_rate_limit_snapshot"] = map[string]any{"fetched_at": 123}
	observed["codex_reset_credit_snapshot"] = map[string]any{"available_count": 2}
	observed["codex_credits_snapshot"] = map[string]any{"balance": 12}
	s.Require().ElementsMatch(openaiupstream.CodexUsageExtraKeys(), slices.Collect(maps.Keys(observed)))
	s.Require().False(shouldEnqueueSchedulerOutboxForExtraUpdates(observed))

	for _, change := range []string{"workspace", "user", "legacy_org", "token_refresh", "credentials", "rotation", "same_rotation"} {
		s.Run(change, func() {
			credentials := map[string]any{"chatgpt_account_id": "ws-a", "chatgpt_user_id": "u-a", "access_token": "initial"}
			if change == "legacy_org" {
				delete(credentials, "chatgpt_account_id")
				credentials["organization_id"] = "ws-a"
			}
			extra := maps.Clone(observed)
			extra["auto_reset_credit_enabled"] = true
			extra["account_quality_consecutive_passes"] = 3
			extra["quota_used"] = 42
			parent := mustCreateAccount(s.T(), s.client, &domain.Account{
				Name: "quota-owner-" + change, Platform: domain.PlatformOpenAI, Credentials: credentials, Extra: extra,
			})
			shadow := mustCreateAccount(s.T(), s.client, &domain.Account{
				Name: "quota-shadow-" + change, Platform: domain.PlatformOpenAI, ParentAccountID: &parent.ID,
				QuotaDimension: domain.QuotaDimensionSpark, Extra: maps.Clone(extra),
			})
			next := maps.Clone(credentials)
			next["access_token"] = "refreshed"
			switch change {
			case "user", "rotation":
				next["chatgpt_user_id"] = "u-b"
			case "legacy_org":
				next["organization_id"] = "ws-b"
			case "workspace", "credentials":
				next["chatgpt_account_id"] = "ws-b"
			}
			switch change {
			case "credentials":
				s.Require().NoError(s.repo.UpdateCredentials(s.ctx, parent.ID, next))
			case "rotation", "same_rotation":
				applied, err := s.repo.UpdateOpenAIOAuthCredentialsIfUnchanged(s.ctx, parent.ID, map[string]any{}, nil, next)
				s.Require().NoError(err)
				s.Require().False(applied)
				unchanged, err := s.repo.GetByID(s.ctx, shadow.ID)
				s.Require().NoError(err)
				s.Require().Contains(unchanged.Extra, "codex_rate_limit_snapshot")
				applied, err = s.repo.UpdateOpenAIOAuthCredentialsIfUnchanged(s.ctx, parent.ID, credentials, nil, next)
				s.Require().NoError(err)
				s.Require().True(applied)
			default:
				// 编辑页打开后已有更新的观测；令牌轮换与换代理不应覆盖它。
				proxy := mustCreateProxy(s.T(), s.client, &domain.Proxy{Name: "new-route-" + change})
				s.Require().NoError(s.repo.UpdateExtra(s.ctx, parent.ID, map[string]any{"codex_5h_used_percent": 97}))
				parent.Credentials, parent.ProxyID = next, &proxy.ID
				s.Require().NoError(s.repo.Update(s.ctx, parent))
			}
			for _, id := range []int64{parent.ID, shadow.ID} {
				got, err := s.repo.GetByID(s.ctx, id)
				s.Require().NoError(err)
				s.Require().Equal(true, got.Extra["auto_reset_credit_enabled"])
				s.Require().EqualValues(3, got.Extra["account_quality_consecutive_passes"])
				s.Require().EqualValues(42, got.Extra["quota_used"])
				if change == "token_refresh" || change == "same_rotation" {
					s.Require().Contains(got.Extra, "codex_rate_limit_snapshot")
					if change == "token_refresh" && id == parent.ID {
						s.Require().EqualValues(97, got.Extra["codex_5h_used_percent"])
					} else {
						s.Require().EqualValues(93, got.Extra["codex_5h_used_percent"])
					}
					continue
				}
				for key := range observed {
					s.Require().NotContains(got.Extra, key, "account %d", id)
				}
			}
		})
	}
}

func (s *AccountRepoSuite) TestCodexUsageRejectsLatePushAfterReauthorization() {
	parent := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "usage-push-owner", Platform: domain.PlatformOpenAI,
		Credentials: map[string]any{"organization_id": "ws-a", "chatgpt_user_id": "u-a"},
	})
	shadow := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "usage-push-shadow", Platform: domain.PlatformOpenAI, ParentAccountID: &parent.ID,
		QuotaDimension: domain.QuotaDimensionSpark,
	})
	write := func(id, owner int64, workspace, user string, percent int, want bool) {
		s.T().Helper()
		target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: id, OwnerID: owner, Workspace: workspace, User: user}
		applied, err := s.repo.SaveOpenAIUsageSnapshot(s.ctx, target, map[string]any{"codex_5h_used_percent": percent})
		s.Require().NoError(err)
		s.Require().Equal(want, applied)
	}
	for _, id := range []int64{parent.ID, shadow.ID} {
		write(id, parent.ID, "ws-a", "u-a", 93, true)
	}
	parent.Credentials = map[string]any{"chatgpt_account_id": "ws-b", "chatgpt_user_id": "u-b"}
	s.Require().NoError(s.repo.Update(s.ctx, parent))
	for _, id := range []int64{parent.ID, shadow.ID} {
		write(id, parent.ID, "ws-b", "u-b", 10, true)
		write(id, parent.ID, "ws-a", "u-b", 93, false)
		write(id, parent.ID, "ws-b", "u-a", 93, false)
		got, err := s.repo.GetByID(s.ctx, id)
		s.Require().NoError(err)
		s.Require().EqualValues(10, got.Extra["codex_5h_used_percent"])
	}
	write(shadow.ID, shadow.ID, "ws-b", "u-b", 93, false)
	s.Require().NoError(s.client.Account.UpdateOneID(parent.ID).SetStatus(domain.StatusDisabled).Exec(s.ctx))
	write(shadow.ID, parent.ID, "ws-b", "u-b", 93, false)
}

func (s *AccountRepoSuite) TestCodexUsageOlderQueryDoesNotReplaceFreshWindows() {
	a := s.newProbeOAuthAccount("usage-ordered")
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: a.ID, OwnerID: a.ID, Workspace: "same-workspace"}
	for _, at := range []int64{102, 101} {
		applied, err := s.repo.SaveOpenAIUsageSnapshot(s.ctx, target, map[string]any{
			"codex_rate_limit_snapshot": map[string]any{"fetched_at": at},
			"codex_5h_used_percent":     at - 100,
		})
		s.Require().NoError(err)
		s.True(applied, "过时帧不代表持证主体被换掉")
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.EqualValues(102, got.Extra["codex_rate_limit_snapshot"].(map[string]any)["fetched_at"])
	s.EqualValues(2, got.Extra["codex_5h_used_percent"])
}

func (s *AccountRepoSuite) TestCodexUsagePartialSamplesAreOrderedPerWindow() {
	a := s.newProbeOAuthAccount("usage-partial")
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: a.ID, OwnerID: a.ID, Workspace: "same-workspace"}
	at := time.Now().UTC().Truncate(time.Second)
	short, long, zero, full, reset := 300, 10080, 0.0, 100.0, 3600
	header := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent: &zero, PrimaryWindowMinutes: &short, PrimaryResetAfterSeconds: &reset,
	}, at)
	s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, header))
	applied, err := s.repo.SaveOpenAIUsageSnapshot(s.ctx, target, map[string]any{
		"codex_rate_limit_snapshot": map[string]any{"fetched_at": at.Unix()},
		"codex_credits_snapshot":    map[string]any{"fetched_at": at.Unix(), "balance": 12},
	})
	s.Require().NoError(err)
	s.Require().True(applied)
	older := at.Add(-time.Minute)
	frame := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent: &full, PrimaryWindowMinutes: &short, PrimaryResetAfterSeconds: &reset,
		SecondaryUsedPercent: &full, SecondaryWindowMinutes: &long, SecondaryResetAfterSeconds: &reset,
	}, older)
	frame["codex_rate_limit_snapshot"] = map[string]any{"fetched_at": older.Unix()}
	frame["codex_credits_snapshot"] = map[string]any{"fetched_at": older.Unix(), "balance": 70}
	applied, err = s.repo.SaveOpenAIUsageSnapshot(s.ctx, target, frame)
	s.Require().NoError(err)
	s.True(applied)
	late := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent: &zero, PrimaryWindowMinutes: &long,
	}, older.Add(-time.Minute))
	s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, late))
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.EqualValues(0, got.Extra["codex_5h_used_percent"])
	s.EqualValues(100, got.Extra["codex_7d_used_percent"])
	s.EqualValues(at.Unix(), got.Extra["codex_rate_limit_snapshot"].(map[string]any)["fetched_at"])
	s.EqualValues(12, got.Extra["codex_credits_snapshot"].(map[string]any)["balance"])
	s.Equal(at.Format(time.RFC3339), got.Extra["codex_5h_observed_at"])
	s.Equal(older.Format(time.RFC3339), got.Extra["codex_7d_observed_at"])
	s.Equal(at.Format(time.RFC3339), got.Extra["codex_usage_updated_at"])
}

func (s *AccountRepoSuite) TestCodexUsageRejectsOlderHeaderInSameSecond() {
	a := s.newProbeOAuthAccount("usage-same-second")
	at := time.Now().UTC().Truncate(time.Second)
	write := func(percent float64, offset time.Duration) {
		minutes := 300
		updates := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
			PrimaryUsedPercent: &percent, PrimaryWindowMinutes: &minutes,
			UpdatedAt: at.Add(offset).Format(time.RFC3339Nano),
		}, at)
		s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, updates))
	}
	write(10, 700*time.Millisecond)
	write(100, 200*time.Millisecond)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.EqualValues(10, got.Extra["codex_5h_used_percent"])
}

func (s *AccountRepoSuite) TestCodexUsageHeadersAfterRebindKeepManualPause() {
	a := s.newProbeOAuthAccount("usage-rebind-headers")
	old := gatewayprotocol.NewOpenAIUsageSnapshotTarget(a.ID, a)
	a.Credentials = map[string]any{"chatgpt_account_id": "new-workspace", "chatgpt_user_id": "new-user"}
	s.Require().NoError(s.repo.UpdateCredentials(s.ctx, a.ID, a.Credentials))
	s.Require().NoError(s.repo.SetSchedulable(s.ctx, a.ID, false))
	write := func(target gatewayprotocol.OpenAIUsageSnapshotTarget, percent float64) {
		minutes := 300
		updates := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
			PrimaryUsedPercent: &percent, PrimaryWindowMinutes: &minutes,
		}, time.Now())
		s.Require().NoError(gatewayprotocol.SaveCodexUsageObservation(s.ctx, s.repo, target, updates))
	}
	write(gatewayprotocol.NewOpenAIUsageSnapshotTarget(a.ID, a), 10)
	write(old, 100)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.EqualValues(10, got.Extra["codex_5h_used_percent"])
	s.False(got.Schedulable)
}

func (s *AccountRepoSuite) TestCodexUsageLateHTTPKeepsNewerSnapshotAndCompletesOtherWindow() {
	a := s.newProbeOAuthAccount("usage-late-http")
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: a.ID, OwnerID: a.ID, Workspace: "same-workspace"}
	at := time.Now().UTC().Truncate(time.Second)
	for _, ms := range []int{800, 200} {
		observed := at.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano)
		data := map[string]any{
			"codex_usage_updated_at":    observed,
			"codex_5h_observed_at":      observed,
			"codex_5h_used_percent":     10,
			"codex_rate_limit_snapshot": map[string]any{"fetched_at": at.Unix(), "observed_at": observed},
		}
		if ms == 200 {
			data["codex_5h_used_percent"] = 100
			data["codex_7d_used_percent"] = 81
			data["codex_7d_observed_at"] = observed
		}
		ok, err := s.repo.SaveOpenAIUsageSnapshot(s.ctx, target, data)
		s.Require().NoError(err)
		s.Require().True(ok)
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.EqualValues(10, got.Extra["codex_5h_used_percent"])
	s.EqualValues(81, got.Extra["codex_7d_used_percent"])
	s.Equal(at.Add(800*time.Millisecond).Format(time.RFC3339Nano), got.Extra["codex_rate_limit_snapshot"].(map[string]any)["observed_at"])
}

func (s *AccountRepoSuite) TestCodexUsageOldRelativeWindowKeepsOriginalTime() {
	a := s.newProbeOAuthAccount("legacy-relative")
	old := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, map[string]any{
		"codex_7d_used_percent": 100, "codex_7d_reset_after_seconds": 120, "codex_usage_updated_at": old,
	}))
	used, minutes := 3.0, 300
	header := gatewayprotocol.BuildCodexUsageExtraUpdates(&gatewayprotocol.OpenAICodexUsageSnapshot{
		PrimaryUsedPercent: &used, PrimaryWindowMinutes: &minutes,
	}, time.Now())
	s.NotContains(header, "codex_7d_observed_at")
	s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, header))
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Equal(old, got.Extra["codex_7d_observed_at"])
	s.True(gatewayprotocol.OpenAIQuotaWindowReset(got.Extra, "7d", time.Now()))
}

func (s *AccountRepoSuite) TestInspectionPausePreservesConcurrentManualPause() {
	manual := s.newProbeOAuthAccount("inspection-manual")
	health := s.newProbeOAuthAccount("inspection-health")
	off := false
	_, err := s.repo.BulkUpdate(s.ctx, []int64{manual.ID}, domain.AccountBulkUpdate{Schedulable: &off, ManualPause: true})
	s.Require().NoError(err)
	n, err := s.repo.BulkUpdate(s.ctx, []int64{manual.ID, health.ID}, domain.AccountBulkUpdate{Schedulable: &off, InspectionPause: true})
	s.Require().NoError(err)
	s.EqualValues(1, n)
	got, err := s.repo.GetByID(s.ctx, manual.ID)
	s.Require().NoError(err)
	s.True(got.ManuallyPaused())
	got, err = s.repo.GetByID(s.ctx, health.ID)
	s.Require().NoError(err)
	s.False(got.Schedulable)
	s.Equal(domain.AccountAutoEnableSourceInspection, got.Extra[domain.AccountAutoEnableSourceExtraKey])
	s.NotEmpty(got.SchedulingDisabledReason())
}

func (s *AccountRepoSuite) TestCodexUsageShadowWaitsForOwnerReauthorization() {
	client := testEntClient(s.T())
	parent := mustCreateAccount(s.T(), client, &domain.Account{
		Name: "usage-lock-owner", Platform: domain.PlatformOpenAI,
		Credentials: map[string]any{"chatgpt_account_id": "shared", "chatgpt_user_id": "old"},
	})
	shadow := mustCreateAccount(s.T(), client, &domain.Account{
		Name: "usage-lock-shadow", Platform: domain.PlatformOpenAI, ParentAccountID: &parent.ID,
		QuotaDimension: domain.QuotaDimensionSpark,
	})
	s.T().Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE account_id IN ($1, $2)", parent.ID, shadow.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id IN ($1, $2)", parent.ID, shadow.ID)
	})
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	tx := testEntTx(s.T())
	var pid int
	s.Require().NoError(scanSingleRow(ctx, tx, "SELECT pg_backend_pid()", nil, &pid))
	// 切换到只有工作区的导入记录。旧流不能因为新用户 ID 为空就重新匹配。
	parent.Credentials = map[string]any{"chatgpt_account_id": "shared"}
	s.Require().NoError(repo.Update(dbent.NewTxContext(ctx, tx), parent))
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: shadow.ID, OwnerID: parent.ID, Workspace: "shared", User: "old"}
	done := make(chan struct{})
	var saved bool
	var writeErr error
	go func() {
		defer close(done)
		saved, writeErr = repo.SaveOpenAIUsageSnapshot(ctx, target, map[string]any{"codex_5h_used_percent": 93})
	}()
	blocked := waitForBlockingPID(ctx, integrationDB, pid)
	s.Require().NoError(tx.Commit())
	<-done
	s.Require().NoError(blocked)
	s.Require().NoError(writeErr)
	s.Require().False(saved)
	target.User = ""
	saved, writeErr = repo.SaveOpenAIUsageSnapshot(ctx, target, map[string]any{"codex_5h_used_percent": 10})
	s.Require().NoError(writeErr)
	s.Require().True(saved)
}
