package repository

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestModelRateLimitPayloadPreservesSubsecondGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reset := time.Now().Add(time.Hour + 125*time.Millisecond).In(time.FixedZone("UTC+8", 8*3600))
		read := func() map[string]string {
			raw, err := modelRateLimitPayload(reset, domain.OpenAIModelRateLimitReason)
			require.NoError(t, err)
			var entry map[string]string
			require.NoError(t, json.Unmarshal(raw, &entry))
			return entry
		}
		first := read()
		time.Sleep(time.Millisecond)
		second := read()
		require.NotEqual(t, first["rate_limited_at"], second["rate_limited_at"])
		require.Equal(t, reset.UTC().Format(time.RFC3339Nano), second["rate_limit_reset_at"])
	})
}

func TestAccountRepositorySetQualityProbePaused(t *testing.T) {
	account := &domain.Account{ID: 42}
	for _, paused := range []bool{true, false} {
		exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
		repo := newAccountRepositoryWithSQL(nil, exec, nil)
		changed, err := repo.setQualityProbePaused(context.Background(), account, paused)
		require.NoError(t, err)
		require.True(t, changed)
		require.Len(t, exec.execQueries, 1)
		sql := normalizeSQLWhitespace(exec.execQueries[0])
		require.Contains(t, sql, "AND a.schedulable = $1")
		require.Contains(t, sql, "ELSE a.extra ->> $2 = $3 END")
		require.Contains(t, sql, "INSERT INTO scheduler_outbox")
		require.NotContains(t, sql, "rate_limit_reset_at")
		require.NotContains(t, sql, "temp_unschedulable_until")
		require.Equal(t, paused, exec.execArgs[0][0])
		require.Equal(t, domain.AccountAutoEnableSourceQualityProbe, exec.execArgs[0][2])

		exec.result = rowsAffectedResult(0)
		changed, err = repo.setQualityProbePaused(context.Background(), account, paused)
		require.NoError(t, err)
		require.False(t, changed, "手动接管后应跳过，而非报告切换成功")
		exec.err = context.Canceled
		changed, err = repo.setQualityProbePaused(context.Background(), account, paused)
		require.ErrorIs(t, err, context.Canceled)
		require.False(t, changed)
	}
}

func TestAccountRepositoryQualityHistoryIsSchedulerNeutral(t *testing.T) {
	require.False(t, shouldEnqueueSchedulerOutboxForExtraUpdates(map[string]any{
		domain.AccountQualityHistoryExtraKey:      []any{},
		domain.AccountQualityAnswerStreakExtraKey: nil,
	}))
}

func TestAccountRepositorySetSchedulableWithReasonIsAtomic(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)

	err := repo.SetSchedulableWithReason(context.Background(), 42, false, "consecutive 429/502 threshold reached")

	require.NoError(t, err)
	require.Len(t, exec.execQueries, 1)
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "WITH updated AS")
	require.Contains(t, normalized, "schedulable = $1")
	require.Contains(t, normalized, "jsonb_set")
	require.Contains(t, normalized, "INSERT INTO scheduler_outbox")
	require.Contains(t, normalized, "FROM updated")
	require.NotContains(t, normalized, "a.schedulable IS TRUE", "stale instances must be able to repeat the pause idempotently")
	require.Equal(t, false, exec.execArgs[0][0])
	require.Equal(t, "consecutive 429/502 threshold reached", exec.execArgs[0][1])
	require.Equal(t, service.AccountSchedulingDisabledReasonExtraKey, exec.execArgs[0][2])
	require.Equal(t, service.AccountAutoEnableSourceExtraKey, exec.execArgs[0][3])
	require.Equal(t, service.AccountAutoEnableAtExtraKey, exec.execArgs[0][4])
	require.Equal(t, "", exec.execArgs[0][5])
	require.Equal(t, int64(0), exec.execArgs[0][6])
	require.Nil(t, exec.execArgs[0][10], "普通调度变更必须把 SIWC 身份作为 SQL NULL 传入")
}

func TestAccountRepositoryPauseSIWCUsageLimitUsesCompleteGrantIdentity(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	account := &domain.Account{
		ID:          42,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC, "siwc_subject": "subject-1", "client_id": "client-1", "siwc_host_id": "host-1"},
	}

	require.NoError(t, repo.PauseSIWCUsageLimit(context.Background(), account))
	require.Len(t, exec.execArgs, 1)
	identity, ok := exec.execArgs[0][10].(string)
	require.True(t, ok)
	require.JSONEq(t, `{"siwc_subject":"subject-1","client_id":"client-1","siwc_host_id":"host-1","_token_version":null}`, identity)
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "a.credentials @> ($11::jsonb - '_token_version')")
	require.Contains(t, normalized, "a.schedulable AND a.status = 'active'")
	require.Equal(t, domain.AccountPauseSourceSIWCUsageLimit, exec.execArgs[0][5])
	require.Equal(t, int64(0), exec.execArgs[0][6])

	account.Credentials["_token_version"] = int64(101)
	account.Credentials["access_token"] = "not-part-of-identity"
	require.NoError(t, repo.PauseSIWCUsageLimit(t.Context(), account))
	identity, ok = exec.execArgs[1][10].(string)
	require.True(t, ok)
	require.JSONEq(t, `{"siwc_subject":"subject-1","client_id":"client-1","siwc_host_id":"host-1","_token_version":101}`, identity)
}

