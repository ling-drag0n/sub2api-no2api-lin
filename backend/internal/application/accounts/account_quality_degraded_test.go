package accounts

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestListDegradedQualityAccountsIncludesOAuthDegradedAnd401(t *testing.T) {
	checked := time.Date(2026, 9, 14, 1, 0, 0, 0, time.UTC)
	repo := &qualityRepoStub{accounts: []domain.Account{
		{ID: 101, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI, Credentials: map[string]any{"email": "degraded@example.com"}, Extra: map[string]any{"account_quality_status": "degraded", "account_quality_last_checked_at": checked.Format(time.RFC3339Nano)}},
		{ID: 102, Type: domain.AccountTypeOAuth, Platform: domain.PlatformGemini, Credentials: map[string]any{"email": "unauthorized@example.com"}, ErrorMessage: "Authentication failed (401): token expired"},
		{ID: 103, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI, Credentials: map[string]any{"email": "history-401@example.com"}, Extra: map[string]any{"account_quality_status": "healthy", "account_quality_history": []any{map[string]any{"outcome": "error", "error": "stage1: API returned 401"}}}},
		{ID: 104, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI, Credentials: map[string]any{"email": "healthy@example.com"}, Extra: map[string]any{"account_quality_status": "healthy"}},
		{ID: 105, Type: domain.AccountTypeAPIKey, Platform: domain.PlatformOpenAI, Credentials: map[string]any{"email": "apikey@example.com"}, Extra: map[string]any{"account_quality_status": "degraded"}, ErrorMessage: "API returned 401"},
		{ID: 106, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI, Credentials: map[string]any{}, Extra: map[string]any{"account_quality_status": "degraded"}},
	}}
	svc := &AccountQualityMonitoringService{accountRepo: repo}
	got, err := svc.ListDegradedQualityAccounts(context.Background())
	require.NoError(t, err)
	require.Equal(t, 4, got.Total)
	require.Len(t, got.Items, 4)
	require.Equal(t, int64(101), got.Items[0].AccountID)
	require.Equal(t, "degraded@example.com", got.Items[0].Email)
	require.Equal(t, "degraded", got.Items[0].Reason)
	require.Equal(t, checked, *got.Items[0].LastCheckedAt)
	require.Equal(t, int64(102), got.Items[1].AccountID)
	require.Equal(t, "unauthorized", got.Items[1].Reason)
	require.Equal(t, 401, *got.Items[1].HTTPStatus)
	require.Contains(t, got.Items[1].ErrorMessage, "401")
	require.Equal(t, int64(103), got.Items[2].AccountID)
	require.Equal(t, "unauthorized", got.Items[2].Reason)
	require.Equal(t, int64(106), got.Items[3].AccountID)
	require.Empty(t, got.Items[3].Email, "missing email does not hide the degraded account")
}

func TestDegradedQualityAfterReauthorization(t *testing.T) {
	checked := time.Now().UTC()
	grant := checked.Add(time.Minute).UnixMilli()
	account := domain.Account{
		ID: 1, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI,
		Credentials: map[string]any{"_oauth_granted_at": grant},
		Extra: map[string]any{
			accountQualityStatusExtraKey:      "degraded",
			accountQualityLastCheckedExtraKey: checked.Format(time.RFC3339Nano),
			accountQualityHistoryExtraKey:     []any{map[string]any{"error": "stage1: API returned 401"}},
		},
	}
	repo := &qualityRepoStub{accounts: []domain.Account{account}}
	svc := &AccountQualityMonitoringService{accountRepo: repo}
	got, err := svc.ListDegradedQualityAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.Equal(t, "degraded", got.Items[0].Reason)
	require.Nil(t, got.Items[0].HTTPStatus)

	repo.accounts[0].ErrorMessage = "Token revoked (401): new grant"
	got, err = svc.ListDegradedQualityAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.Equal(t, "unauthorized", got.Items[0].Reason)
}

func TestListDegradedQualityAccountsRequiresRepository(t *testing.T) {
	svc := &AccountQualityMonitoringService{}
	_, err := svc.ListDegradedQualityAccounts(context.Background())
	require.ErrorIs(t, err, ErrAccountInspectionUnavailable)
}

func TestDegradedQualityOnlyReadsLatestErrorNotOld401OrAnswerText(t *testing.T) {
	account := domain.Account{ID: 202, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI,
		Extra: map[string]any{accountQualityHistoryExtraKey: []any{
			map[string]any{"outcome": "error", "error": "stage1: API returned 401"},
			map[string]any{"outcome": "passed", "actual_answer": "401", "question": "unauthorized"},
		}},
	}
	svc := &AccountQualityMonitoringService{accountRepo: &qualityRepoStub{accounts: []domain.Account{account}}}
	got, err := svc.ListDegradedQualityAccounts(t.Context())
	require.NoError(t, err)
	require.Empty(t, got.Items)
	require.False(t, qualityContains401("stage1: reasoning tokens below threshold: 401 < 500"))
	require.False(t, qualityContains401("stage1: API returned 400: invalid account 401"))
	require.False(t, qualityContains401("stage1: API returned 400: account (401) returned 401"))
	require.False(t, qualityContains401("stage1: account (401) failed"))
	require.False(t, qualityContains401("stage1: account id 401 failed"))
	require.False(t, qualityContains401("HTTP 503: remote API returned 401"))
	require.True(t, qualityContains401("Authentication failed (401): token expired"))
	require.True(t, qualityContains401("Token revoked (401): OAuth authorization is invalid"))
	require.True(t, qualityContains401("HTTP status 401: unauthorized"))
	require.True(t, qualityContains401("OAuth 401: unauthorized"))
	require.True(t, qualityContains401("stage1: Chat Completions API (/v1/chat/completions) returned 401"))
	require.True(t, qualityContains401("stage2: HTTP 401 Unauthorized"))
	require.True(t, qualityContains401("stage1: answer did not match; stage2: API returned 401: token_expired"))
}

func TestListDegradedQualityAccountsIncludes401FromQualityState(t *testing.T) {
	observed := time.Date(2026, 9, 14, 2, 0, 0, 0, time.UTC)
	state := appsettings.AccountQualityRunState{Status: appsettings.AccountInspectionStatusSucceeded, Results: []appsettings.AccountInspectionAccountResult{{AccountID: 201, QualityStatus: "error", QualityError: "stage1: API returned 401", QualityCompletedAt: &observed}}}
	stateJSON, err := json.Marshal(state)
	require.NoError(t, err)
	repo := &qualityRepoStub{accounts: []domain.Account{{ID: 201, Type: domain.AccountTypeOAuth, Platform: domain.PlatformOpenAI, Credentials: map[string]any{"email": "state-401@example.com"}}}}
	settingsRepo := &inspectionSettingRepoStub{values: map[string]string{accountQualityStateKey: string(stateJSON)}}
	svc := &AccountQualityMonitoringService{accountRepo: repo, settingRepo: settingsRepo}
	got, err := svc.ListDegradedQualityAccounts(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, got.Total)
	require.Equal(t, int64(201), got.Items[0].AccountID)
	require.Equal(t, "unauthorized", got.Items[0].Reason)
	require.Equal(t, 401, *got.Items[0].HTTPStatus)
	require.Equal(t, observed, *got.Items[0].LastCheckedAt)

	repo.accounts[0].Credentials["_oauth_granted_at"] = observed.Add(time.Minute).UnixMilli()
	got, err = svc.ListDegradedQualityAccounts(t.Context())
	require.NoError(t, err)
	require.Empty(t, got.Items)
}
