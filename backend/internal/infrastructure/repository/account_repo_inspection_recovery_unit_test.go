package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAccountRepositoryResumeAccountAfterInspectionUsesIdentityCAS(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(1)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	proxyID := int64(17)
	parentID := int64(23)
	now := time.Date(2026, 12, 25, 19, 15, 16, 123000000, time.UTC)
	account := &domain.Account{
		ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: false,
		ParentAccountID: &parentID, ProxyID: &proxyID,
		Credentials: map[string]any{"access_token": "observed"},
		Extra: map[string]any{
			domain.AccountAutoEnableSourceExtraKey:   domain.AccountAutoEnableSourceInspection,
			domain.AccountInspectionPausedAtExtraKey: int64(1770000000123),
		},
	}

	resumed, err := repo.ResumeAccountAfterInspection(context.Background(), account, now)
	require.NoError(t, err)
	require.True(t, resumed)
	require.Len(t, exec.execQueries, 1)
	normalized := normalizeSQLWhitespace(exec.execQueries[0])
	require.Contains(t, normalized, "a.schedulable = FALSE")
	require.Contains(t, normalized, "a.credentials = $11::jsonb")
	require.Contains(t, normalized, "a.proxy_id IS NOT DISTINCT FROM $12")
	require.Contains(t, normalized, "a.parent_account_id IS NOT DISTINCT FROM $10")
	require.Contains(t, normalized, "a.extra ->> $1::text = $13")
	require.Contains(t, normalized, "COALESCE(a.extra -> $15::text, 'null'::jsonb) = $14::jsonb")
	require.Contains(t, normalized, "a.auto_pause_on_expired IS NOT TRUE")
	require.Contains(t, normalized, "INSERT INTO scheduler_outbox")
	require.Equal(t, domain.AccountAutoEnableSourceInspection, exec.execArgs[0][12])
	require.Equal(t, `1770000000123`, exec.execArgs[0][13])
	require.Equal(t, domain.AccountInspectionPausedAtExtraKey, exec.execArgs[0][14])
	require.Equal(t, now, exec.execArgs[0][15])
}

func TestAccountRepositoryResumeAccountAfterInspectionAllowsLegacyMissingPauseTimestamp(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(0)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	account := &domain.Account{
		ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: false,
		Credentials: map[string]any{"access_token": "observed"},
		Extra:       map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountAutoEnableSourceInspection},
	}

	resumed, err := repo.ResumeAccountAfterInspection(context.Background(), account, time.Now())
	require.NoError(t, err)
	require.False(t, resumed)
	require.Equal(t, "null", exec.execArgs[0][13])
	require.Contains(t, normalizeSQLWhitespace(exec.execQueries[0]), "COALESCE(a.extra -> $15::text, 'null'::jsonb) = $14::jsonb")
}

func TestAccountRepositoryResumeAccountAfterInspectionReturnsNoopWhenCASLoses(t *testing.T) {
	exec := &recordingSQLExecutor{result: rowsAffectedResult(0)}
	repo := newAccountRepositoryWithSQL(nil, exec, nil)
	account := &domain.Account{
		ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: false,
		Credentials: map[string]any{"access_token": "observed"},
		Extra: map[string]any{
			domain.AccountAutoEnableSourceExtraKey:   domain.AccountAutoEnableSourceInspection,
			domain.AccountInspectionPausedAtExtraKey: int64(1),
		},
	}

	resumed, err := repo.ResumeAccountAfterInspection(context.Background(), account, time.Now())
	require.NoError(t, err)
	require.False(t, resumed)
}
