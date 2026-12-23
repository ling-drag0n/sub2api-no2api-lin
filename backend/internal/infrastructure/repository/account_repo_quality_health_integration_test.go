//go:build integration

package repository

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
)

// 只替换 HTTP 上游，覆盖发题、健康处置、保存历史到下一轮筛选的真实链路。
func (s *AccountRepoSuite) newHealthProbe(id int64, status int, body string) (*appaccounts.AccountQualityMonitoringService, *testutil.QueuedHTTPUpstreamStub, *testutil.TokenCacheInvalidatorRecorder) {
	s.T().Helper()
	upstream := &testutil.QueuedHTTPUpstreamStub{Responses: []*http.Response{
		{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))},
	}}
	cfg := &config.Config{}
	cfg.RateLimit.OAuth401CooldownMinutes = 3
	cache := &testutil.TokenCacheInvalidatorRecorder{}
	health := scheduler.NewRateLimitService(s.repo, nil, cfg, nil, nil)
	health.SetTokenCacheInvalidator(cache)
	test := appaccounts.NewAccountTestService(s.repo, nil, nil, nil, nil, upstream, cfg, nil)
	test.ConfigureGatewayRuntime(nil, nil, nil, scheduler.NewQualityProbeHealth(health, s.repo))
	svc := appaccounts.NewAccountQualityMonitoringService(s.repo, NewSettingRepository(s.client), test, nil, nil, nil)
	settings := appaccounts.DefaultAccountQualitySettings()
	settings.AccountScope, settings.AccountIDs = "accounts", []int64{id}
	settings.Model, settings.Stage2Enabled = "gpt-5.4", false
	_, err := svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	return svc, upstream, cache
}

func (s *AccountRepoSuite) newProbeOAuthAccount(name string) *domain.Account {
	return mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: name, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture", "refresh_token": "refresh", "chatgpt_account_id": "same-workspace"},
	})
}

