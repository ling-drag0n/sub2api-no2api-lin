package openai

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
)

func TestSIWCClientInitFailureRollsBackIntentAndAllowsRetry(t *testing.T) {
	account := recoverySIWCAccount()
	repo := newSIWCJournalRepo(account)
	client := &blockingSIWCRefreshClient{
		refreshErr: openai.MarkSIWCRequestNotSent(infraerrors.New(http.StatusBadGateway, "OPENAI_OAUTH_CLIENT_INIT_FAILED", "fixture client setup failed")),
		token:      &openai.TokenResponse{AccessToken: "rotated-access", RefreshToken: "rotated-refresh", ExpiresIn: 3600, Scope: openai.SIWCScope},
	}
	identity := siwcfixture.New(t)
	service := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)

	_, err := service.RefreshAccountToken(context.Background(), account)
	require.Equal(t, "OPENAI_OAUTH_CLIENT_INIT_FAILED", infraerrors.Reason(err))
	require.NotContains(t, repo.snapshot().Credentials, siwcRefreshJournalKey)
	client.refreshErr = nil
	info, err := service.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(account))
	require.NoError(t, err)
	require.Equal(t, "rotated-refresh", info.RefreshToken)
	require.Equal(t, 2, client.callCount())
}

func TestSIWCClientInitFailureRollbackCASFailureReturnsPersistPending(t *testing.T) {
	account := recoverySIWCAccount()
	repo := newSIWCJournalRepo(account)
	repo.failFromCAS = 2
	client := &blockingSIWCRefreshClient{refreshErr: openai.MarkSIWCRequestNotSent(infraerrors.New(http.StatusBadGateway, "OPENAI_OAUTH_CLIENT_INIT_FAILED", "fixture client setup failed"))}
	identity := siwcfixture.New(t)
	service := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)

	_, err := service.RefreshAccountToken(context.Background(), account)
	require.Equal(t, "OPENAI_SIWC_REFRESH_PERSIST_PENDING", infraerrors.Reason(err))
	require.NotNil(t, repo.snapshot().Credentials[siwcRefreshJournalKey])
}

func recoverySIWCAccount() *domain.Account {
	return &domain.Account{ID: 991, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Credentials: map[string]any{
		"auth_mode": domain.OpenAIAuthModeSIWC, "client_id": "oaiapp_issued", "refresh_token": "old-refresh-token", "access_token": "old-access-token", "id_token": "old-id-token", "scope": openai.SIWCScope, "siwc_subject": "subject-siwc", "siwc_host_id": "host-991", "device_id": "device-991",
	}}
}
