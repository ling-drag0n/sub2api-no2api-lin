package openai

import (
	"context"
	"testing"
	"time"

	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func TestSIWCRefreshRespectsFutureScheduleBeforePOST(t *testing.T) {
	identity := siwcfixture.New(t)
	for _, test := range []struct{ value, reason string }{
		{value: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), reason: "OPENAI_SIWC_REFRESH_TOO_EARLY"},
	} {
		t.Run(test.reason, func(t *testing.T) {
			account := newDurableSIWCAccount(identity)
			account.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			account.Credentials["earliest_refresh_at"] = test.value
			repo := newSIWCJournalRepo(account)
			client := &blockingSIWCRefreshClient{}
			svc := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)
			require.False(t, NewOpenAITokenRefresher(svc, repo).NeedsRefresh(account, 5*time.Minute))
			_, err := svc.RefreshAccountToken(context.Background(), account)
			require.Equal(t, test.reason, infraerrors.Reason(err))
			require.Zero(t, client.callCount())
			require.NotContains(t, repo.snapshot().Credentials, siwcRefreshJournalKey)
			require.Equal(t, test.value, repo.snapshot().GetCredential("earliest_refresh_at"))
		})
	}
}

func TestSIWCRefreshResponsePreservesOmittedSchedule(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	account.Credentials["earliest_refresh_at"] = "provider-opaque-value"
	svc := NewOpenAIOAuthService(nil, &siwcOAuthClientStub{})
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	t.Cleanup(svc.Stop)
	info, err := svc.validateSIWCRefreshResponse(context.Background(), account,
		&sharedopenai.TokenResponse{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 3600}, time.Now())
	require.NoError(t, err)
	require.Equal(t, "provider-opaque-value", info.EarliestRefreshAt)
}
