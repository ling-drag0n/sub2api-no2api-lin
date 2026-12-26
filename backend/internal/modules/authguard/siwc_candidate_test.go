package authguard

import (
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func siwcCandidateCredentials() map[string]any {
	return map[string]any{
		"access_token":  "opaque-access-token",
		"refresh_token": "rotating-refresh-token",
		"id_token":      "verified-id-token",
		"client_id":     "oaiapp_issued",
		"auth_mode":     domain.OpenAIAuthModeSIWC,
		"scope":         "openid profile email offline_access resource.invoke " + SIWCRequiredScope,
		"siwc_subject":  "subject-123",
		"siwc_host_id":  "urn:uuid:423e4567-e89b-42d3-a456-426614174000",
		"device_id":     "423e4567-e89b-42d3-a456-426614174000",
		"email":         "user@example.com",
		"expires_at":    time.Now().Add(10 * time.Minute).Format(time.RFC3339),
	}
}

func TestCandidateSIWCCreatesAccountFromOpaqueAccessToken(t *testing.T) {
	account, err := candidate(Login{Email: "user@example.com", OAuthProfile: OAuthProfileSIWC}, nil, ExternalResult{
		OAuthProfile: OAuthProfileSIWC,
		Credentials:  siwcCandidateCredentials(),
	})
	require.NoError(t, err)
	require.NotNil(t, account)
	require.Equal(t, "opaque-access-token", account.GetCredential("access_token"))
	require.True(t, account.IsOpenAISIWC())
	require.Equal(t, "subject-123", account.GetCredential("siwc_subject"))
}

func TestCandidateSIWCBindsSubjectClientAndHostOnReturningGrant(t *testing.T) {
	old := &domain.Account{
		ID:       9,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":    domain.OpenAIAuthModeSIWC,
			"siwc_subject": "subject-123",
			"client_id":    "oaiapp_issued",
			"siwc_host_id": "urn:uuid:423e4567-e89b-42d3-a456-426614174000",
			"email":        "user@example.com",
		},
	}
	account, err := candidate(Login{Email: "user@example.com", OAuthProfile: OAuthProfileSIWC}, old, ExternalResult{
		OAuthProfile: OAuthProfileSIWC,
		Credentials:  siwcCandidateCredentials(),
	})
	require.NoError(t, err)
	require.Equal(t, int64(9), account.ID)

	for name, item := range map[string][2]string{
		"subject": {"siwc_subject", "other-subject"},
		"client":  {"client_id", "oaiapp_other"},
		"host":    {"siwc_host_id", "urn:uuid:523e4567-e89b-42d3-a456-426614174000"},
	} {
		t.Run(name, func(t *testing.T) {
			creds := siwcCandidateCredentials()
			creds[item[0]] = item[1]
			_, err := candidate(Login{Email: "user@example.com", OAuthProfile: OAuthProfileSIWC}, old, ExternalResult{
				OAuthProfile: OAuthProfileSIWC,
				Credentials:  creds,
			})
			require.Error(t, err)
		})
	}
}

func TestCandidateSIWCRejectsProfileConflictAndExpiredGrant(t *testing.T) {
	creds := siwcCandidateCredentials()
	_, err := candidate(Login{Email: "user@example.com", OAuthProfile: OAuthProfileCodex}, nil, ExternalResult{
		OAuthProfile: OAuthProfileSIWC,
		Credentials:  creds,
	})
	require.EqualError(t, err, "profile_mismatch")

	creds["expires_at"] = time.Now().Add(-time.Minute).Format(time.RFC3339)
	_, err = candidateSIWC(Login{Email: "user@example.com", OAuthProfile: OAuthProfileSIWC}, nil, ExternalResult{
		OAuthProfile: OAuthProfileSIWC,
		Credentials:  creds,
	})
	require.EqualError(t, err, "result_expired")
}

func TestCandidateSIWCClearsRefreshJournalEarliestAndCodexMetadata(t *testing.T) {
	for _, state := range []string{"intent", "receipt", "terminal"} {
		t.Run(state, func(t *testing.T) {
			oldCredentials := siwcCandidateCredentials()
			oldCredentials["_siwc_refresh"] = map[string]any{
				"operation_id": "old-operation", "fingerprint": "old-fingerprint", "state": state,
				"receipt": "encrypted-receipt", "error_code": "invalid_grant",
			}
			oldCredentials["_siwc_refresh_revision"] = "old-operation"
			oldCredentials["earliest_refresh_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
			oldCredentials["chatgpt_account_id"] = "workspace-stale"
			oldCredentials["chatgpt_user_id"] = "user-stale"
			oldCredentials["organization_id"] = "org-stale"
			oldCredentials["plan_type"] = "team-stale"
			oldCredentials["subscription_expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
			oldCredentials["chatgpt_account_is_fedramp"] = true
			old := &domain.Account{
				ID: 9, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Extra: map[string]any{"user_note": "keep"}, Credentials: oldCredentials,
			}
			account, err := candidateSIWC(Login{Email: "user@example.com", OAuthProfile: OAuthProfileSIWC}, old, ExternalResult{
				OAuthProfile: OAuthProfileSIWC, Credentials: siwcCandidateCredentials(),
			})
			require.NoError(t, err)
			for _, key := range []string{
				"_siwc_refresh", "_siwc_refresh_revision", "earliest_refresh_at",
				"chatgpt_account_id", "chatgpt_user_id", "organization_id", "plan_type",
				"subscription_expires_at", "chatgpt_account_is_fedramp",
			} {
				_, exists := account.Credentials[key]
				require.False(t, exists, key)
			}
			require.Equal(t, "keep", account.Extra["user_note"])
		})
	}
}