func (s *AccountRepoSuite) TestQualityProbePersistsHealthWithoutGradingFailures() {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{401, "token_revoked"},
		{402, "deactivated_workspace"},
		{429, "usage_limit_reached"},
		{529, "overloaded"},
	} {
		s.Run(tc.code, func() {
			account := s.newProbeOAuthAccount(tc.code)
			other := s.newProbeOAuthAccount(tc.code + "-other")
			body := fmt.Sprintf(`{"error":{"type":%q,"code":%q,"message":"private","resets_in_seconds":300}}`, tc.code, tc.code)
			svc, upstream, cache := s.newHealthProbe(account.ID, tc.status, body)
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().Len(state.Results, 1)
			row := state.Results[0]
			s.Require().Equal("error", row.QualityAnswerOutcome)
			s.Require().Zero(row.QualityConsecutiveFailures)
			s.Require().Empty(row.QualityAction)
			got, err := s.repo.GetByID(s.ctx, account.ID)
			s.Require().NoError(err)
			history := got.Extra[domain.AccountQualityHistoryExtraKey]
			s.Require().Len(history, 1)
			s.Require().Contains(fmt.Sprint(history), tc.code)
			s.Require().NotContains(fmt.Sprint(history)+got.ErrorMessage+row.QualityError, "private")
			switch tc.status {
			case 401, 402:
				s.Require().Equal(domain.StatusError, got.Status)
				s.Require().False(got.Schedulable)
				s.Require().Len(cache.Accounts, 1)
				s.Require().Equal(account.ID, cache.Accounts[0].ID)
			case 429:
				s.Require().True(got.IsSchedulable())
				s.Require().True(got.IsModelRateLimitedWithContext(s.ctx, "gpt-5.4"))
				s.Require().False(got.IsModelRateLimitedWithContext(s.ctx, "gpt-5.3"))
			case 529:
				s.Require().NotNil(got.OverloadUntil)
				s.Require().False(got.IsSchedulable())
			}
			peer, err := s.repo.GetByID(s.ctx, other.ID)
			s.Require().NoError(err)
			s.Require().True(peer.IsSchedulable())
			_, err = svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().Equal(1, upstream.CallCount, "异常或当前模型冷却时不重复发题")
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbe429WithoutResetOnlyCoolsTestedModel() {
	a := s.newProbeOAuthAccount("quality-model-fallback")
	svc, _, _ := s.newHealthProbe(a.ID, 429, `{"error":{"message":"slow down"}}`)
	state, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(state.Results, 1)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Nil(got.RateLimitResetAt)
	at := *state.Results[0].QualityStartedAt
	s.Require().True(got.IsModelRateLimitedAt(s.ctx, "gpt-5.4", at))
	s.Require().False(got.IsModelRateLimitedAt(s.ctx, "gpt-5.3", at))
	s.Require().False(got.IsModelRateLimitedAt(s.ctx, "gpt-5.4", time.Now().Add(time.Minute)))
}

func (s *AccountRepoSuite) TestOpenAI429KeepsLongerAccountAndModelCooldowns() {
	a := s.newProbeOAuthAccount("openai-late-429")
	later := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	earlier := later.Add(-20 * time.Minute)
	const model = "gpt-5.4"
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, a.ID, later))
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, a.ID, earlier))
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().NotNil(got.RateLimitResetAt)
	s.True(got.RateLimitResetAt.Equal(later), "较晚返回的短冷却不能覆盖整号长冷却")

	s.Require().NoError(s.repo.SetModelRateLimit(s.ctx, a.ID, model, later, domain.OpenAIModelRateLimitReason))
	got, err = s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	before, ok := got.ModelRateLimitSnapshot(model)
	s.Require().True(ok)
	for _, tc := range []struct {
		until  time.Time
		reason string
	}{
		{earlier, domain.OpenAIModelRateLimitReason},
		{earlier, scheduler.OpenAIModelFallbackReason},
		{later.Add(time.Hour), scheduler.OpenAIModelFallbackReason},
	} {
		s.Require().NoError(s.repo.SetModelRateLimit(s.ctx, a.ID, model, tc.until, tc.reason))
		got, err = s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		current, ok := got.ModelRateLimitSnapshot(model)
		s.Require().True(ok)
		s.Equal(before, current, "明确的 Retry-After 优先于较短的响应及本地兜底")
	}
	// 网关的原子延长入口也必须尊重明确的 Retry-After，即使默认兜底时间更长。
	s.Require().NoError(s.repo.SetModelRateLimitIfLater(s.ctx, a.ID, model, later.Add(time.Hour), scheduler.OpenAIModelFallbackReason))
	got, err = s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	kept, ok := got.ModelRateLimitSnapshot(model)
	s.Require().True(ok)
	s.Equal(before, kept)

	// 旧快照精确到秒，新一代即使只延长不到一秒也要生效。
	extended := later.Add(50 * time.Millisecond)
	s.Require().NoError(s.repo.SetModelRateLimit(s.ctx, a.ID, model, extended, domain.OpenAIModelRateLimitReason))
	s.Require().NoError(s.repo.SetModelRateLimit(s.ctx, a.ID, model, later, domain.OpenAIModelRateLimitReason))
	got, err = s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	updated, ok := got.ModelRateLimitSnapshot(model)
	s.Require().True(ok)
	s.Equal(extended.Format(time.RFC3339Nano), updated.RateLimitResetAt)

	// 人工解除后，新一代可以比上一代短。
	s.Require().NoError(s.repo.ClearRateLimit(s.ctx, a.ID))
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, a.ID, earlier))
	got, err = s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().NotNil(got.RateLimitResetAt)
	s.True(got.RateLimitResetAt.Equal(earlier))
}

