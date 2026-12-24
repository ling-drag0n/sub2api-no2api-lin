package admin

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestBuildAccountQuotaPauseProjectsSingleWindowAndUntil(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	resetAt := now.Add(2 * time.Hour)
	account := &domain.Account{
		ID:          1,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"codex_5h_used_percent": 100.0,
			"codex_5h_reset_at":     resetAt.Format(time.RFC3339),
		},
	}

	view := buildAccountQuotaPause(account, domain.OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold5h: 0.8,
	}, now)

	require.NotNil(t, view)
	require.Equal(t, []string{"5h"}, view.Windows)
	require.NotNil(t, view.Until)
	require.Equal(t, resetAt, *view.Until)
	require.True(t, account.Schedulable, "quota projection must not mutate persisted schedulable state")
}

func TestBuildAccountQuotaPauseProjectsBothWindowsAndLatestUntil(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	reset5h := now.Add(2 * time.Hour)
	reset7d := now.Add(48 * time.Hour)
	account := &domain.Account{
		ID:          2,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"codex_5h_used_percent": 100.0,
			"codex_5h_reset_at":     reset5h.Format(time.RFC3339),
			"codex_7d_used_percent": 100.0,
			"codex_7d_reset_at":     reset7d.Format(time.RFC3339),
		},
	}

	view := buildAccountQuotaPause(account, domain.OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold5h: 0.8,
		DefaultThreshold7d: 0.8,
	}, now)

	require.NotNil(t, view)
	require.Equal(t, []string{"5h", "7d"}, view.Windows)
	require.NotNil(t, view.Until)
	require.Equal(t, reset7d, *view.Until)
}

func TestBuildAccountQuotaPauseSkipsNonEligibleAccounts(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	resetAt := now.Add(time.Hour)
	settings := domain.OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.8}
	base := &domain.Account{
		ID:          3,
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"codex_5h_used_percent": 100.0,
			"codex_5h_reset_at":     resetAt.Format(time.RFC3339),
		},
	}

	tests := []struct {
		name   string
		mutate func(*domain.Account)
	}{
		{name: "inactive", mutate: func(a *domain.Account) { a.Status = domain.StatusError }},
		{name: "manual switch off", mutate: func(a *domain.Account) { a.Schedulable = false }},
		{name: "account cooldown", mutate: func(a *domain.Account) {
			until := now.Add(time.Hour)
			a.TempUnschedulableUntil = &until
		}},
		{name: "non OAuth", mutate: func(a *domain.Account) { a.Type = domain.AccountTypeAPIKey }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			account := *base
			tc.mutate(&account)
			require.Nil(t, buildAccountQuotaPause(&account, settings, now))
		})
	}
}

func TestBuildAccountsListETagIncludesQuotaPause(t *testing.T) {
	base := AccountWithConcurrency{}
	withPause := AccountWithConcurrency{QuotaPause: &AccountQuotaPause{Windows: []string{"5h"}}}

	withoutETag := buildAccountsListETag([]AccountWithConcurrency{base}, 1, 1, 20, "", "", "", "", false)
	withETag := buildAccountsListETag([]AccountWithConcurrency{withPause}, 1, 1, 20, "", "", "", "", false)

	require.NotEmpty(t, withoutETag)
	require.NotEmpty(t, withETag)
	require.NotEqual(t, withoutETag, withETag)
}
