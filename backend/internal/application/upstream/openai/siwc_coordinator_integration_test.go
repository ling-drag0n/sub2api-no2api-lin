package openai

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	tokenrefresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func TestSIWCRefreshAfterUnauthorizedUsesDurableCoordinator(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(account)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
	}}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	api := tokenrefresh.NewOAuthRefreshAPI(repo, nil)
	provider := NewOpenAITokenProvider(repo, nil, svc)
	provider.SetRefreshAPI(api, NewOpenAITokenRefresher(svc, repo))

	err := provider.RefreshAfterUnauthorized(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, client.callCount())
	require.Equal(t, "new-refresh", account.GetCredential("refresh_token"))
	require.Equal(t, "new-refresh", repo.snapshot().GetCredential("refresh_token"))
	require.NotContains(t, repo.snapshot().Credentials, siwcRefreshJournalKey)
}

func TestSIWCTerminalInvalidGrantReturnsFullCallerSnapshot(t *testing.T) {
	identity := siwcfixture.New(t)
	account := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(account)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{refreshErr: gatewayprotocol.OpenAIAuthenticatedError(
		http.StatusBadGateway,
		"OPENAI_SIWC_TOKEN_FAILED",
		"SIWC token request failed",
		http.StatusBadRequest,
		nil,
		[]byte(`{"error":"invalid_grant"}`),
	)}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	api := tokenrefresh.NewOAuthRefreshAPI(repo, nil)
	executor := openAIRequestRefreshExecutor{
		OAuthRefreshExecutor: NewOpenAITokenRefresher(svc, repo),
		expected:             cloneSIWCJournalAccount(account),
	}

	result, err := api.RefreshNow(context.Background(), account, executor)
	require.ErrorContains(t, err, "no longer valid")
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, 1, client.callCount())
	require.True(t, reflect.DeepEqual(cloneSIWCCredentials(result.Account.Credentials), cloneSIWCCredentials(repo.snapshot().Credentials)), "handoff snapshot must match durable credentials")
	journal, ok := repo.snapshot().Credentials[siwcRefreshJournalKey].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "terminal", journal["state"])
}

func TestSIWCRequestWrapperRejectsIdentityBindingReplacementWithoutPOST(t *testing.T) {
	identity := siwcfixture.New(t)
	for _, field := range []string{"siwc_subject", "client_id", "siwc_host_id"} {
		t.Run(field, func(t *testing.T) {
			account := newDurableSIWCAccount(identity)
			repo := newSIWCJournalRepo(account)
			secrets := &siwcJournalEncryptor{}
			client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
				AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
			}}
			svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
			api := tokenrefresh.NewOAuthRefreshAPI(repo, nil)
			expected := cloneSIWCJournalAccount(account)
			current := repo.snapshot()
			current.Credentials[field] = "replacement-" + field
			repo.account = current
			executor := openAIRequestRefreshExecutor{
				OAuthRefreshExecutor: NewOpenAITokenRefresher(svc, repo),
				expected:             expected,
			}

			result, err := api.RefreshNow(context.Background(), account, executor)
			require.Error(t, err)
			require.Nil(t, result)
			require.Equal(t, 0, client.callCount(), "replaced SIWC identity binding must not reach POST")
		})
	}
}