func (s *AccountRepoSuite) TestQualityProbeTemporaryCooldownRespectsManualOwnerAndExpires() {
	a := s.newProbeOAuthAccount("quality-temporary")
	s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
	svc, upstream, cache := s.newHealthProbe(a.ID, 401, `{"error":{"code":"token_expired","message":"private"}}`)
	_, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Equal(domain.StatusActive, got.Status)
	s.Require().True(got.ManuallyPaused())
	s.Require().NotNil(got.TempUnschedulableUntil)
	s.Require().WithinDuration(time.Now().Add(3*time.Minute), *got.TempUnschedulableUntil, 5*time.Second)
	s.Require().NotContains(got.TempUnschedulableReason, "private")
	health := scheduler.NewRateLimitService(s.repo, nil, &config.Config{}, nil, NewTempUnschedCache(testRedis(s.T())))
	for range 2 { // 首次从数据库解码，再从 Redis 读取同一份详情。
		detail, err := health.GetTempUnschedStatus(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().NotNil(detail)
		s.Require().Equal(http.StatusUnauthorized, detail.StatusCode)
		s.Require().Equal(-1, detail.RuleIndex)
		s.Require().Equal(domain.TempUnschedScopeAccount, detail.Scope)
		s.Require().Equal(got.TempUnschedulableUntil.Unix(), detail.UntilUnix)
		s.Require().WithinDuration(time.Now(), time.Unix(detail.TriggeredAtUnix, 0), 5*time.Second)
		s.Require().Equal("API returned 401: token_expired", detail.ErrorMessage)
	}
	s.Require().Len(cache.Accounts, 1)
	_, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Equal(1, upstream.CallCount)
	s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetTempUnschedulableUntil(time.Now().Add(-time.Minute)).Exec(s.ctx))
	upstream.Responses = append(upstream.Responses, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"))})
	_, err = svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Equal(2, upstream.CallCount)
	got, err = s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().True(got.ManuallyPaused())
	s.Require().False(got.InSchedulingCooldown(time.Now()))
	s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 2)
}

func (s *AccountRepoSuite) TestQualityProbeUnrefreshable401RequiresReauthorization() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "quality-no-refresh", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture"},
	})
	svc, upstream, cache := s.newHealthProbe(a.ID, 401, `{"error":{"code":"token_expired","message":"private"}}`)
	for range 2 {
		_, err := svc.RunNow(s.ctx, "manual")
		s.Require().NoError(err)
	}
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Equal(domain.StatusError, got.Status)
	s.Require().False(got.Schedulable)
	s.Require().Nil(got.TempUnschedulableUntil)
	s.Require().Contains(got.ErrorMessage, "refresh_token missing")
	s.Require().NotContains(got.ErrorMessage, "private")
	s.Require().Equal(1, upstream.CallCount)
	s.Require().Len(cache.Accounts, 1)
}

func (s *AccountRepoSuite) TestOAuthCooldownReplacesOlderCachedDetails() {
	for _, source := range []string{"quality", "gateway"} {
		s.Run(source, func() {
			// 请求在途时另一个请求先写入短冷却，管理员也已打开过详情。
			a := s.newProbeOAuthAccount(source + "-cached-detail")
			health := scheduler.NewRateLimitService(s.repo, nil, &config.Config{}, nil, NewTempUnschedCache(testRedis(s.T())))
			s.Require().NoError(s.repo.SetTempUnschedulable(s.ctx, a.ID, time.Now().Add(time.Minute), `{"status_code":503}`))
			before, err := health.GetTempUnschedStatus(s.ctx, a.ID)
			s.Require().NoError(err)
			s.Require().Equal(503, before.StatusCode)
			if source == "quality" {
				scheduler.NewQualityProbeHealth(health, s.repo).HandleQualityProbeError(s.ctx, a, "gpt-5.4", protocol.NewProbeUpstreamError(401, nil, nil))
			} else {
				s.Require().True(health.HandleUpstreamError(s.ctx, a, http.StatusUnauthorized, nil, nil))
			}
			after, err := health.GetTempUnschedStatus(s.ctx, a.ID)
			s.Require().NoError(err)
			s.Require().NotNil(after)
			s.Require().Equal(401, after.StatusCode)
			s.Require().Greater(after.UntilUnix, before.UntilUnix)
			s.Require().WithinDuration(time.Now(), time.Unix(after.TriggeredAtUnix, 0), 5*time.Second)
			s.Require().Equal(-1, after.RuleIndex)
		})
	}
}

