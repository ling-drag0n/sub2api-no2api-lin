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

func TestSIWCManualReauthorizationUsesCASAndCleansPreviousGrant(t *testing.T) {
	account := newDurableSIWCAccount(siwcfixture.New(t))
	account.Credentials["_token_version"] = 10
	account.Credentials["_siwc_refresh"] = map[string]any{"state": "terminal"}
	account.Credentials["earliest_refresh_at"] = "old-schedule"
	account.Credentials["chatgpt_account_id"] = "codex-only"
	account.Credentials["base_url"] = "https://fixture.example/v1"
	repo := newSIWCJournalRepo(account)
	svc := NewOpenAIOAuthService(nil, &siwcOAuthClientStub{})
	svc.SetSIWCRefreshStorage(repo, nil, nil)
	t.Cleanup(svc.Stop)
	grant := cloneSIWCCredentials(account.Credentials)
	grant["access_token"], grant["refresh_token"] = "new-access", "new-refresh"
	grant["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	delete(grant, "earliest_refresh_at")
	updated, err := svc.ApplySIWCReauthorization(context.Background(), repo.snapshot(), grant, 10)
	require.NoError(t, err)
	require.Equal(t, "new-refresh", updated.GetCredential("refresh_token"))
	require.Equal(t, "https://fixture.example/v1", updated.GetCredential("base_url"))
	require.NotContains(t, updated.Credentials, "_siwc_refresh")
	require.NotContains(t, updated.Credentials, "earliest_refresh_at")
	require.NotContains(t, updated.Credentials, "chatgpt_account_id")
	require.Greater(t, updated.GetCredentialAsInt64("_token_version"), int64(10))
	require.Equal(t, 1, repo.casCalls)
	// Lost successful HTTP responses can be retried without another write.
	_, err = svc.ApplySIWCReauthorization(context.Background(), repo.snapshot(), grant, 10)
	require.NoError(t, err)
	require.Equal(t, 1, repo.casCalls)
}

func TestSIWCReauthorizationReturnsTheVersionCapturedAtStart(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	account.Credentials["siwc_host_id"] = "urn:uuid:423e4567-e89b-42d3-a456-426614174000"
	account.Credentials["_token_version"] = int64(17)
	client := &siwcOAuthClientStub{}
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	t.Cleanup(svc.Stop)
	generated, err := svc.GenerateSIWCAuthURLForAccount(context.Background(), nil, account)
	require.NoError(t, err)
	session, ok := svc.sessionStore.Get(generated.SessionID)
	require.True(t, ok)
	client.token = &sharedopenai.TokenResponse{AccessToken: "new-at", RefreshToken: "new-rt", IDToken: identity.IDToken(session.Nonce), Scope: sharedopenai.SIWCScope, ExpiresIn: 3600}
	// A later update must not change the version carried by this OAuth session.
	account.Credentials["_token_version"] = int64(18)
	info, err := svc.ExchangeCode(context.Background(), &OpenAIExchangeCodeInput{SessionID: generated.SessionID, Code: "code", State: session.State})
	require.NoError(t, err)
	require.NotNil(t, info.ExpectedTokenVersion)
	require.Equal(t, int64(17), *info.ExpectedTokenVersion)
}

func TestSIWCManualReauthorizationRejectsStaleVersion(t *testing.T) {
	account := newDurableSIWCAccount(siwcfixture.New(t))
	account.Credentials["_token_version"] = 11
	repo := newSIWCJournalRepo(account)
	svc := NewOpenAIOAuthService(nil, &siwcOAuthClientStub{})
	svc.SetSIWCRefreshStorage(repo, nil, nil)
	t.Cleanup(svc.Stop)
	grant := cloneSIWCCredentials(account.Credentials)
	grant["access_token"], grant["refresh_token"] = "late-access", "late-refresh"
	grant["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	_, err := svc.ApplySIWCReauthorization(context.Background(), repo.snapshot(), grant, 10)
	require.Equal(t, "OPENAI_SIWC_ACCOUNT_CHANGED", infraerrors.Reason(err))
	require.Zero(t, repo.casCalls)
	require.Equal(t, "old-refresh-token", repo.snapshot().GetCredential("refresh_token"))
}

func TestSIWCManualReauthorizationCannotOverwriteConcurrentGrant(t *testing.T) {
	account := newDurableSIWCAccount(siwcfixture.New(t))
	replacement := cloneSIWCJournalAccount(account)
	replacement.Credentials["refresh_token"] = "concurrent-refresh"
	repo := &lateGrantReplacementRepo{siwcJournalRepo: newSIWCJournalRepo(account), replaceAt: 1, replacement: replacement}
	svc := NewOpenAIOAuthService(nil, &siwcOAuthClientStub{})
	svc.SetSIWCRefreshStorage(repo, nil, nil)
	t.Cleanup(svc.Stop)
	grant := cloneSIWCCredentials(account.Credentials)
	grant["access_token"], grant["refresh_token"] = "late-access", "late-refresh"
	grant["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	_, err := svc.ApplySIWCReauthorization(context.Background(), repo.snapshot(), grant, 0)
	require.Equal(t, "OPENAI_SIWC_ACCOUNT_CHANGED", infraerrors.Reason(err))
	require.Equal(t, "concurrent-refresh", repo.snapshot().GetCredential("refresh_token"))
}
