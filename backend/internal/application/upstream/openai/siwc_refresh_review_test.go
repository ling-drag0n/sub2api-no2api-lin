package openai

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func TestSIWCUnknownScheduleDoesNotPermanentlyFreezeExpiredGrant(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	account.Credentials["earliest_refresh_at"] = "provider-opaque-value"
	account.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	repo := newSIWCJournalRepo(account)
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600,
	}}
	svc := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)
	require.True(t, NewOpenAITokenRefresher(svc, repo).NeedsRefresh(account, 5*time.Minute))
	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "new-refresh", info.RefreshToken)
	require.Equal(t, "provider-opaque-value", repo.snapshot().GetCredential("earliest_refresh_at"))
	require.Equal(t, 1, client.callCount())
}

type siwcReplaceAfterPublicationRepo struct {
	*siwcJournalRepo
	replacement *domain.Account
}

func (r *siwcReplaceAfterPublicationRepo) UpdateOpenAIOAuthCredentialsIfUnchanged(ctx context.Context, id int64, previous map[string]any, proxy *int64, next map[string]any) (bool, error) {
	applied, err := r.siwcJournalRepo.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, id, previous, proxy, next)
	_, hasJournal := next[siwcRefreshJournalKey]
	if applied && !hasJournal && next["_siwc_refresh_revision"] != nil {
		r.mu.Lock()
		r.account = cloneSIWCJournalAccount(r.replacement)
		r.mu.Unlock()
	}
	return applied, err
}

func TestSIWCRefreshRejectsMixedReceiptAndReplacementSnapshot(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	replacement := cloneSIWCJournalAccount(account)
	replacement.Credentials["access_token"] = "reauthorized-access"
	replacement.Credentials["refresh_token"] = "reauthorized-refresh"
	repo := &siwcReplaceAfterPublicationRepo{siwcJournalRepo: newSIWCJournalRepo(account), replacement: replacement}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "rotated-access", RefreshToken: "rotated-refresh", ExpiresIn: 3600,
	}}
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	svc.SetSIWCRefreshStorage(repo, &siwcJournalEncryptor{}, nil)
	t.Cleanup(svc.Stop)
	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.Nil(t, info, "a result must not mix an old token response with a replacement account")
	require.Equal(t, "OPENAI_SIWC_ACCOUNT_CHANGED", infraerrors.Reason(err))
	require.Equal(t, "reauthorized-refresh", repo.snapshot().GetCredential("refresh_token"))
}