func (s *AccountRepoSuite) TestShorterRuleDoesNotReplaceOAuthCooldown() {
	a := s.newProbeOAuthAccount("quality-late-short-rule")
	health := scheduler.NewRateLimitService(s.repo, nil, &config.Config{}, nil, NewTempUnschedCache(testRedis(s.T())))
	scheduler.NewQualityProbeHealth(health, s.repo).HandleQualityProbeError(s.ctx, a, "gpt-5.4", protocol.NewProbeUpstreamError(401, nil, nil))
	// 更早发出的请求后返回 503。此时 401 已经落库，但还没有人打开详情。
	a.Credentials["temp_unschedulable_enabled"] = true
	a.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
		"error_code": 503, "keywords": []any{"busy"}, "scope": "account", "duration_minutes": 1,
	}}
	s.Require().True(health.HandleTempUnschedulable(s.ctx, a, 503, nil, []byte("busy")))
	current, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().NotNil(current.TempUnschedulableUntil)
	s.Require().Contains(current.TempUnschedulableReason, `"status_code":401`)
	detail, err := health.GetTempUnschedStatus(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().NotNil(detail)
	s.Require().Equal(401, detail.StatusCode)
	s.Require().Equal(current.TempUnschedulableUntil.Unix(), detail.UntilUnix)
}

func (s *AccountRepoSuite) TestOverloadInStatusSummaryAndFilters() {
	a := s.newProbeOAuthAccount("quality-status-overloaded")
	future := time.Now().Add(time.Hour)
	s.Require().NoError(s.repo.SetOverloaded(s.ctx, a.ID, future))
	check := func(active, temp, rateLimited, paused int64) {
		s.T().Helper()
		summary, err := s.repo.GetAccountStatusSummary(s.ctx, domain.AccountStatusSummaryFilter{Search: a.Name})
		s.Require().NoError(err)
		s.Require().Equal(domain.AccountStatusSummary{Total: 1, Active: active, TempUnschedulable: temp, RateLimited: rateLimited, Unschedulable: paused}, *summary)
		for status, want := range map[string]int64{"active": active, "temp_unschedulable": temp, "rate_limited": rateLimited, "unschedulable": paused} {
			rows, err := s.repo.ListAllWithFilters(s.ctx, "", "", status, a.Name, 0, "")
			s.Require().NoError(err)
			s.Require().Len(rows, int(want), status)
		}
	}
	check(0, 1, 0, 0)
	s.Require().NoError(s.repo.SetRateLimited(s.ctx, a.ID, future))
	check(0, 0, 1, 0)
	s.Require().NoError(s.repo.SetTempUnschedulable(s.ctx, a.ID, future, `{"status_code":401}`))
	check(0, 1, 0, 0)
	s.Require().NoError(s.client.Account.UpdateOneID(a.ID).ClearTempUnschedulableUntil().ClearRateLimitResetAt().SetSchedulable(false).Exec(s.ctx))
	check(0, 1, 0, 0)
	s.Require().NoError(s.repo.SetOverloaded(s.ctx, a.ID, time.Now().Add(-time.Minute)))
	check(0, 0, 0, 1)
}

