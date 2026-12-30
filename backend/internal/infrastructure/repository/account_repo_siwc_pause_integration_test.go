//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func (s *AccountRepoSuite) TestQualityProbeSIWCRecoveryAfterRateLimit() {
	a := mustCreateAccount(s.T(), s.client, &domain.Account{
		Name: "siwc-recovery", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode": "siwc", "access_token": "fixture", "client_id": "client",
			"siwc_subject": "subject", "siwc_host_id": "host",
		},
	})
	const limit = `{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}`
	const answer = `data: {"type":"response.completed","response":{"status":"completed","output_text":"21"}}`
	svc, upstream, _ := s.newHealthProbe(a.ID, http.StatusTooManyRequests, limit)
	settings, err := svc.GetSettings(s.ctx)
	s.Require().NoError(err)
	settings.Enabled, settings.Stage2Enabled, settings.ActionMode = true, true, "auto_pause"
	_, err = svc.UpdateSettings(s.ctx, &settings)
	s.Require().NoError(err)
	for _, step := range []struct {
		status int
		body   string
	}{
		{http.StatusOK, answer},
		{http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`},
		{http.StatusOK, answer},
		{http.StatusOK, answer},
	} {
		upstream.Responses = append(upstream.Responses, &http.Response{
			StatusCode: step.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(step.body)),
		})
	}
	for i, outcome := range []string{"error", "passed", "error", "passed", "passed"} {
		state, err := svc.RunNow(s.ctx, "scheduled")
		s.Require().NoError(err)
		s.Require().Len(state.Results, 1)
		row := state.Results[0]
		s.Require().Equal(outcome, row.QualityAnswerOutcome, "round %d: %s", i, row.QualityError)
		s.Require().Equal([]int{0, 1, 0, 1, 2}[i], row.QualityConsecutivePasses, "round %d", i)
		s.Require().Equal(i+1, upstream.CallCount)
		got, err := s.repo.GetByID(s.ctx, a.ID)
		s.Require().NoError(err)
		s.Require().Equal(i < 4, got.SIWCUsagePaused(), "round %d", i)
		s.Require().Equal(i == 4, got.Schedulable)
		if i == 2 {
			// 429 先写入模型冷却。本轮清零成功计数，冷却期内不再发题。
			s.Require().True(got.IsModelRateLimitedAt(s.ctx, settings.Model, time.Now()))
			held, err := svc.RunNow(s.ctx, "scheduled")
			s.Require().NoError(err)
			s.Require().Empty(held.Results)
			s.Require().NoError(s.repo.ClearModelRateLimits(s.ctx, a.ID))
		}
	}
}

func TestAccountRepositoryPauseSIWCUsageLimitUsesCurrentGrantIdentity(t *testing.T) {
	ctx := context.Background()
	repo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	account := &domain.Account{
		Name:        "siwc-pause-identity",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Priority:    50,
		Credentials: map[string]any{
			"auth_mode": "siwc", "access_token": "at-1", "refresh_token": "rt-1",
			"client_id": "client-1", "siwc_subject": "subject-1", "siwc_host_id": "host-1",
		},
	}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id = $1", account.ID)
	})

	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	var beforeOutbox int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&beforeOutbox))

	require.NoError(t, repo.PauseSIWCUsageLimit(ctx, observed))
	var schedulable bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", account.ID).Scan(&schedulable))
	require.False(t, schedulable)
	paused, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, domain.AccountPauseSourceSIWCUsageLimit, paused.Extra[domain.AccountAutoEnableSourceExtraKey])
	require.NotContains(t, paused.Extra, domain.AccountAutoEnableAtExtraKey)
	enabled, err := repo.AutoEnableOpenAIOAuthAccountIfMarked(ctx, account.ID)
	require.NoError(t, err)
	require.False(t, enabled, "通用额度刷新不得重新启用 SIWC 共享额度停调的账号")
	var afterOutbox int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&afterOutbox))
	require.Equal(t, beforeOutbox+1, afterOutbox, "successful pause must enqueue one scheduler change")

	// 重复结果和人工接管都不应被迟到的错误覆盖。
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	require.NoError(t, repo.SetSchedulableWithReasonAndAutoEnable(ctx, account.ID, false, "手动暂停", domain.AccountAutoEnableSourceManual, nil))
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	resume := func(a *domain.Account) appaccounts.QualityProbeSaveResult {
		t.Helper()
		target := &appaccounts.QualityProbeTarget{Account: *a, RequestedModel: "gpt-5.4", MappedModel: "gpt-5.4"}
		updates := map[string]any{domain.AccountQualityLastCheckedExtraKey: time.Now().UTC().Format(time.RFC3339Nano)}
		pause := false
		saved, err := repo.SaveQualityProbeResult(ctx, target, updates, &pause)
		require.NoError(t, err)
		return saved
	}
	require.Equal(t, appaccounts.QualityProbeStreakReset, resume(paused))
	manual, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, manual.ManuallyPaused())
	require.Equal(t, "手动暂停", manual.Extra[domain.AccountSchedulingDisabledReasonExtraKey])
	require.NoError(t, repo.SetSchedulableWithReason(ctx, account.ID, true, ""))
	active, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, active.Schedulable)
	require.NotContains(t, active.Extra, domain.AccountAutoEnableSourceExtraKey)

	// 旧账号首次换发版本、同一身份再次授权，都不能被之前在途的额度错误停调。
	for _, version := range []int64{101, 102} {
		_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials =
			credentials || jsonb_build_object('_token_version', $1::bigint) WHERE id = $2`, version, account.ID)
		require.NoError(t, err)
		require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, active), domain.ErrAccountPauseSuperseded)
		active, err = repo.GetByID(ctx, account.ID)
		require.NoError(t, err)
		require.True(t, active.Schedulable)
	}
	require.NoError(t, repo.PauseSIWCUsageLimit(ctx, active))
	require.NoError(t, repo.SetSchedulableWithReason(ctx, account.ID, true, ""))

	newCredentials := map[string]any{
		"auth_mode": "siwc", "access_token": "at-2", "refresh_token": "rt-2",
		"client_id": "client-2", "siwc_subject": "subject-2", "siwc_host_id": "host-2",
	}
	raw, err := json.Marshal(newCredentials)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET credentials = $1::jsonb WHERE id = $2", string(raw), account.ID)
	require.NoError(t, err)

	// 同一行换绑后，旧请求不再有权停调。
	require.ErrorIs(t, repo.PauseSIWCUsageLimit(ctx, observed), domain.ErrAccountPauseSuperseded)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id = $1", account.ID).Scan(&schedulable))
	require.True(t, schedulable)

	current, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NoError(t, repo.PauseSIWCUsageLimit(ctx, current))
	paused, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, paused.SIWCUsagePaused())
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&beforeOutbox))
	require.Equal(t, appaccounts.QualityProbeSaved, resume(paused))
	active, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, active.Schedulable)
	require.NotContains(t, active.Extra, domain.AccountAutoEnableSourceExtraKey)
	require.NotContains(t, active.Extra, domain.AccountSchedulingDisabledReasonExtraKey)
	require.Contains(t, active.Extra, domain.AccountQualityResumedAtExtraKey)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", account.ID).Scan(&afterOutbox))
	require.Equal(t, beforeOutbox+1, afterOutbox)
}
