package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

func siwcTerminalUpstreamError(code string) error {
	body := []byte(fmt.Sprintf(`{"error":{"code":%q}}`, code))
	return gatewayprotocol.OpenAIAuthenticatedError(
		http.StatusBadGateway,
		"OPENAI_SIWC_TOKEN_FAILED",
		"SIWC refresh",
		http.StatusBadRequest,
		http.Header{},
		body,
	)
}

func TestSIWCRefreshTerminalInvalidGrantPersistsAndReturnsFullCallerSnapshot(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{refreshErr: siwcTerminalUpstreamError("invalid_grant")}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)

	caller := cloneSIWCJournalAccount(baseline)
	_, err := svc.RefreshAccountToken(context.Background(), caller)
	require.Error(t, err)
	require.Equal(t, "OPENAI_SIWC_REAUTH_REQUIRED", infraerrors.Reason(err))
	require.Equal(t, 1, client.callCount())

	persisted := repo.snapshot()
	require.JSONEq(t, mustJSON(t, persisted.Credentials), mustJSON(t, caller.Credentials), "terminal journal must update caller with the persisted snapshot")
	journal, parseErr := readSIWCRefreshJournal(persisted)
	require.NoError(t, parseErr)
	require.Equal(t, "terminal", journal.State)
	require.Equal(t, "invalid_grant", journal.ErrorCode)

	secondCaller := cloneSIWCJournalAccount(caller)
	_, err = svc.RefreshAccountToken(context.Background(), secondCaller)
	require.Error(t, err)
	require.Equal(t, "OPENAI_SIWC_REAUTH_REQUIRED", infraerrors.Reason(err))
	require.Equal(t, 1, client.callCount(), "a terminal journal must not POST again")
	require.JSONEq(t, mustJSON(t, persisted.Credentials), mustJSON(t, secondCaller.Credentials))
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return string(raw)
}

func TestSIWCRefreshTerminalJournalCASFailureReturnsPersistPendingAndKeepsIntent(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	repo.failFromCAS = 2
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{refreshErr: siwcTerminalUpstreamError("invalid_grant")}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)

	caller := cloneSIWCJournalAccount(baseline)
	_, err := svc.RefreshAccountToken(context.Background(), caller)
	require.Error(t, err)
	require.Equal(t, "OPENAI_SIWC_REFRESH_PERSIST_PENDING", infraerrors.Reason(err))
	require.Equal(t, 1, client.callCount())

	persisted := repo.snapshot()
	journal, parseErr := readSIWCRefreshJournal(persisted)
	require.NoError(t, parseErr)
	require.Equal(t, "intent", journal.State, "failed terminal CAS must leave the owner intent intact")
	require.Empty(t, journal.ErrorCode)
}

func TestSIWCRefreshTerminalErrorClassification(t *testing.T) {
	identity := siwcfixture.New(t)
	for _, test := range []struct {
		code       string
		wantReason string
		wantStatus int
	}{
		{code: "access_denied", wantReason: "OPENAI_SIWC_PERMISSION_REQUIRED", wantStatus: http.StatusForbidden},
		{code: "insufficient_quota", wantReason: "OPENAI_SIWC_PERMISSION_REQUIRED", wantStatus: http.StatusForbidden},
		{code: "invalid_client", wantReason: "OPENAI_SIWC_CLIENT_CONFIGURATION_REQUIRED", wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(test.code, func(t *testing.T) {
			baseline := newDurableSIWCAccount(identity)
			repo := newSIWCJournalRepo(baseline)
			client := &blockingSIWCRefreshClient{refreshErr: siwcTerminalUpstreamError(test.code)}
			svc := newDurableSIWCService(t, client, repo, &siwcJournalEncryptor{}, identity.Verifier)

			_, err := svc.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(baseline))
			require.Error(t, err)
			require.Equal(t, test.wantReason, infraerrors.Reason(err))
			require.Equal(t, test.wantStatus, infraerrors.Code(err))
			require.Equal(t, 1, client.callCount())
		})
	}
}

type lateGrantReplacementRepo struct {
	*siwcJournalRepo
	mu          sync.Mutex
	calls       int
	replaceAt   int
	replacement *domain.Account
}

func (r *lateGrantReplacementRepo) UpdateOpenAIOAuthCredentialsIfUnchanged(
	ctx context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	credentials map[string]any,
) (bool, error) {
	r.mu.Lock()
	r.calls++
	replace := r.calls == r.replaceAt
	r.mu.Unlock()
	if replace {
		r.siwcJournalRepo.mu.Lock()
		r.siwcJournalRepo.account = cloneSIWCJournalAccount(r.replacement)
		r.siwcJournalRepo.mu.Unlock()
	}
	return r.siwcJournalRepo.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, id, expectedCredentials, expectedProxyID, credentials)
}

func TestSIWCRefreshLateGrantReplacementCannotBeOverwrittenByReceiptPublication(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	replacement := cloneSIWCJournalAccount(baseline)
	replacement.Credentials["refresh_token"] = "replacement-refresh-token"
	replacement.Credentials["access_token"] = "replacement-access-token"
	repo := &lateGrantReplacementRepo{
		siwcJournalRepo: newSIWCJournalRepo(baseline),
		replaceAt:       3,
		replacement:     replacement,
	}
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "late-access-token", RefreshToken: "late-refresh-token", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
	}}
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(identity.Verifier)
	svc.SetSIWCRefreshStorage(repo, secrets, nil)
	t.Cleanup(svc.Stop)

	_, err := svc.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(baseline))
	require.Error(t, err)
	require.Equal(t, "OPENAI_SIWC_REFRESH_PERSIST_PENDING", infraerrors.Reason(err))
	require.Equal(t, 1, client.callCount())
	require.Equal(t, "replacement-refresh-token", repo.snapshot().GetCredential("refresh_token"))
	require.Equal(t, "replacement-access-token", repo.snapshot().GetCredential("access_token"))
	require.NotContains(t, repo.snapshot().Credentials, siwcRefreshJournalKey)
}