func (s *AccountRepoSuite) TestQualityProbeIgnoresSupersededOAuthResponse() {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"revoked", 401, `{"error":{"code":"token_revoked"}}`},
		{"expired", 401, `{"error":{"code":"token_expired"}}`},
		{"deactivated", 402, `{"error":{"code":"deactivated_workspace"}}`},
		{"rate_limit", 429, `{"error":{"message":"slow down"}}`},
		{"model_limit", 429, `{"error":{"type":"usage_limit_reached","plan_type":"team","resets_in_seconds":300}}`},
		{"overload", 529, `{"error":{"code":"overloaded"}}`},
		{"temporary", 503, `{"error":{"message":"busy"}}`},
		{"wrong", 200, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"3\"}\n\ndata: {\"type\":\"response.completed\"}\n\n"},
	} {
		s.Run(tc.name, func() {
			a := s.newProbeOAuthAccount("quality-reauth-" + tc.name)
			if tc.status == 503 {
				a.Credentials["temp_unschedulable_enabled"] = true
				a.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
					"error_code": 503, "keywords": []any{"busy"}, "scope": "account", "duration_minutes": 3,
				}}
				s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetCredentials(a.Credentials).Exec(s.ctx))
			}
			svc, upstream, cache := s.newHealthProbe(a.ID, tc.status, tc.body)
			upstream.Responses[0].Header.Set("x-codex-primary-used-percent", "88")
			upstream.Responses[0].Header.Set("x-codex-primary-window-minutes", "10080")
			var rotateErr error
			upstream.OnCall = func(*http.Request, *testutil.QueuedHTTPUpstreamStub) {
				rotateErr = s.client.Account.UpdateOneID(a.ID).SetCredentials(map[string]any{"access_token": "replacement", "plan_type": "plus"}).Exec(s.ctx)
			}
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().NoError(rotateErr)
			s.Require().Equal(1, upstream.CallCount)
			s.Require().Len(state.Results, 1)
			s.Require().Equal("skipped", state.Results[0].QualityPhase)
			s.Require().Zero(state.Summary.Inspected)
			got, err := s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			s.Require().Equal("replacement", got.GetCredential("access_token"))
			s.Require().Equal("plus", got.GetCredential("plan_type"))
			s.Require().True(got.IsSchedulable())
			s.Require().NotContains(got.Extra, domain.AccountQualityHistoryExtraKey)
			s.Require().NotContains(got.Extra, "codex_7d_used_percent")
			s.Require().NotContains(got.Extra, domain.ModelRateLimitsKey)
			s.Require().Empty(cache.Accounts)
			export, err := svc.ListDegradedQualityAccounts(s.ctx)
			s.Require().NoError(err)
			for _, item := range export.Items {
				s.Require().NotEqual(a.ID, item.AccountID)
			}
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeUsageFollowsCurrentAccountAndSnapshot() {
	proxy := mustCreateProxy(s.T(), s.client, &domain.Proxy{Name: "quality-usage"})
	for _, scenario := range []string{"same_proxy", "changed_proxy", "newer_snapshot", "same_second"} {
		s.Run(scenario, func() {
			a := s.newProbeOAuthAccount("quality-usage-" + scenario)
			s.Require().NoError(s.client.Account.UpdateOneID(a.ID).SetProxyID(proxy.ID).Exec(s.ctx))
			stamp := time.Now().UTC().Format(time.RFC3339)
			if scenario == "same_second" {
				s.Require().NoError(s.repo.UpdateExtra(s.ctx, a.ID, map[string]any{
					"codex_usage_updated_at": stamp, "codex_7d_used_percent": 81,
				}))
			}
			svc, upstream, _ := s.newHealthProbe(a.ID, 200, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
			upstream.Responses[0].Header.Set("x-codex-primary-used-percent", "88")
			upstream.Responses[0].Header.Set("x-codex-primary-window-minutes", "10080")
			var updateErr error
			upstream.OnCall = func(*http.Request, *testutil.QueuedHTTPUpstreamStub) {
				switch scenario {
				case "changed_proxy":
					updateErr = s.client.Account.UpdateOneID(a.ID).ClearProxyID().Exec(s.ctx)
				case "newer_snapshot", "same_second":
					updateErr = s.repo.UpdateExtra(s.ctx, a.ID, map[string]any{
						"codex_usage_updated_at": stamp,
						"codex_7d_used_percent":  93,
					})
				}
			}
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().NoError(updateErr)
			s.Require().Equal(1, upstream.CallCount)
			got, err := s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			if scenario == "changed_proxy" {
				s.Require().Equal("skipped", state.Results[0].QualityPhase)
				s.Require().NotContains(got.Extra, domain.AccountQualityHistoryExtraKey)
				s.Require().NotContains(got.Extra, "codex_7d_used_percent")
				return
			}
			s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 1)
			if scenario == "newer_snapshot" || scenario == "same_second" {
				s.Require().EqualValues(93, got.Extra["codex_7d_used_percent"])
				s.Require().NotContains(got.Extra, "codex_primary_used_percent")
			} else {
				s.Require().EqualValues(88, got.Extra["codex_7d_used_percent"])
			}
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeIdentityChangePreventsThresholdAction() {
	for _, action := range []string{"pause", "manual_resume", "switch_group"} {
		s.Run(action, func() {
			a := s.newProbeOAuthAccount("quality-identity-" + action)
			mode := "auto_pause"
			var target *int64
			if action == "switch_group" {
				mode = action
				g := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "quality-identity-target", Platform: domain.PlatformOpenAI})
				target = &g.ID
			}
			svc, probe := s.newQualityProbeForAccount(a.ID, mode, target)
			if action == "manual_resume" {
				s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
				settings, err := svc.GetSettings(s.ctx)
				s.Require().NoError(err)
				settings.AutoResumeManual = true
				_, err = svc.UpdateSettings(s.ctx, &settings)
				s.Require().NoError(err)
				probe.text = "4"
			}
			_, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			probe.beforeAnswer = func() error {
				return s.client.Account.UpdateOneID(a.ID).SetCredentials(map[string]any{"access_token": "new"}).Exec(s.ctx)
			}
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().NoError(probe.hookErr)
			s.Require().Equal("skipped", state.Results[0].QualityPhase)
			s.Require().Empty(state.Results[0].QualityAction)
			got, err := s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			s.Require().Equal(action != "manual_resume", got.Schedulable)
			s.Require().Empty(got.GroupIDs)
			s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 1)
		})
	}
}

func (s *AccountRepoSuite) TestQualityProbeCooldownHonorsGlobalSettingAndProxy() {
	a := s.newProbeOAuthAccount("quality-proxy")
	until := time.Now().Add(time.Minute)
	other := int64(9)
	change := scheduler.QualityProbeCooldown{Kind: scheduler.ProbeOAuth401, Until: until, Reason: "401"}
	a.ProxyID = &other
	applied, err := s.repo.SetQualityProbeCooldown(s.ctx, a, change)
	s.Require().NoError(err)
	s.Require().False(applied)
	s.Require().NoError(NewSettingRepository(s.client).Set(s.ctx, domain.SettingKeyGlobalTempUnschedulableEnabled, "false"))
	a.ProxyID = nil
	applied, err = s.repo.SetQualityProbeCooldown(s.ctx, a, change)
	s.Require().NoError(err)
	s.Require().False(applied)
}

func (s *AccountRepoSuite) TestQualityProbeHistoryOnlyDoesNotSeedNextRound() {
	a := s.newProbeOAuthAccount("quality-history-only")
	svc, probe := s.newQualityProbeForAccount(a.ID, "auto_pause", nil)
	probe.beforeAnswer = func() error {
		return s.repo.SetOverloaded(s.ctx, a.ID, time.Now().Add(time.Hour))
	}
	first, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().NoError(probe.hookErr)
	s.Require().Len(first.Results, 1)
	s.Require().Equal("wrong", first.Results[0].QualityAnswerOutcome)
	s.Require().Zero(first.Results[0].QualityConsecutiveFailures)

	s.Require().NoError(s.repo.ClearRateLimit(s.ctx, a.ID))
	probe.text = "4"
	second, err := svc.RunNow(s.ctx, "manual")
	s.Require().NoError(err)
	s.Require().Len(second.Results, 1)
	s.Require().Equal("healthy", second.Results[0].QualityStatus)
	s.Require().Equal(1, second.Results[0].QualityConsecutivePasses)
	got, err := s.repo.GetByID(s.ctx, a.ID)
	s.Require().NoError(err)
	s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 2)
	s.Require().Equal("healthy", got.Extra["account_quality_status"])
}