func TestQualityResumeMatchesSIWCUsagePause(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	a := &domain.Account{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountPauseSourceSIWCUsageLimit}}
	changed, err := repo.setQualityProbePaused(t.Context(), a, false)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, domain.AccountPauseSourceSIWCUsageLimit, exec.execArgs[0][2])
	require.Contains(t, exec.execQueries[0], "INSERT INTO scheduler_outbox")
	exec.result = rowsAffectedResult(0)
	changed, err = repo.setQualityProbePaused(t.Context(), a, false)
	require.NoError(t, err)
	require.False(t, changed)
}

func TestAccountRepositoryPauseSIWCUsageLimitRejectsIncompleteIdentity(t *testing.T) {
	for _, credentials := range []map[string]any{
		{"auth_mode": domain.OpenAIAuthModeSIWC},
		{"auth_mode": domain.OpenAIAuthModeSIWC, "siwc_subject": "subject-only"},
		{"auth_mode": domain.OpenAIAuthModeSIWC, "client_id": "client-only"},
		{"auth_mode": domain.OpenAIAuthModeSIWC, "siwc_subject": "subject-1", "client_id": "client-1"},
	} {
		exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
		repo := newAccountRepositoryWithSQL(nil, exec, nil)
		account := &domain.Account{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Credentials: credentials}
		require.ErrorIs(t, repo.PauseSIWCUsageLimit(context.Background(), account), domain.ErrAccountPauseSuperseded)
		require.Empty(t, exec.execQueries)
	}
}

func TestAccountRepositorySetSchedulableWithReasonReturnsNotFoundForMissingAccount(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(0)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)

	err := repo.SetSchedulableWithReason(context.Background(), 404, false, "threshold reached")

	require.ErrorIs(t, err, service.ErrAccountNotFound)
}

func TestAccountRepositorySetSchedulableWithReasonClearsReasonOnRecovery(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)

	require.NoError(t, repo.SetSchedulableWithReason(context.Background(), 42, true, ""))
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "COALESCE(a.extra, '{}'::jsonb) - $3")
	require.Contains(t, normalized, "- $4")
	require.Contains(t, normalized, "- $5")
	require.Equal(t, true, exec.execArgs[0][0])
	require.Equal(t, "", exec.execArgs[0][1])
}

func TestAccountRepositorySetSchedulableWithReasonAndAutoEnablePersistsOAuthMarker(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	resetAt := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)

	require.NoError(t, repo.SetSchedulableWithReasonAndAutoEnable(
		context.Background(),
		42,
		false,
		"consecutive 429/502 threshold reached",
		service.AccountAutoEnableSourceOpenAIOAuthFailure,
		&resetAt,
	))

	require.Equal(t, service.AccountAutoEnableSourceOpenAIOAuthFailure, exec.execArgs[0][5])
	require.Equal(t, resetAt.Unix(), exec.execArgs[0][6])
}

func TestAccountRepositoryAutoEnableOpenAIOAuthAccountIfMarkedIsScopedAndAtomic(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)

	enabled, err := repo.AutoEnableOpenAIOAuthAccountIfMarked(context.Background(), 42)

	require.NoError(t, err)
	require.True(t, enabled)
	require.Len(t, exec.execQueries, 1)
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "a.platform = $5")
	require.Contains(t, normalized, "a.type = $6")
	require.Contains(t, normalized, "a.schedulable = FALSE")
	require.Contains(t, normalized, "a.extra ->> $2 = $8")
	require.NotContains(t, normalized, "rate_limited_at")
	require.NotContains(t, normalized, "rate_limit_reset_at")
	require.Contains(t, normalized, "INSERT INTO scheduler_outbox")
	require.Equal(t, service.PlatformOpenAI, exec.execArgs[0][4])
	require.Equal(t, service.AccountTypeOAuth, exec.execArgs[0][5])
	require.Equal(t, service.AccountAutoEnableSourceOpenAIOAuthFailure, exec.execArgs[0][7])
}

func TestAccountRepositoryBulkEnableClearsSchedulingDisabledReason(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	enabled := true

	rows, err := repo.BulkUpdate(context.Background(), []int64{42}, service.AccountBulkUpdate{Schedulable: &enabled})

	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.NotEmpty(t, exec.execQueries)
	require.Contains(t, normalizeSQLWhitespace(exec.execQueries[0]), "- '"+service.AccountSchedulingDisabledReasonExtraKey+"'")
	require.Contains(t, normalizeSQLWhitespace(exec.execQueries[0]), "- '"+service.AccountAutoEnableSourceExtraKey+"'")
	require.Contains(t, normalizeSQLWhitespace(exec.execQueries[0]), "- '"+service.AccountAutoEnableAtExtraKey+"'")
}

func TestAccountRepositoryBulkSystemDisableClearsAutoEnableMarker(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	disabled := false

	_, err := repo.BulkUpdate(context.Background(), []int64{42}, service.AccountBulkUpdate{Schedulable: &disabled})

	require.NoError(t, err)
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "- '"+service.AccountAutoEnableSourceExtraKey+"'")
	require.Contains(t, normalized, "- '"+service.AccountAutoEnableAtExtraKey+"'")
	require.NotContains(t, normalized, "- '"+service.AccountSchedulingDisabledReasonExtraKey+"'", "system disable keeps the existing non-probe reason visible")
}