func (s *AccountRepoSuite) TestQualityProbeInFlightCooldownWinsOverResumeAndRouting() {
	target := mustCreateGroup(s.T(), s.client, &domain.Group{Name: "cooling-target", Platform: domain.PlatformOpenAI})
	for _, tc := range []struct {
		mode, requested, limitedModel string
	}{
		{"auto_pause", "gpt-5.4", ""}, {"switch_group", "gpt-5.4", ""},
		{"auto_pause", "gpt-5.4", "gpt-5.4"}, {"switch_group", "gpt-5.4", "gpt-5.4"},
		{"auto_pause", "gpt-5.4-high", "gpt-5.4"}, {"switch_group", "gpt-5.4-high", "gpt-5.4"},
		{"auto_pause", "gpt-5.4", "gpt-5.3"}, {"switch_group", "gpt-5.4", "gpt-5.3"},
	} {
		s.Run(tc.mode+"/"+tc.requested+"/"+tc.limitedModel, func() {
			a := s.newProbeOAuthAccount("quality-cooldown-" + tc.mode + "-" + tc.limitedModel)
			var groupID *int64
			if tc.mode == "auto_pause" {
				s.Require().NoError(appaccounts.SetAccountSchedulableManually(s.ctx, s.repo, a.ID, false))
			} else {
				groupID = &target.ID
			}
			svc, probe := s.newQualityProbeForAccount(a.ID, tc.mode, groupID)
			settings, err := svc.GetSettings(s.ctx)
			s.Require().NoError(err)
			settings.Model = tc.requested
			if tc.mode == "auto_pause" {
				settings.AutoResumeManual = true
				probe.text = "4"
			}
			_, err = svc.UpdateSettings(s.ctx, &settings)
			s.Require().NoError(err)
			_, err = svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			probe.beforeAnswer = func() error {
				if tc.limitedModel != "" {
					return s.repo.SetModelRateLimit(s.ctx, a.ID, tc.limitedModel, time.Now().Add(time.Hour))
				}
				return s.repo.SetOverloaded(s.ctx, a.ID, time.Now().Add(time.Hour))
			}
			state, err := svc.RunNow(s.ctx, "manual")
			s.Require().NoError(err)
			s.Require().Nil(probe.beforeAnswer)
			s.Require().NoError(probe.hookErr)
			got, err := s.repo.GetByID(s.ctx, a.ID)
			s.Require().NoError(err)
			s.Require().Len(got.Extra[domain.AccountQualityHistoryExtraKey], 2)
			blocked := got.InSchedulingCooldown(time.Now()) || got.IsModelRateLimitedWithContext(s.ctx, settings.Model)
			s.Require().Equal(tc.limitedModel != "gpt-5.3", blocked)
			s.Require().Len(state.Results, 1)
			row := state.Results[0]
			s.Require().EqualValues(got.Extra["account_quality_consecutive_failures"], row.QualityConsecutiveFailures)
			s.Require().EqualValues(got.Extra["account_quality_consecutive_passes"], row.QualityConsecutivePasses)
			s.Require().Equal(tc.mode == "auto_pause" && blocked, got.ManuallyPaused())
			if tc.mode == "switch_group" && !blocked {
				s.Require().Equal([]int64{target.ID}, got.GroupIDs)
			} else {
				s.Require().Empty(got.GroupIDs)
			}
		})
	}
}
